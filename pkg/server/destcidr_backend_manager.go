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
	"net/netip"
	"slices"
	"sync"

	"k8s.io/klog/v2"
	"sigs.k8s.io/apiserver-network-proxy/pkg/server/metrics"
	"sigs.k8s.io/apiserver-network-proxy/pkg/server/proxystrategies"
	"sigs.k8s.io/apiserver-network-proxy/proto/header"
)

// DestCIDRBackendManager routes IP destinations to the longest advertised prefix.
type DestCIDRBackendManager struct {
	mu       sync.RWMutex
	backends map[netip.Prefix][]*Backend
	// prefixCounts tracks distinct registered prefixes per connection.
	prefixCounts map[*Backend]int
}

var _ BackendManager = (*DestCIDRBackendManager)(nil)

func NewDestCIDRBackendManager() *DestCIDRBackendManager {
	m := &DestCIDRBackendManager{
		backends:     make(map[netip.Prefix][]*Backend),
		prefixCounts: make(map[*Backend]int),
	}
	m.updateMetrics()
	return m
}

func (m *DestCIDRBackendManager) updateMetrics() {
	metrics.Metrics.SetBackendCountDeprecated(len(m.prefixCounts))
	metrics.Metrics.SetTotalBackendCount(proxystrategies.ProxyStrategyDestCIDR, len(m.prefixCounts))
}

func normalizeCIDRPrefix(prefix netip.Prefix) netip.Prefix {
	if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
		prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
	}
	return prefix.Masked()
}

func (m *DestCIDRBackendManager) AddBackend(backend *Backend) {
	for _, identifier := range backend.GetAgentIdentifiers().CIDR {
		m.addBackend(identifier, header.CIDR, backend)
	}
}

func (m *DestCIDRBackendManager) addBackend(identifier string, idType header.IdentifierType, backend *Backend) {
	if idType != header.CIDR {
		klog.Errorf("Cannot register identifier of type %q for destCIDR", idType)
		return
	}
	prefix, err := netip.ParsePrefix(identifier)
	if err != nil {
		klog.Warningf("Ignoring invalid CIDR %q from agent %q: %v", identifier, backend.GetAgentID(), err)
		return
	}
	prefix = normalizeCIDRPrefix(prefix)
	m.mu.Lock()
	defer m.mu.Unlock()
	backends := m.backends[prefix]
	if !slices.Contains(backends, backend) {
		m.backends[prefix] = append(backends, backend)
		m.prefixCounts[backend]++
		if m.prefixCounts[backend] == 1 {
			m.updateMetrics()
		}
	}
}

func (m *DestCIDRBackendManager) RemoveBackend(backend *Backend) {
	for _, identifier := range backend.GetAgentIdentifiers().CIDR {
		m.removeBackend(identifier, header.CIDR, backend)
	}
}

func (m *DestCIDRBackendManager) removeBackend(identifier string, idType header.IdentifierType, backend *Backend) {
	if idType != header.CIDR {
		klog.Errorf("Cannot remove identifier of type %q for destCIDR", idType)
		return
	}
	prefix, err := netip.ParsePrefix(identifier)
	if err != nil {
		return // Skipped during registration.
	}
	prefix = normalizeCIDRPrefix(prefix)
	m.mu.Lock()
	defer m.mu.Unlock()
	backends := m.backends[prefix]
	i := slices.Index(backends, backend)
	if i < 0 {
		return
	}
	if len(backends) == 1 {
		delete(m.backends, prefix)
	} else {
		m.backends[prefix] = slices.Delete(backends, i, i+1)
	}
	m.prefixCounts[backend]--
	if m.prefixCounts[backend] == 0 {
		delete(m.prefixCounts, backend)
		m.updateMetrics()
	}
}

func (m *DestCIDRBackendManager) Backend(ctx context.Context) (*Backend, error) {
	host, _ := ctx.Value(destCIDRKey).(string)
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return nil, &ErrNotFound{}
	}
	addr = addr.Unmap()
	m.mu.RLock()
	defer m.mu.RUnlock()
	// Probe the destination's ancestors instead of walking all advertised prefixes.
	for bits := addr.BitLen(); bits >= 0; bits-- {
		backends := m.backends[netip.PrefixFrom(addr, bits).Masked()]
		if len(backends) == 0 {
			continue
		}
		for _, backend := range backends {
			if !backend.IsDraining() {
				return backend, nil
			}
		}
		return backends[0], nil
	}
	return nil, &ErrNotFound{}
}

func (m *DestCIDRBackendManager) NumBackends() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.prefixCounts)
}

func (m *DestCIDRBackendManager) Ready() (bool, string) {
	if m.NumBackends() == 0 {
		return false, "no connection to any proxy agent"
	}
	return true, ""
}
