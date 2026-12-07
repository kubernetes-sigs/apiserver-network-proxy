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

package util //nolint:revive

import (
	"crypto/tls"
	"testing"
)

const (
	failed  = "\u2717"
	succeed = "\u2713"
)

func TestRemovePortFromHost(t *testing.T) {
	tests := []struct {
		name     string
		origHost string
		expect   string
	}{
		{"Domain&Port", "localhost:8080", "localhost"},
		{"Domain", "localhost", "localhost"},
		{"IPv4&Port", "192.168.0.1:8080", "192.168.0.1"},
		{"ShortestIPv6", "::", "::"},
		{"IPv6", "9878::7675:1292:9183:7562", "9878::7675:1292:9183:7562"},
		{"IPv6&Port", "[alsk:1204:1020::1292]:8080", "alsk:1204:1020::1292"},
		{"FQDN", " www.kubernetes.test:8080", " www.kubernetes.test"},
	}

	for _, tt := range tests {
		st := tt
		tf := func(t *testing.T) {
			t.Parallel()
			t.Logf("\tTestCase: %s", st.name)
			{
				get := RemovePortFromHost(st.origHost)
				if get != st.expect {
					t.Fatalf("\t%s\texpect %v, but get %v", failed, st.expect, get)
				}
				t.Logf("\t%s\texpect %v, get %v", succeed, st.expect, get)

			}
		}
		t.Run(st.name, tf)
	}
}

func TestGetTLSVersion(t *testing.T) {
	tests := []struct {
		name        string
		versionName string
		expected    uint16
		expectError bool
	}{
		{"EmptyDefaultsToTLS12", "", tls.VersionTLS12, false},
		{"VersionTLS10", "VersionTLS10", tls.VersionTLS10, false},
		{"VersionTLS11", "VersionTLS11", tls.VersionTLS11, false},
		{"VersionTLS12", "VersionTLS12", tls.VersionTLS12, false},
		{"VersionTLS13", "VersionTLS13", tls.VersionTLS13, false},
		{"InvalidVersion", "VersionTLS99", 0, true},
	}

	for _, tt := range tests {
		st := tt
		t.Run(st.name, func(t *testing.T) {
			t.Parallel()
			got, err := GetTLSVersion(st.versionName)
			if st.expectError {
				if err == nil {
					t.Fatalf("\t%s\texpected error for input %q, but got none", failed, st.versionName)
				}
				t.Logf("\t%s\tgot expected error: %v", succeed, err)
				return
			}
			if err != nil {
				t.Fatalf("\t%s\tunexpected error for input %q: %v", failed, st.versionName, err)
			}
			if got != st.expected {
				t.Fatalf("\t%s\texpect %v, but got %v", failed, st.expected, got)
			}
			t.Logf("\t%s\texpect %v, got %v", succeed, st.expected, got)
		})
	}
}

func TestGetTLSCurveID(t *testing.T) {
	tcs := map[string]struct {
		name     string
		expected tls.CurveID
		ok       bool
	}{
		"iana name":           {name: "x25519", expected: tls.X25519, ok: true},
		"iana name uppercase": {name: "X25519MLKEM768", expected: tls.X25519MLKEM768, ok: true},
		"go string name":      {name: "CurveP256", expected: tls.CurveP256, ok: true},
		"short alias":         {name: "p384", expected: tls.CurveP384, ok: true},
		"mixed case":          {name: "SecP384r1MLKEM1024", expected: tls.SecP384r1MLKEM1024, ok: true},
		"unknown name":        {name: "FutureGroup", expected: 0, ok: false},
	}

	for desc, tc := range tcs {
		got, ok := GetTLSCurveID(tc.name)
		if ok != tc.ok {
			t.Errorf("[%s] GetTLSCurveID(%q) ok = %v, expected %v", desc, tc.name, ok, tc.ok)
		}
		if got != tc.expected {
			t.Errorf("[%s] GetTLSCurveID(%q) = %d, expected %d", desc, tc.name, got, tc.expected)
		}
	}
}

func TestGetTLSCurveIDs(t *testing.T) {
	curves, unrecognized := GetTLSCurveIDs([]string{"x25519", "FutureGroup", "secp256r1"})
	if len(curves) != 2 {
		t.Errorf("expected 2 parsed curves, got %d: %v", len(curves), curves)
	}
	if len(curves) == 2 && (curves[0] != tls.X25519 || curves[1] != tls.CurveP256) {
		t.Errorf("unexpected parsed curves: %v", curves)
	}
	if len(unrecognized) != 1 || unrecognized[0] != "FutureGroup" {
		t.Errorf("expected unrecognized [FutureGroup], got %v", unrecognized)
	}

	// duplicates pass through; deduplication is left to the consumer
	curves, unrecognized = GetTLSCurveIDs([]string{"P256", "secp256r1"})
	if len(curves) != 2 || len(unrecognized) != 0 {
		t.Errorf("expected duplicates to pass through, got curves %v unrecognized %v", curves, unrecognized)
	}

	curves, _ = GetTLSCurveIDs(nil)
	if len(curves) != 0 {
		t.Errorf("expected no curves for nil input, got %v", curves)
	}
}

func TestIsTLS13OnlyCurve(t *testing.T) {
	for _, curve := range []tls.CurveID{tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024} {
		if !IsTLS13OnlyCurve(curve) {
			t.Errorf("IsTLS13OnlyCurve(%d) = false, expected true", uint16(curve))
		}
	}
	for _, curve := range []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384, tls.CurveP521} {
		if IsTLS13OnlyCurve(curve) {
			t.Errorf("IsTLS13OnlyCurve(%d) = true, expected false", uint16(curve))
		}
	}
}
