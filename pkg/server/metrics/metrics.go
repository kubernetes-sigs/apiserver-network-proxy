/*
Copyright 2020 The Kubernetes Authors.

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

package metrics //nolint:revive

import (
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	commonmetrics "sigs.k8s.io/apiserver-network-proxy/konnectivity-client/pkg/common/metrics"
	"sigs.k8s.io/apiserver-network-proxy/konnectivity-client/proto/client"
	"sigs.k8s.io/apiserver-network-proxy/pkg/server/proxystrategies"
)

const (
	Namespace = "konnectivity_network_proxy"
	Subsystem = "server"

	// Proxy is the ProxyService method used to handle incoming streams.
	Proxy = "Proxy"
	// Connect is the AgentService method used to establish next hop.
	Connect = "Connect"
)

var (
	// Use buckets ranging from 10 ns to 12.5 seconds.
	latencyBuckets = []float64{0.000001, 0.00001, 0.0001, 0.005, 0.025, 0.1, 0.5, 2.5, 12.5}
	// Use buckets ranging from 1 second to 24 hours.
	connectionDurationBuckets = []float64{1, 5, 15, 30, 60, 300, 900, 1800, 3600, 14400, 43200, 86400}

	// Metrics provides access to all dial metrics.
	Metrics = newServerMetrics()
)

// ServerMetrics includes all the metrics of the proxy server.
type ServerMetrics struct {
	endpointLatencies    *prometheus.HistogramVec
	frontendLatencies    *prometheus.HistogramVec
	frontendEnqueueTimes *prometheus.HistogramVec
	backendSendLockWait  *prometheus.HistogramVec
	backendSendLatencies *prometheus.HistogramVec
	connectionDuration   *prometheus.HistogramVec
	backendConnDuration  *prometheus.HistogramVec
	grpcConnections      *prometheus.GaugeVec
	httpConnections      prometheus.Gauge
	backend              *prometheus.GaugeVec
	totalBackendCount    *prometheus.GaugeVec
	pendingDials         *prometheus.GaugeVec
	establishedConns     *prometheus.GaugeVec
	establishedClosed    *prometheus.CounterVec
	fullRecvChannels     *prometheus.GaugeVec
	fullWriteQueues      *prometheus.GaugeVec
	blockedWriteChannels *prometheus.GaugeVec
	dialFailures         *prometheus.CounterVec
	streamPackets        *prometheus.CounterVec
	streamErrors         *prometheus.CounterVec
	culledLeases         prometheus.Counter
	leaseDeleteLatencies *prometheus.HistogramVec
	leaseDeletes         *prometheus.CounterVec
	leaseListLatencies   *prometheus.HistogramVec
	leaseLists           *prometheus.CounterVec
	tlsReloadFailures    *prometheus.CounterVec
	tlsReloadLastSuccess *prometheus.GaugeVec
}

// newServerMetrics create a new ServerMetrics, configured with default metric names.
func newServerMetrics() *ServerMetrics {
	endpointLatencies := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "dial_duration_seconds",
			Help:      "Latency of dial to the remote endpoint in seconds",
			Buckets:   latencyBuckets,
		},
		[]string{},
	)
	frontendLatencies := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "frontend_write_duration_seconds",
			Help:      "Frontend Send duration in seconds; when HTTP-CONNECT buffering is enabled, established traffic measures queue admission, not the asynchronous socket write.",
			Buckets:   latencyBuckets,
		},
		[]string{},
	)
	frontendEnqueueTimes := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "frontend_receive_channel_enqueue_duration_seconds",
			Help:      "Time in seconds to enqueue a packet read from a frontend onto its receive channel.",
			Buckets:   latencyBuckets,
		},
		[]string{},
	)
	backendSendLockWait := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "backend_send_lock_wait_duration_seconds",
			Help:      "Time in seconds a packet waited for the send lock of an agent connection.",
			Buckets:   latencyBuckets,
		},
		[]string{},
	)
	backendSendLatencies := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "backend_send_duration_seconds",
			Help:      "Backend Send duration in seconds, excluding the wait for the send lock.",
			Buckets:   latencyBuckets,
		},
		[]string{},
	)
	connectionDuration := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "connection_duration_seconds",
			Help:      "Duration in seconds a proxied end-to-end connection was established (post-dial) before being closed.",
			Buckets:   connectionDurationBuckets,
		},
		[]string{},
	)
	backendConnDuration := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "backend_connection_duration_seconds",
			Help:      "Duration in seconds an agent connection was registered as a backend before it ended.",
			Buckets:   connectionDurationBuckets,
		},
		[]string{},
	)
	grpcConnections := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "grpc_connections",
			Help:      "Number of current grpc connections, partitioned by service method.",
		},
		[]string{
			"service_method",
		},
	)
	httpConnections := prometheus.NewGauge(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "http_connections",
			Help:      "Number of current HTTP CONNECT connections",
		},
	)
	backend := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "ready_backend_connections",
			Help:      "Number of konnectivity agent connected to the proxy server. DEPRECATED, please use ready_backends",
		},
		[]string{},
	)
	totalBackendCount := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "ready_backends",
			Help:      "Number of konnectivity agent connected to the proxy server",
		},
		[]string{
			"proxy_strategy",
		},
	)
	pendingDials := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "pending_backend_dials",
			Help:      "Current number of pending backend dial requests",
		},
		[]string{},
	)
	establishedConns := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "established_connections",
			Help:      "Current number of established end-to-end connections (post-dial).",
		},
		[]string{},
	)
	establishedClosed := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "established_connections_closed_total",
			Help:      "Number of established end-to-end connections closed, by reason (example: backend_close when the agent connection carrying them ended).",
		},
		[]string{"reason"},
	)
	fullRecvChannels := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "full_receive_channels",
			Help:      "Number of current connections blocked by a full receive channel, partitioned by service method.",
		},
		[]string{
			"service_method",
		},
	)
	fullFrontendWriteQueues := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "full_frontend_write_queues",
			Help:      "Number of per-connection frontend write queues currently at capacity.",
		},
		[]string{},
	)
	blockedFrontendWriteChannels := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "blocked_frontend_write_channels",
			Help:      "Number of backend receive loops currently blocked enqueueing to a full frontend write channel.",
		},
		[]string{},
	)
	dialFailures := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "dial_failure_count",
			Help:      "Number of dial failures observed. Multiple failures can occur for a single dial request.",
		},
		[]string{
			"reason",
		},
	)
	culledLeases := prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: Namespace,
		Subsystem: Subsystem,
		Name:      "culled_leases_count",
		Help:      "Count of expired leases that the lease garbage collection controller has culled.",
	})
	leaseDeleteLatencies := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "lease_delete_latency_seconds",
			Help:      "Latency of lease deletion calls by the garbage collection controller in seconds.",
		},
		[]string{"http_status_code"},
	)
	leaseDeletes := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "lease_delete_total",
			Help:      "Count of lease delection calls by the garbage collection controller. Labeled by HTTP status code and reason.",
		},
		[]string{"http_status_code", "reason"},
	)
	leaseListLatencies := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "lease_list_latency_seconds",
			Help:      "Latency of lease list calls by the garbage collection controller in seconds.",
		},
		[]string{"http_status_code"},
	)
	leaseLists := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "lease_list_total",
			Help:      "Count of lease deletion calls by the garbage collection controller. Labeled by HTTP status code and reason.",
		},
		[]string{"http_status_code", "reason"},
	)
	tlsReloadFailures := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "tls_certificate_reload_failure_total",
			Help:      "Count of failed TLS certificate reload attempts, labeled by the purpose (frontend or cluster) the certificates are configured for.",
		},
		[]string{"purpose"},
	)
	tlsReloadLastSuccess := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "tls_certificate_last_reload_success_timestamp_seconds",
			Help:      "Unix timestamp of the last TLS certificate reload attempt that confirmed valid files, including attempts that found them unchanged. Labeled by the purpose (frontend or cluster) the certificates are configured for.",
		},
		[]string{"purpose"},
	)
	streamPackets := commonmetrics.MakeStreamPacketsTotalMetric(Namespace, Subsystem)
	streamErrors := commonmetrics.MakeStreamErrorsTotalMetric(Namespace, Subsystem)
	prometheus.MustRegister(tlsReloadFailures)
	prometheus.MustRegister(tlsReloadLastSuccess)
	prometheus.MustRegister(endpointLatencies)
	prometheus.MustRegister(frontendLatencies)
	prometheus.MustRegister(frontendEnqueueTimes)
	prometheus.MustRegister(backendSendLockWait)
	prometheus.MustRegister(backendSendLatencies)
	prometheus.MustRegister(connectionDuration)
	prometheus.MustRegister(backendConnDuration)
	prometheus.MustRegister(grpcConnections)
	prometheus.MustRegister(httpConnections)
	prometheus.MustRegister(backend)
	prometheus.MustRegister(totalBackendCount)
	prometheus.MustRegister(pendingDials)
	prometheus.MustRegister(establishedConns)
	prometheus.MustRegister(establishedClosed)
	prometheus.MustRegister(fullRecvChannels)
	prometheus.MustRegister(fullFrontendWriteQueues)
	prometheus.MustRegister(blockedFrontendWriteChannels)
	prometheus.MustRegister(dialFailures)
	prometheus.MustRegister(streamPackets)
	prometheus.MustRegister(streamErrors)
	prometheus.MustRegister(culledLeases)
	prometheus.MustRegister(leaseDeleteLatencies)
	prometheus.MustRegister(leaseDeletes)
	prometheus.MustRegister(leaseListLatencies)
	prometheus.MustRegister(leaseLists)
	return &ServerMetrics{
		endpointLatencies:    endpointLatencies,
		frontendLatencies:    frontendLatencies,
		frontendEnqueueTimes: frontendEnqueueTimes,
		backendSendLockWait:  backendSendLockWait,
		backendSendLatencies: backendSendLatencies,
		connectionDuration:   connectionDuration,
		backendConnDuration:  backendConnDuration,
		grpcConnections:      grpcConnections,
		httpConnections:      httpConnections,
		backend:              backend,
		totalBackendCount:    totalBackendCount,
		pendingDials:         pendingDials,
		establishedConns:     establishedConns,
		establishedClosed:    establishedClosed,
		fullRecvChannels:     fullRecvChannels,
		fullWriteQueues:      fullFrontendWriteQueues,
		blockedWriteChannels: blockedFrontendWriteChannels,
		dialFailures:         dialFailures,
		streamPackets:        streamPackets,
		streamErrors:         streamErrors,
		culledLeases:         culledLeases,
		leaseDeleteLatencies: leaseDeleteLatencies,
		leaseDeletes:         leaseDeletes,
		leaseListLatencies:   leaseListLatencies,
		leaseLists:           leaseLists,
		tlsReloadFailures:    tlsReloadFailures,
		tlsReloadLastSuccess: tlsReloadLastSuccess,
	}
}

// Reset resets the metrics.
func (s *ServerMetrics) Reset() {
	s.endpointLatencies.Reset()
	s.frontendLatencies.Reset()
	s.frontendEnqueueTimes.Reset()
	s.backendSendLockWait.Reset()
	s.backendSendLatencies.Reset()
	s.connectionDuration.Reset()
	s.backendConnDuration.Reset()
	s.grpcConnections.Reset()
	s.backend.Reset()
	s.totalBackendCount.Reset()
	s.pendingDials.Reset()
	s.establishedConns.Reset()
	s.establishedClosed.Reset()
	s.fullRecvChannels.Reset()
	s.fullWriteQueues.Reset()
	s.blockedWriteChannels.Reset()
	s.dialFailures.Reset()
	s.streamPackets.Reset()
	s.streamErrors.Reset()
	s.tlsReloadFailures.Reset()
	s.tlsReloadLastSuccess.Reset()
}

// TLSPurpose is the listener whose TLS certificates are reloaded.
type TLSPurpose string

const (
	TLSPurposeFrontend TLSPurpose = "frontend" // The frontend listener.
	TLSPurposeCluster  TLSPurpose = "cluster"  // The agent listener.
)

// ObserveTLSReloadFailure records a failed TLS certificate reload attempt for
// the given purpose.
func (s *ServerMetrics) ObserveTLSReloadFailure(purpose TLSPurpose) {
	s.tlsReloadFailures.WithLabelValues(string(purpose)).Inc()
}

// ObserveTLSReloadSuccess records the time of a TLS certificate reload attempt
// that found valid files for the given purpose.
func (s *ServerMetrics) ObserveTLSReloadSuccess(purpose TLSPurpose) {
	// Export the failure count from the first load, starting at 0.
	s.tlsReloadFailures.WithLabelValues(string(purpose))
	s.tlsReloadLastSuccess.WithLabelValues(string(purpose)).SetToCurrentTime()
}

// CulledLeasesInc increments the number of leases that the GC controller has culled.
func (s *ServerMetrics) CulledLeasesInc() {
	s.culledLeases.Inc()
}

// ObserveDialLatency records the latency of dial to the remote endpoint.
func (s *ServerMetrics) ObserveDialLatency(elapsed time.Duration) {
	s.endpointLatencies.WithLabelValues().Observe(elapsed.Seconds())
}

// ObserveConnectionDuration records how long an established end-to-end connection remained open.
func (s *ServerMetrics) ObserveConnectionDuration(elapsed time.Duration) {
	s.connectionDuration.WithLabelValues().Observe(elapsed.Seconds())
}

// ObserveBackendConnectionDuration records how long an agent connection was registered as a backend.
func (s *ServerMetrics) ObserveBackendConnectionDuration(elapsed time.Duration) {
	s.backendConnDuration.WithLabelValues().Observe(elapsed.Seconds())
}

// ObserveFrontendWriteLatency records how long the frontend Send call takes.
// When HTTP-CONNECT buffering is enabled, established traffic measures waiting
// for queue space, not the socket write performed later by the frontend writer.
func (s *ServerMetrics) ObserveFrontendWriteLatency(elapsed time.Duration) {
	s.frontendLatencies.WithLabelValues().Observe(elapsed.Seconds())
}

// ObserveFrontendEnqueueDuration records how long it takes to enqueue a
// packet read from a frontend onto its receive channel.
func (s *ServerMetrics) ObserveFrontendEnqueueDuration(elapsed time.Duration) {
	s.frontendEnqueueTimes.WithLabelValues().Observe(elapsed.Seconds())
}

// ObserveBackendSendLockWait records how long a packet waited for the send
// lock of an agent connection.
func (s *ServerMetrics) ObserveBackendSendLockWait(elapsed time.Duration) {
	s.backendSendLockWait.WithLabelValues().Observe(elapsed.Seconds())
}

// ObserveBackendSendLatency records how long the backend Send call takes once
// the send lock is held.
func (s *ServerMetrics) ObserveBackendSendLatency(elapsed time.Duration) {
	s.backendSendLatencies.WithLabelValues().Observe(elapsed.Seconds())
}

// ConnectionInc increments a new grpc client connection.
func (s *ServerMetrics) ConnectionInc(serviceMethod string) {
	s.grpcConnections.With(prometheus.Labels{"service_method": serviceMethod}).Inc()
}

// ConnectionDec decrements a finished grpc client connection.
func (s *ServerMetrics) ConnectionDec(serviceMethod string) {
	s.grpcConnections.With(prometheus.Labels{"service_method": serviceMethod}).Dec()
}

// HTTPConnectionDec increments a new HTTP CONNECTION connection.
func (s *ServerMetrics) HTTPConnectionInc() { s.httpConnections.Inc() }

// HTTPConnectionDec decrements a finished HTTP CONNECTION connection.
func (s *ServerMetrics) HTTPConnectionDec() { s.httpConnections.Dec() }

// SetBackendCountDeprecated sets the number of backend connection.
func (s *ServerMetrics) SetBackendCountDeprecated(count int) {
	s.backend.WithLabelValues().Set(float64(count))
}

// SetTotalBackendCount sets the total number of backend connection.
func (s *ServerMetrics) SetTotalBackendCount(proxyStrategy proxystrategies.ProxyStrategy, count int) {
	s.totalBackendCount.WithLabelValues(proxyStrategy.String()).Set(float64(count))
}

// SetPendingDialCount sets the number of pending dials.
func (s *ServerMetrics) SetPendingDialCount(count int) {
	s.pendingDials.WithLabelValues().Set(float64(count))
}

// SetEstablishedConnCount sets the number of established connections.
func (s *ServerMetrics) SetEstablishedConnCount(count int) {
	s.establishedConns.WithLabelValues().Set(float64(count))
}

// ConnectionClosedReason is why an established end-to-end connection was removed.
type ConnectionClosedReason string

const (
	ConnectionClosedCloseResponse ConnectionClosedReason = "close_rsp"      // CLOSE_RSP received from the agent; the close handshake completed.
	ConnectionClosedFrontendClose ConnectionClosedReason = "frontend_close" // The frontend stream ended while the connection was still established.
	ConnectionClosedBackendClose  ConnectionClosedReason = "backend_close"  // The agent connection ended while the connection was still established.
	ConnectionClosedSendResponse  ConnectionClosedReason = "send_rsp"       // Established, but the DIAL_RSP could not be delivered to the frontend.
)

// ObserveEstablishedConnectionsClosed records count established connections removed for reason.
func (s *ServerMetrics) ObserveEstablishedConnectionsClosed(reason ConnectionClosedReason, count int) {
	if count == 0 {
		return
	}
	s.establishedClosed.WithLabelValues(string(reason)).Add(float64(count))
}

// FullRecvChannel retrieves the metric for counting full receive channels.
func (s *ServerMetrics) FullRecvChannel(serviceMethod string) prometheus.Gauge {
	return s.fullRecvChannels.With(prometheus.Labels{"service_method": serviceMethod})
}

// FullFrontendWriteQueues returns the number of per-connection frontend write
// queues currently at capacity.
func (s *ServerMetrics) FullFrontendWriteQueues() prometheus.Gauge {
	return s.fullWriteQueues.WithLabelValues()
}

// BlockedFrontendWriteChannels returns the number of backend receive loops
// currently blocked enqueueing to a full frontend write channel.
func (s *ServerMetrics) BlockedFrontendWriteChannels() prometheus.Gauge {
	return s.blockedWriteChannels.WithLabelValues()
}

type DialFailureReason string

const (
	DialFailureNoAgent              DialFailureReason = "no_agent"              // No available agent is connected.
	DialFailureErrorResponse        DialFailureReason = "error_response"        // Dial failure reported by the agent back to the server.
	DialFailureUnrecognizedResponse DialFailureReason = "unrecognized_response" // Dial repsonse received for unrecognozide dial ID.
	DialFailureSendResponse         DialFailureReason = "send_rsp"              // Successful dial response from agent, but failed to send to frontend.
	DialFailureBackendClose         DialFailureReason = "backend_close"         // Received a DIAL_CLS from the backend before the dial completed.
	DialFailureBackendDialTimeout   DialFailureReason = "backend_dial_timeout"  // Timed out sending DIAL_REQ to or waiting for DIAL_RSP from the backend.
	DialFailureFrontendClose        DialFailureReason = "frontend_close"        // Received a DIAL_CLS from the frontend before the dial completed.
)

func (s *ServerMetrics) ObserveDialFailure(reason DialFailureReason) {
	s.dialFailures.With(prometheus.Labels{"reason": string(reason)}).Inc()
}

func (s *ServerMetrics) ObservePacket(segment commonmetrics.Segment, packetType client.PacketType) {
	commonmetrics.ObservePacket(s.streamPackets, segment, packetType)
}

func (s *ServerMetrics) ObserveStreamErrorNoPacket(segment commonmetrics.Segment, err error) {
	commonmetrics.ObserveStreamErrorNoPacket(s.streamErrors, segment, err)
}

func (s *ServerMetrics) ObserveStreamError(segment commonmetrics.Segment, err error, packetType client.PacketType) {
	commonmetrics.ObserveStreamError(s.streamErrors, segment, err, packetType)
}

func (s *ServerMetrics) ObserveLeaseDeleteLatency(httpCode int, latency time.Duration) {
	s.leaseDeleteLatencies.WithLabelValues(strconv.Itoa(httpCode)).Observe(latency.Seconds())
}

func (s *ServerMetrics) ObserveLeaseDelete(httpCode int, reason string) {
	s.leaseDeletes.WithLabelValues(strconv.Itoa(httpCode), reason).Inc()
}

func (s *ServerMetrics) ObserveLeaseListLatency(httpCode int, latency time.Duration) {
	s.leaseListLatencies.WithLabelValues(strconv.Itoa(httpCode)).Observe(latency.Seconds())
}

func (s *ServerMetrics) ObserveLeaseList(httpCode int, reason string) {
	s.leaseLists.WithLabelValues(strconv.Itoa(httpCode), reason).Inc()
}
