/*
Copyright 2026 The Kubernetes Authors.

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
	"os"
	"path/filepath"
	"slices"
	"testing"

	"sigs.k8s.io/apiserver-network-proxy/cmd/server/app/options"
	"sigs.k8s.io/apiserver-network-proxy/pkg/server"
	proxytesting "sigs.k8s.io/apiserver-network-proxy/pkg/testing"
)

func TestRunUDSFrontendServerListenError(t *testing.T) {
	for _, mode := range []string{server.ModeGRPC, server.ModeHTTPConnect} {
		t.Run(mode, func(t *testing.T) {
			o := options.NewProxyRunOptions()
			o.Mode = mode
			o.UdsName = filepath.Join(t.TempDir(), "missing", "s.sock")

			p := &Proxy{}
			stop, err := p.runUDSFrontendServer(context.Background(), o, &server.ProxyServer{})
			if err == nil {
				stop(context.Background())
				t.Fatal("expected error for unlistenable UDS path")
			}
		})
	}
}

func TestGetTLSConfigSetsCurvePreferences(t *testing.T) {
	ca := proxytesting.NewTestCA(t, "ca")
	serverCert, serverKey := ca.IssueServing(t, "server", "proxy.test")

	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	caFile := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(certFile, serverCert, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, serverKey, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caFile, ca.PEM, 0600); err != nil {
		t.Fatal(err)
	}

	groups := []string{"x25519", "secp256r1"}
	want := []tls.CurveID{tls.X25519, tls.CurveP256}

	p := &Proxy{}

	// Without a CA file the server does not require client certificates.
	tlsConfig, err := p.getTLSConfig("", certFile, keyFile, nil, groups, "VersionTLS12")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tlsConfig.CurvePreferences, want) {
		t.Fatalf("CurvePreferences = %v, want %v", tlsConfig.CurvePreferences, want)
	}

	// With a CA file the server requires and verifies client certificates;
	// the groups must reach this branch's config too.
	tlsConfig, err = p.getTLSConfig(caFile, certFile, keyFile, nil, groups, "VersionTLS12")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tlsConfig.CurvePreferences, want) {
		t.Fatalf("CurvePreferences = %v, want %v", tlsConfig.CurvePreferences, want)
	}

	// No groups configured means Go's default group selection.
	tlsConfig, err = p.getTLSConfig(caFile, certFile, keyFile, nil, nil, "VersionTLS12")
	if err != nil {
		t.Fatal(err)
	}
	if len(tlsConfig.CurvePreferences) != 0 {
		t.Fatalf("CurvePreferences = %v, want none", tlsConfig.CurvePreferences)
	}
}
