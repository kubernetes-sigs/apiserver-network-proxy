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

package server

import (
	"context"
	"errors"
	"testing"

	"sigs.k8s.io/apiserver-network-proxy/pkg/server/metrics"
	"sigs.k8s.io/apiserver-network-proxy/pkg/server/proxystrategies"
	"sigs.k8s.io/apiserver-network-proxy/proto/header"
)

func assertCIDRRoute(t *testing.T, m *DestCIDRBackendManager, dest string, want *Backend) {
	t.Helper()
	got, err := m.Backend(genContext([]proxystrategies.ProxyStrategy{proxystrategies.ProxyStrategyDestCIDR}, dest))
	if want == nil {
		var notFound *ErrNotFound
		if got != nil || !errors.As(err, &notFound) {
			t.Fatalf("Backend(%q) = %p, %v; want nil, ErrNotFound", dest, got, err)
		}
	} else if err != nil || got != want {
		t.Fatalf("Backend(%q) = %p, %v; want %p, nil", dest, got, err, want)
	}
}

func TestDestCIDRLongestPrefix(t *testing.T) {
	m := NewDestCIDRBackendManager()
	exact := &Backend{idents: header.Identifiers{CIDR: []string{"10.20.30.40/32", "2001:db8:0:1::a/128"}}}
	subnet := &Backend{idents: header.Identifiers{CIDR: []string{"10.20.30.129/25", "2001:db8:0:1::1/63"}}}
	fallback := &Backend{idents: header.Identifiers{CIDR: []string{"::/0", "0.0.0.0/0"}}}
	m.AddBackend(exact)
	m.AddBackend(subnet)
	m.AddBackend(fallback)
	for _, tc := range []struct {
		dest string
		want *Backend
	}{
		{"10.20.30.40:443", exact},
		{"[::ffff:10.20.30.40]:443", exact},
		{"::ffff:10.20.30.128", subnet},
		{"[::ffff:10.20.30.127]:443", fallback},
		{"10.20.30.128", subnet},
		{"10.20.30.127", fallback},
		{"[2001:db8:0:1::a]:80", exact},
		{"[2001:db8:0:1::a]", exact},
		{"2001:db8::1", subnet},
		{"2001:db8:0:2::1", fallback},
		{"example.test:80", nil},
		{"", nil},
		{"1.2.3.400", nil},
	} {
		t.Run(tc.dest, func(t *testing.T) {
			assertCIDRRoute(t, m, tc.dest, tc.want)
		})
	}
	m.RemoveBackend(fallback)
	assertCIDRRoute(t, m, "10.20.30.127", nil)
	assertCIDRRoute(t, m, "2001:db8:0:2::1", nil)
	assertCIDRRoute(t, m, "::ffff:10.20.30.40", exact)
	assertCIDRRoute(t, m, "::ffff:10.20.30.127", nil)
	m.AddBackend(&Backend{idents: header.Identifiers{CIDR: []string{"::/0"}}})
	assertCIDRRoute(t, m, "::ffff:10.20.30.40", exact)
	assertCIDRRoute(t, m, "::ffff:10.20.30.127", nil)
	var notFound *ErrNotFound
	if _, err := m.Backend(context.Background()); !errors.As(err, &notFound) {
		t.Fatalf("Backend without destination: got %v, want ErrNotFound", err)
	}
}

func TestDestCIDRMappedPrefixes(t *testing.T) {
	for _, tc := range []struct {
		prefix string
		match  string
		miss   string
		mapped bool
	}{
		{"::ffff:10.42.1.9/120", "10.42.1.2", "10.42.2.2", true},
		{"::ffff:10.42.1.2/128", "10.42.1.2", "10.42.1.3", true},
		{"::ffff:0.0.0.0/96", "192.0.2.1", "2001:db8::1", true},
		{"::ffff:10.42.1.9/95", "::fffe:1:2", "10.42.1.2", false},
	} {
		t.Run(tc.prefix, func(t *testing.T) {
			m := NewDestCIDRBackendManager()
			advertised := &Backend{idents: header.Identifiers{CIDR: []string{tc.prefix}}}
			m.AddBackend(advertised)
			assertCIDRRoute(t, m, tc.match, advertised)
			var mappedWant *Backend
			if tc.mapped {
				mappedWant = advertised
			}
			assertCIDRRoute(t, m, "[::ffff:10.42.1.2]:443", mappedWant)
			assertCIDRRoute(t, m, tc.miss, nil)
			m.RemoveBackend(advertised)
			assertCIDRRoute(t, m, tc.match, nil)
		})
	}
}

func TestDestCIDRRegistrations(t *testing.T) {
	metrics.Metrics.Reset()
	t.Cleanup(metrics.Metrics.Reset)
	m := NewDestCIDRBackendManager()
	checkCount := func(want int) {
		t.Helper()
		if got := m.NumBackends(); got != want {
			t.Fatalf("NumBackends() = %d, want %d", got, want)
		}
		if ready, msg := m.Ready(); ready != (want > 0) || (msg == "") != ready {
			t.Fatalf("Ready() = %t, %q with %d backends", ready, msg, want)
		}
		assertTotalReadyBackendsMetric(t, map[string]int{"destCIDR": want})
		assertReadyBackendsMetric(t, want)
	}

	first := &Backend{id: "agent", idents: header.Identifiers{
		CIDR: []string{"bad", "10.0.0.9/24", "10.0.0.0/24", "::ffff:10.0.0.1/120", "2001:db8::123/64"},
	}}
	second := &Backend{id: "agent", idents: header.Identifiers{CIDR: []string{"10.0.0.2/24"}}}
	checkCount(0)
	m.AddBackend(&Backend{idents: header.Identifiers{Host: []string{"10.0.0.0/24"}, CIDR: []string{"::1/129"}}})
	m.addBackend("10.0.0.0/24", header.Host, first)
	checkCount(0)
	m.AddBackend(first)
	m.AddBackend(first)
	checkCount(1)
	m.AddBackend(second)
	m.removeBackend("10.0.0.0/24", header.Host, first)
	checkCount(2)
	assertCIDRRoute(t, m, "10.0.0.7", first)
	m.RemoveBackend(first)
	checkCount(1)
	m.RemoveBackend(first)
	checkCount(1)
	assertCIDRRoute(t, m, "10.0.0.7", second)
	assertCIDRRoute(t, m, "2001:db8::1", nil)
	m.RemoveBackend(second)
	checkCount(0)
	assertCIDRRoute(t, m, "10.0.0.7", nil)

	m.AddBackend(first)
	m.AddBackend(second)
	checkCount(2)
	m.RemoveBackend(second)
	checkCount(1)
	assertCIDRRoute(t, m, "10.0.0.7", first)
	m.removeBackend("10.0.0.0/24", header.CIDR, first)
	checkCount(1)
	assertCIDRRoute(t, m, "2001:db8::1", first)
	m.RemoveBackend(first)
	checkCount(0)
}

func TestDestCIDRDraining(t *testing.T) {
	m := NewDestCIDRBackendManager()
	wide := &Backend{idents: header.Identifiers{CIDR: []string{"10.0.0.0/8"}}}
	first := &Backend{idents: header.Identifiers{CIDR: []string{"10.0.0.0/24"}}}
	second := &Backend{idents: first.idents}
	m.AddBackend(wide)
	m.AddBackend(first)
	m.AddBackend(second)
	first.SetDraining()
	assertCIDRRoute(t, m, "10.0.0.1", second)
	second.SetDraining()
	assertCIDRRoute(t, m, "10.0.0.1", first)
	m.RemoveBackend(first)
	assertCIDRRoute(t, m, "10.0.0.1", second)
	m.RemoveBackend(second)
	assertCIDRRoute(t, m, "10.0.0.1", wide)
}
