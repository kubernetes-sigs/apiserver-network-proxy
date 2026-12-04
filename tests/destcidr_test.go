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

package tests

import (
	"net"
	"net/http/httptest"
	"testing"

	"sigs.k8s.io/apiserver-network-proxy/pkg/server"
	"sigs.k8s.io/apiserver-network-proxy/tests/framework"
)

func TestDestCIDRRouting(t *testing.T) {
	endpoint := httptest.NewServer(newEchoServer("hello"))
	defer endpoint.Close()
	_, port, err := net.SplitHostPort(endpoint.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, strategies, cidr, host, wantAgent string
	}{
		{"matching IP", "destCIDR,defaultRoute", "127.0.0.0/8", "127.0.0.1", "cidr"},
		{"mapped IP", "destCIDR,defaultRoute", "127.0.0.0/8", "::ffff:127.0.0.1", "cidr"},
		{"mapped prefix", "destCIDR,defaultRoute", "::ffff:127.0.0.0/104", "127.0.0.1", "cidr"},
		{"unmatched IP", "destCIDR,defaultRoute", "192.0.2.0/24", "127.0.0.1", "fallback"},
		{"hostname", "destCIDR,defaultRoute", "127.0.0.0/8", "localhost", "fallback"},
		{"CIDR disabled", "destHost,defaultRoute", "127.0.0.0/8", "127.0.0.1", "fallback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ps, err := Framework.ProxyServerRunner.Start(t, framework.ProxyServerOpts{
				ServerCount: 1, Mode: server.ModeGRPC, ProxyStrategies: tc.strategies,
			})
			if err != nil {
				t.Fatal(err)
			}
			var other framework.Agent
			for _, opts := range []framework.AgentOpts{
				{AgentID: "cidr", AgentIdentifiers: "cidr=" + tc.cidr + "&host=cidr-agent.invalid"},
				{AgentID: "fallback", AgentIdentifiers: "default-route=true"},
			} {
				opts.ServerAddr = ps.AgentAddr()
				a, err := Framework.AgentRunner.Start(t, opts)
				if err != nil {
					t.Fatal(err)
				}
				if opts.AgentID != tc.wantAgent {
					other = a
				}
			}
			waitForConnectedAgentCount(t, 2, ps)

			url := "http://" + net.JoinHostPort(tc.host, port)
			c, err := createGrpcTunnelClient(t.Context(), ps.FrontAddr(), url)
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseIdleConnections()
			if _, err := clientRequest(c, url); err != nil {
				t.Fatal(err)
			}

			// A single-use tunnel can only carry the second request if its agent is still connected.
			other.Stop()
			waitForConnectedAgentCount(t, 1, ps)
			body, err := clientRequest(c, url)
			if err != nil || string(body) != "hello" {
				t.Fatalf("expected tunnel through %s to survive: body=%q, err=%v", tc.wantAgent, body, err)
			}
		})
	}
}
