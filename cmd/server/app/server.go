/*
Copyright 2022 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package app

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	netpprof "net/http/pprof"
	"os"
	"os/signal"
	"runtime"
	runpprof "runtime/pprof"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	certutil "k8s.io/client-go/util/cert"
	"k8s.io/klog/v2"
	"sigs.k8s.io/apiserver-network-proxy/cmd/server/app/options"
	"sigs.k8s.io/apiserver-network-proxy/konnectivity-client/proto/client"
	"sigs.k8s.io/apiserver-network-proxy/pkg/server"
	"sigs.k8s.io/apiserver-network-proxy/pkg/server/leases"
	"sigs.k8s.io/apiserver-network-proxy/pkg/server/metrics"
	"sigs.k8s.io/apiserver-network-proxy/pkg/server/proxystrategies"
	"sigs.k8s.io/apiserver-network-proxy/pkg/util"
	"sigs.k8s.io/apiserver-network-proxy/proto/agent"
)

var udsListenerLock sync.Mutex

const (
	ReadHeaderTimeout    = 60 * time.Second
	LeaseDuration        = 30 * time.Second
	LeaseRenewalInterval = 15 * time.Second
	LeaseGCInterval      = 15 * time.Second
)

func NewProxyCommand(p *Proxy, o *options.ProxyRunOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:  "proxy",
		Long: `A gRPC proxy server, receives requests from the API server and forwards to the agent.`,
		RunE: func(_ *cobra.Command, _ []string) error {
			stopCh := SetupSignalHandler()
			return p.Run(o, stopCh)
		},
	}

	return cmd
}

func tlsCipherSuites(cipherNames []string) []uint16 {
	// return nil, so use default cipher list
	if len(cipherNames) == 0 {
		return nil
	}

	acceptedCiphers := util.GetAcceptedCiphers()
	ciphersIntSlice := make([]uint16, 0)
	for _, cipher := range cipherNames {
		ciphersIntSlice = append(ciphersIntSlice, acceptedCiphers[cipher])
	}
	return ciphersIntSlice
}

type Proxy struct {
	agentServer  *grpc.Server
	adminServer  *http.Server
	healthServer *http.Server

	server *server.ProxyServer
}

type StopFunc func(context.Context) error

func (p *Proxy) Run(o *options.ProxyRunOptions, stopCh <-chan struct{}) error {
	o.Print()
	if err := o.Validate(); err != nil {
		return fmt.Errorf("failed to validate server options with %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var k8sClient *kubernetes.Clientset
	if o.NeedsKubernetesClient {
		config, err := clientcmd.BuildConfigFromFlags("", o.KubeconfigPath)
		if err != nil {
			return fmt.Errorf("failed to load kubernetes client config: %v", err)
		}

		if o.KubeconfigQPS != 0 {
			klog.V(1).Infof("Setting k8s client QPS: %v", o.KubeconfigQPS)
			config.QPS = o.KubeconfigQPS
		}
		if o.KubeconfigBurst != 0 {
			klog.V(1).Infof("Setting k8s client Burst: %v", o.KubeconfigBurst)
			config.Burst = o.KubeconfigBurst
		}
		config.ContentType = o.APIContentType
		k8sClient, err = kubernetes.NewForConfig(config)
		if err != nil {
			return fmt.Errorf("failed to create kubernetes clientset: %v", err)
		}
	}

	authOpt := &server.AgentTokenAuthenticationOptions{
		Enabled:                o.AgentNamespace != "",
		AgentNamespace:         o.AgentNamespace,
		AgentServiceAccount:    o.AgentServiceAccount,
		KubernetesClient:       k8sClient,
		AuthenticationAudience: o.AuthenticationAudience,
	}
	klog.V(1).Infoln("Starting frontend server for client connections.")
	ps, err := proxystrategies.ParseProxyStrategies(o.ProxyStrategies)
	if err != nil {
		return err
	}
	p.server = server.NewProxyServer(o.ServerID, ps, o.ServerCount, authOpt, o.XfrChannelSize)
	p.server.SetBackendDialTimeout(o.BackendDialTimeout)
	p.server.SetFrontendWriteChannelSize(o.FrontendWriteChannelSize)

	frontendStop, err := p.runFrontendServer(ctx, o, p.server)
	if err != nil {
		return fmt.Errorf("failed to run the frontend server: %v", err)
	}

	klog.V(1).Infoln("Starting agent server for tunnel connections.")
	err = p.runAgentServer(ctx, o, p.server)
	if err != nil {
		return fmt.Errorf("failed to run the agent server: %v", err)
	}

	labels, err := util.ParseLabels(o.LeaseLabel)
	if err != nil {
		return err
	}

	var leaseController *leases.Controller
	if o.EnableLeaseController {
		leaseController = leases.NewController(
			k8sClient,
			o.ServerID,
			int32(LeaseDuration.Seconds()),
			LeaseRenewalInterval,
			LeaseGCInterval,
			fmt.Sprintf("konnectivity-proxy-server-%v", o.ServerID),
			o.LeaseNamespace,
			labels,
		)
		klog.V(1).Infoln("Starting lease acquisition and garbage collection controller.")
		leaseController.Run(ctx)
	}

	klog.V(1).Infoln("Starting admin server for debug connections.")
	err = p.runAdminServer(o, p.server)
	if err != nil {
		return fmt.Errorf("failed to run the admin server: %v", err)
	}

	klog.V(1).Infoln("Starting health server for healthchecks.")
	err = p.runHealthServer(o, p.server)
	if err != nil {
		return fmt.Errorf("failed to run the health server: %v", err)
	}

	<-stopCh
	klog.V(1).Infoln("Shutting down server.")

	// If graceful shutdown timeout is 0, use the old behavior (immediate shutdown)
	if o.GracefulShutdownTimeout == 0 {
		if p.healthServer != nil {
			p.healthServer.Close()
		}
		if p.adminServer != nil {
			p.adminServer.Close()
		}
		if leaseController != nil {
			leaseController.Stop()
		}
		if p.agentServer != nil {
			p.agentServer.Stop()
		}
		if frontendStop != nil {
			if err := frontendStop(ctx); err != nil {
				klog.ErrorS(err, "failed to stop frontend server")
			}
		}
		return nil
	}

	klog.V(1).Infoln("Initiating graceful shutdown.")

	// Start graceful shutdown with timeout
	shutdownCtx, shutdownCancel := context.WithTimeout(ctx, o.GracefulShutdownTimeout)
	defer shutdownCancel()

	// Create a WaitGroup to track shutdown of all components
	var wg sync.WaitGroup

	// Add all workers to WaitGroup upfront
	if frontendStop != nil {
		wg.Add(1)
	}
	wg.Add(3) // agent, admin, health servers

	// Create completion channel before starting goroutines
	shutdownComplete := make(chan struct{})
	go func() {
		wg.Wait()
		close(shutdownComplete)
	}()

	// Shutdown frontend server gracefully (if available)
	if frontendStop != nil {
		go func() {
			defer wg.Done()
			klog.V(1).Infoln("Gracefully stopping frontend server...")
			if err := frontendStop(shutdownCtx); err != nil {
				klog.ErrorS(err, "failed to shut down frontend server")
			} else {
				klog.V(1).Infoln("frontend server stopped.")
			}
		}()
	}

	// Shutdown agent server gracefully
	go func() {
		defer wg.Done()
		klog.V(1).Infoln("Gracefully stopping agent server...")
		p.agentServer.GracefulStop()
		klog.V(1).Infoln("agent server stopped.")
	}()

	// Shutdown admin server gracefully
	go func() {
		defer wg.Done()
		klog.V(1).Infoln("Gracefully stopping admin server...")
		if err := p.adminServer.Shutdown(shutdownCtx); err != nil {
			klog.ErrorS(err, "failed to shut down admin server")
		} else {
			klog.V(1).Infoln("admin server stopped.")
		}
	}()

	// Shutdown health server gracefully
	go func() {
		defer wg.Done()
		klog.V(1).Infoln("Gracefully stopping health server...")
		if err := p.healthServer.Shutdown(shutdownCtx); err != nil {
			klog.ErrorS(err, "failed to shut down health server")
		} else {
			klog.V(1).Infoln("health server stopped.")
		}
	}()

	// Wait for all servers to shutdown or timeout
	select {
	case <-shutdownComplete:
		klog.V(1).Infoln("Graceful shutdown completed successfully.")
	case <-shutdownCtx.Done():
		klog.Warningf("Graceful shutdown timed out after %v, forcing termination.", o.GracefulShutdownTimeout)
		// Force stop all servers that might still be running
		if p.agentServer != nil {
			p.agentServer.Stop()
		}
		if p.adminServer != nil {
			p.adminServer.Close()
		}
		if p.healthServer != nil {
			p.healthServer.Close()
		}
		// frontend server's force-stop is handled by its StopFunc
	}

	// Stop lease controller after servers have shut down
	if leaseController != nil {
		klog.V(1).Infoln("Stopping lease controller.")
		leaseController.Stop()
	}

	return nil
}

var shutdownSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}

func SetupSignalHandler() (stopCh <-chan struct{}) {
	stop := make(chan struct{})
	c := make(chan os.Signal, 2)
	signal.Notify(c, shutdownSignals...)
	labels := runpprof.Labels(
		"core", "signalHandler",
	)
	go runpprof.Do(context.Background(), labels, func(context.Context) { handleSignals(c, stop) })

	return stop
}

func handleSignals(signalCh chan os.Signal, stopCh chan struct{}) {
	<-signalCh
	close(stopCh)
	<-signalCh
	os.Exit(1) // second signal. Exit directly.
}

func getUDSListener(ctx context.Context, udsName string) (net.Listener, error) {
	udsListenerLock.Lock()
	defer udsListenerLock.Unlock()
	oldUmask := syscall.Umask(0007)
	defer syscall.Umask(oldUmask)
	var lc net.ListenConfig
	lis, err := lc.Listen(ctx, "unix", udsName)
	if err != nil {
		return nil, fmt.Errorf("failed to listen(unix) name %s: %v", udsName, err)
	}
	return lis, nil
}

func (p *Proxy) runFrontendServer(ctx context.Context, o *options.ProxyRunOptions, server *server.ProxyServer) (StopFunc, error) {
	if o.UdsName != "" {
		return p.runUDSFrontendServer(ctx, o, server)
	}
	return p.runMTLSFrontendServer(ctx, o, server)
}

func (p *Proxy) runUDSFrontendServer(ctx context.Context, o *options.ProxyRunOptions, s *server.ProxyServer) (StopFunc, error) {
	if o.DeleteUDSFile {
		if err := os.Remove(o.UdsName); err != nil && !os.IsNotExist(err) {
			klog.ErrorS(err, "failed to delete file", "file", o.UdsName)
		}
	}
	var stop StopFunc
	if o.Mode == server.ModeGRPC {
		frontendServerOptions := []grpc.ServerOption{
			grpc.KeepaliveParams(keepalive.ServerParameters{Time: o.FrontendKeepaliveTime}),
		}
		grpcServer := grpc.NewServer(frontendServerOptions...)
		client.RegisterProxyServiceServer(grpcServer, s)
		lis, err := getUDSListener(ctx, o.UdsName)
		if err != nil {
			return nil, fmt.Errorf("failed to get uds listener: %v", err)
		}
		labels := runpprof.Labels(
			"core", "udsGrpcFrontend",
			"udsFile", o.UdsName,
		)
		go runpprof.Do(ctx, labels, func(context.Context) { grpcServer.Serve(lis) })
		stop = func(_ context.Context) error {
			grpcServer.GracefulStop()
			return nil
		}
	} else {
		// http-connect
		server := &http.Server{
			ReadHeaderTimeout: ReadHeaderTimeout,
			Handler: &server.Tunnel{
				Server: s,
			},
		}
		udsListener, err := getUDSListener(ctx, o.UdsName)
		if err != nil {
			return nil, fmt.Errorf("failed to get uds listener: %v", err)
		}
		stop = func(shutdownCtx context.Context) error {
			return server.Shutdown(shutdownCtx)
		}
		labels := runpprof.Labels(
			"core", "udsHttpFrontend",
			"udsFile", o.UdsName,
		)
		go runpprof.Do(ctx, labels, func(context.Context) {
			defer func() {
				err := udsListener.Close()
				klog.ErrorS(err, "failed to close uds listener")
			}()
			if err := server.Serve(udsListener); err != nil {
				klog.ErrorS(err, "failed to serve uds requests")
			}
		})
	}

	return stop, nil
}

func (p *Proxy) getTLSConfig(caFile, certFile, keyFile string, cipherSuites, tlsGroups []string, tlsMinVersion string) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("failed to load X509 key pair %s and %s: %v", certFile, keyFile, err)
	}

	cipherSuiteIDs := tlsCipherSuites(cipherSuites)

	// Named groups restrict the groups offered for the handshake; the names
	// were already validated by options.Validate, and the Go runtime ignores
	// groups it does not support. An empty list means Go's default group
	// selection: crypto/tls treats nil and empty CurvePreferences the same.
	curveIDs, _ := util.GetTLSCurveIDs(tlsGroups)

	minVersion, err := util.GetTLSVersion(tlsMinVersion)
	if err != nil {
		return nil, fmt.Errorf("failed to parse TLS min version: %v", err)
	}

	if caFile == "" {
		return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: minVersion, CipherSuites: cipherSuiteIDs, CurvePreferences: curveIDs}, nil // #nosec G402
	}

	certPool, err := certutil.NewPool(caFile)
	if err != nil {
		return nil, fmt.Errorf("failed to load CA cert: %w", err)
	}

	tlsConfig := &tls.Config{ // #nosec G402
		ClientAuth:       tls.RequireAndVerifyClientCert,
		Certificates:     []tls.Certificate{cert},
		ClientCAs:        certPool,
		MinVersion:       minVersion,
		CipherSuites:     cipherSuiteIDs,
		CurvePreferences: curveIDs,
	}

	return tlsConfig, nil
}

// getReloadingTLSConfig returns a TLS config that reloads its files when they
// change. Handshakes use the config from GetConfigForClient. credentials.NewTLS
// adds h2 to that config, but http.Server.ServeTLS adds http/1.1 only to the
// config it is given, so an HTTP listener passes http/1.1 in nextProtos.
func (p *Proxy) getReloadingTLSConfig(ctx context.Context, o *options.ProxyRunOptions, caFile, certFile, keyFile string, purpose metrics.TLSPurpose, nextProtos []string) (*tls.Config, error) {
	minVersion, err := util.GetTLSVersion(o.TLSMinVersion)
	if err != nil {
		return nil, fmt.Errorf("failed to parse TLS min version: %w", err)
	}
	// Named groups apply to the reloading path as well; the names were
	// already validated by options.Validate.
	curveIDs, _ := util.GetTLSCurveIDs(o.TLSGroups)
	hooks := util.TLSReloadHooks{
		OnSuccess: func() { metrics.Metrics.ObserveTLSReloadSuccess(purpose) },
		OnFailure: func() { metrics.Metrics.ObserveTLSReloadFailure(purpose) },
	}
	return util.GetReloadingServerTLSConfig(ctx, caFile, certFile, keyFile, nextProtos, tlsCipherSuites(o.CipherSuites), minVersion, curveIDs, hooks)
}

func (p *Proxy) runMTLSFrontendServer(ctx context.Context, o *options.ProxyRunOptions, s *server.ProxyServer) (StopFunc, error) {
	var stop StopFunc

	var tlsConfig *tls.Config
	var err error
	if o.EnableTLSCertificateReload {
		var nextProtos []string
		if o.Mode != server.ModeGRPC {
			nextProtos = []string{"http/1.1"}
		}
		tlsConfig, err = p.getReloadingTLSConfig(ctx, o, o.ServerCaCert, o.ServerCert, o.ServerKey, metrics.TLSPurposeFrontend, nextProtos)
	} else {
		tlsConfig, err = p.getTLSConfig(o.ServerCaCert, o.ServerCert, o.ServerKey, o.CipherSuites, o.TLSGroups, o.TLSMinVersion)
	}
	if err != nil {
		return nil, err
	}

	addr := net.JoinHostPort(o.ServerBindAddress, strconv.Itoa(o.ServerPort))

	if o.Mode == server.ModeGRPC {
		frontendServerOptions := []grpc.ServerOption{
			grpc.Creds(credentials.NewTLS(tlsConfig)),
			grpc.KeepaliveParams(keepalive.ServerParameters{Time: o.FrontendKeepaliveTime}),
		}
		grpcServer := grpc.NewServer(frontendServerOptions...)
		client.RegisterProxyServiceServer(grpcServer, s)
		lis, err := net.Listen("tcp", addr)
		if err != nil {
			return nil, fmt.Errorf("failed to listen on %s: %v", addr, err)
		}
		labels := runpprof.Labels(
			"core", "mtlsGrpcFrontend",
			"port", strconv.Itoa(o.ServerPort),
		)
		go runpprof.Do(ctx, labels, func(context.Context) { grpcServer.Serve(lis) })
		stop = func(_ context.Context) error {
			grpcServer.GracefulStop()
			return nil
		}
	} else {
		// http-connect
		server := &http.Server{
			ReadHeaderTimeout: ReadHeaderTimeout,
			Addr:              addr,
			TLSConfig:         tlsConfig,
			Handler: &server.Tunnel{
				Server: s,
			},
			TLSNextProto: make(map[string]func(*http.Server, *tls.Conn, http.Handler)),
		}
		stop = func(shutdownCtx context.Context) error {
			return server.Shutdown(shutdownCtx)
		}
		labels := runpprof.Labels(
			"core", "mtlsHttpFrontend",
			"port", strconv.Itoa(o.ServerPort),
		)
		go runpprof.Do(ctx, labels, func(context.Context) {
			err := server.ListenAndServeTLS("", "") // empty files defaults to tlsConfig
			if err != nil {
				klog.ErrorS(err, "failed to listen on frontend port")
			}
		})
	}

	return stop, nil
}

func (p *Proxy) runAgentServer(ctx context.Context, o *options.ProxyRunOptions, server *server.ProxyServer) error {
	var tlsConfig *tls.Config
	var err error
	if o.EnableTLSCertificateReload {
		tlsConfig, err = p.getReloadingTLSConfig(ctx, o, o.ClusterCaCert, o.ClusterCert, o.ClusterKey, metrics.TLSPurposeCluster, nil)
	} else {
		tlsConfig, err = p.getTLSConfig(o.ClusterCaCert, o.ClusterCert, o.ClusterKey, o.CipherSuites, o.TLSGroups, o.TLSMinVersion)
	}
	if err != nil {
		return err
	}

	addr := net.JoinHostPort(o.AgentBindAddress, strconv.Itoa(o.AgentPort))
	agentServerOptions := []grpc.ServerOption{
		grpc.Creds(credentials.NewTLS(tlsConfig)),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: o.KeepaliveTime, Timeout: o.KeepaliveTimeout}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             30 * time.Second,
			PermitWithoutStream: true,
		}),
	}
	grpcServer := grpc.NewServer(agentServerOptions...)
	agent.RegisterAgentServiceServer(grpcServer, server)
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("failed to listen on %s: %v", addr, err)
	}
	labels := runpprof.Labels(
		"core", "agentListener",
		"port", strconv.Itoa(o.AgentPort),
	)
	go runpprof.Do(ctx, labels, func(context.Context) { grpcServer.Serve(lis) })
	p.agentServer = grpcServer

	return nil
}

func (p *Proxy) runAdminServer(o *options.ProxyRunOptions, _ *server.ProxyServer) error {
	muxHandler := http.NewServeMux()
	// /metrics moved to HealthServer but being maintained here for backward compatibility
	muxHandler.Handle("/metrics", promhttp.Handler())
	if o.EnableProfiling {
		muxHandler.HandleFunc("/debug/pprof", util.RedirectTo("/debug/pprof/"))
		muxHandler.HandleFunc("/debug/pprof/", netpprof.Index)
		muxHandler.HandleFunc("/debug/pprof/profile", netpprof.Profile)
		muxHandler.HandleFunc("/debug/pprof/symbol", netpprof.Symbol)
		muxHandler.HandleFunc("/debug/pprof/trace", netpprof.Trace)
		if o.EnableContentionProfiling {
			runtime.SetBlockProfileRate(1)
		}
	}
	p.adminServer = &http.Server{
		Addr:              net.JoinHostPort(o.AdminBindAddress, strconv.Itoa(o.AdminPort)),
		Handler:           muxHandler,
		MaxHeaderBytes:    1 << 20,
		ReadHeaderTimeout: ReadHeaderTimeout,
	}

	labels := runpprof.Labels(
		"core", "adminListener",
		"port", strconv.Itoa(o.AdminPort),
	)
	go runpprof.Do(context.Background(), labels, func(context.Context) {
		err := p.adminServer.ListenAndServe()
		if err != nil {
			klog.ErrorS(err, "admin server could not listen")
		}
		klog.V(1).Infoln("Admin server stopped listening")
	})

	return nil
}

func (p *Proxy) runHealthServer(o *options.ProxyRunOptions, server *server.ProxyServer) error {
	livenessHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "ok")
	})
	readinessHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		ready, msg := server.Readiness.Ready()
		if ready {
			w.WriteHeader(200)
			fmt.Fprintf(w, "ok")
			return
		}
		w.WriteHeader(500)
		fmt.Fprint(w, msg)
	})

	muxHandler := http.NewServeMux()
	muxHandler.Handle("/metrics", promhttp.Handler())
	muxHandler.HandleFunc("/healthz", livenessHandler)
	// "/ready" is deprecated but being maintained for backward compatibility
	muxHandler.HandleFunc("/ready", readinessHandler)
	muxHandler.HandleFunc("/readyz", readinessHandler)
	p.healthServer = &http.Server{
		Addr:              net.JoinHostPort(o.HealthBindAddress, strconv.Itoa(o.HealthPort)),
		Handler:           muxHandler,
		MaxHeaderBytes:    1 << 20,
		ReadHeaderTimeout: ReadHeaderTimeout,
	}

	labels := runpprof.Labels(
		"core", "healthListener",
		"port", strconv.Itoa(o.HealthPort),
	)
	go runpprof.Do(context.Background(), labels, func(context.Context) {
		err := p.healthServer.ListenAndServe()
		if err != nil {
			klog.ErrorS(err, "health server could not listen")
		}
		klog.V(1).Infoln("Health server stopped listening")
	})

	return nil
}

// ProxyServer exposes internal state for testing.
func (p *Proxy) ProxyServer() *server.ProxyServer {
	return p.server
}
