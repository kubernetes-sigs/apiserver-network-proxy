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
	"fmt"
	"strings"
)

// containIPv6Addr checks if the given host identity contains an
// IPv6 address
func containIPv6Addr(host string) bool {
	// the shortest IPv6 address is ::
	return len(strings.Split(host, ":")) > 2
}

// containPortIPv6 checks if the host that contains an IPv6 address
// also contains a port number
func containPortIPv6(host string) bool {
	// based on to RFC 3986, section 3.2.2, host identified by an
	// IPv6 is distinguished by enclosing the IP literal within square
	// brackets ("[" and "]")
	return strings.ContainsRune(host, '[')
}

// RemovePortFromHost removes port number from the host address that
// may be of the form "<host>:<port>" where the <host> can be an either
// an IPv4/6 address or a domain name
func RemovePortFromHost(host string) string {
	if !containIPv6Addr(host) {
		return strings.Split(host, ":")[0]
	}
	if containPortIPv6(host) {
		host = host[:strings.LastIndexByte(host, ':')]
	}
	return strings.Trim(host, "[]")
}

// GetAcceptedCiphers returns all the ciphers supported by the crypto/tls package
func GetAcceptedCiphers() map[string]uint16 {
	acceptedCiphers := make(map[string]uint16, len(tls.CipherSuites()))
	for _, v := range tls.CipherSuites() {
		acceptedCiphers[v.Name] = v.ID
	}
	return acceptedCiphers
}

// tlsVersions maps TLS version name strings to their crypto/tls constant values.
var tlsVersions = map[string]uint16{
	"VersionTLS10": tls.VersionTLS10,
	"VersionTLS11": tls.VersionTLS11,
	"VersionTLS12": tls.VersionTLS12,
	"VersionTLS13": tls.VersionTLS13,
}

// GetTLSVersion returns the TLS version ID for the given version name.
// If the name is empty, it returns the default (TLS 1.2).
// Returns an error if the name is not recognized.
func GetTLSVersion(versionName string) (uint16, error) {
	if versionName == "" {
		return tls.VersionTLS12, nil
	}
	version, ok := tlsVersions[versionName]
	if !ok {
		return 0, fmt.Errorf("unsupported TLS version %q, supported values are: VersionTLS10, VersionTLS11, VersionTLS12, VersionTLS13", versionName)
	}
	return version, nil
}

// tlsCurves maps lowercase TLS named group (key exchange group) names to their
// crypto/tls constant values. Unlike cipher suites, which can be enumerated via
// tls.CipherSuites(), crypto/tls provides no API to enumerate the supported
// groups, so this table is maintained by hand. Accepted names are the IANA
// registered names from the "TLS Supported Groups" registry
// (https://www.iana.org/assignments/tls-parameters/tls-parameters.xhtml#tls-parameters-8),
// the names produced by tls.CurveID.String (e.g. "CurveP256"), and the short
// "P256"-style aliases; matching is case-insensitive.
var tlsCurves = map[string]tls.CurveID{
	"x25519":             tls.X25519,
	"p256":               tls.CurveP256,
	"curvep256":          tls.CurveP256,
	"secp256r1":          tls.CurveP256,
	"p384":               tls.CurveP384,
	"curvep384":          tls.CurveP384,
	"secp384r1":          tls.CurveP384,
	"p521":               tls.CurveP521,
	"curvep521":          tls.CurveP521,
	"secp521r1":          tls.CurveP521,
	"x25519mlkem768":     tls.X25519MLKEM768,
	"secp256r1mlkem768":  tls.SecP256r1MLKEM768,
	"secp384r1mlkem1024": tls.SecP384r1MLKEM1024,
}

// GetTLSCurveID returns the tls.CurveID for the given group name, matched
// case-insensitively against the table above.
func GetTLSCurveID(curveName string) (tls.CurveID, bool) {
	id, ok := tlsCurves[strings.ToLower(curveName)]
	return id, ok
}

// GetTLSCurveIDs converts a list of TLS group names to tls.CurveID values for
// use as tls.Config.CurvePreferences. Unrecognized names are returned
// separately so callers can reject them.
func GetTLSCurveIDs(curveNames []string) ([]tls.CurveID, []string) {
	curves := make([]tls.CurveID, 0, len(curveNames))
	unrecognized := make([]string, 0)
	for _, name := range curveNames {
		if id, ok := GetTLSCurveID(name); ok {
			curves = append(curves, id)
		} else {
			unrecognized = append(unrecognized, name)
		}
	}
	return curves, unrecognized
}

// tls13OnlyCurves lists the groups usable only with TLS 1.3: the
// post-quantum hybrid key exchanges.
var tls13OnlyCurves = map[tls.CurveID]bool{
	tls.X25519MLKEM768:     true,
	tls.SecP256r1MLKEM768:  true,
	tls.SecP384r1MLKEM1024: true,
}

// IsTLS13OnlyCurve reports whether the group can only be used with TLS 1.3.
func IsTLS13OnlyCurve(id tls.CurveID) bool {
	return tls13OnlyCurves[id]
}
