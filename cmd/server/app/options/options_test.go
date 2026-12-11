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

package options

import (
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

/*
 * TestDefaultServerOptions is intended to ensure we do not make a backward incompatible
 * change to the default flag values for the ANP server.
 */
func TestDefaultServerOptions(t *testing.T) {
	defaultServerOptions := NewProxyRunOptions()
	assertDefaultValue(t, "ServerCert", defaultServerOptions.ServerCert, "")
	assertDefaultValue(t, "ServerKey", defaultServerOptions.ServerKey, "")
	assertDefaultValue(t, "ServerCaCert", defaultServerOptions.ServerCaCert, "")
	assertDefaultValue(t, "ClusterCert", defaultServerOptions.ClusterCert, "")
	assertDefaultValue(t, "ClusterKey", defaultServerOptions.ClusterKey, "")
	assertDefaultValue(t, "ClusterCaCert", defaultServerOptions.ClusterCaCert, "")
	assertDefaultValue(t, "Mode", defaultServerOptions.Mode, "grpc")
	assertDefaultValue(t, "UdsName", defaultServerOptions.UdsName, "")
	assertDefaultValue(t, "DeleteUDSFile", defaultServerOptions.DeleteUDSFile, true)
	assertDefaultValue(t, "ServerPort", defaultServerOptions.ServerPort, 8090)
	assertDefaultValue(t, "ServerBindAddress", defaultServerOptions.ServerBindAddress, "")
	assertDefaultValue(t, "AgentPort", defaultServerOptions.AgentPort, 8091)
	assertDefaultValue(t, "AgentBindAddress", defaultServerOptions.AgentBindAddress, "")
	assertDefaultValue(t, "HealthPort", defaultServerOptions.HealthPort, 8092)
	assertDefaultValue(t, "HealthBindAddress", defaultServerOptions.HealthBindAddress, "")
	assertDefaultValue(t, "AdminPort", defaultServerOptions.AdminPort, 8095)
	assertDefaultValue(t, "AdminBindAddress", defaultServerOptions.AdminBindAddress, "127.0.0.1")
	assertDefaultValue(t, "KeepaliveTime", defaultServerOptions.KeepaliveTime, 1*time.Hour)
	assertDefaultValue(t, "KeepaliveTimeout", defaultServerOptions.KeepaliveTimeout, 20*time.Second)
	assertDefaultValue(t, "FrontendKeepaliveTime", defaultServerOptions.FrontendKeepaliveTime, 1*time.Hour)
	assertDefaultValue(t, "EnableProfiling", defaultServerOptions.EnableProfiling, false)
	assertDefaultValue(t, "EnableContentionProfiling", defaultServerOptions.EnableContentionProfiling, false)
	assertDefaultValue(t, "ServerCount", defaultServerOptions.ServerCount, 1)
	assertDefaultValue(t, "AgentNamespace", defaultServerOptions.AgentNamespace, "")
	assertDefaultValue(t, "AgentServiceAccount", defaultServerOptions.AgentServiceAccount, "")
	assertDefaultValue(t, "KubeconfigPath", defaultServerOptions.KubeconfigPath, "")
	assertDefaultValue(t, "KubeconfigQPS", defaultServerOptions.KubeconfigQPS, float32(0))
	assertDefaultValue(t, "KubeconfigBurst", defaultServerOptions.KubeconfigBurst, 0)
	assertDefaultValue(t, "AuthenticationAudience", defaultServerOptions.AuthenticationAudience, "")
	assertDefaultValue(t, "ProxyStrategies", defaultServerOptions.ProxyStrategies, "default")
	assertDefaultValue(t, "CipherSuites", defaultServerOptions.CipherSuites, make([]string, 0))
	assertDefaultValue(t, "TLSMinVersion", defaultServerOptions.TLSMinVersion, "")
	assertDefaultValue(t, "TLSGroups", defaultServerOptions.TLSGroups, make([]string, 0))
	assertDefaultValue(t, "EnableTLSCertificateReload", defaultServerOptions.EnableTLSCertificateReload, false)
	assertDefaultValue(t, "XfrChannelSize", defaultServerOptions.XfrChannelSize, 10)
	assertDefaultValue(t, "FrontendWriteChannelSize", defaultServerOptions.FrontendWriteChannelSize, 10)
	assertDefaultValue(t, "APIContentType", defaultServerOptions.APIContentType, "application/vnd.kubernetes.protobuf")
	assertDefaultValue(t, "GracefulShutdownTimeout", defaultServerOptions.GracefulShutdownTimeout, 0*time.Second)
	assertDefaultValue(t, "BackendDialTimeout", defaultServerOptions.BackendDialTimeout, 0*time.Second)

}

func assertDefaultValue(t *testing.T, fieldName string, actual, expected interface{}) {
	t.Helper()
	assert.IsType(t, expected, actual, "For field %s, got the wrong type.", fieldName)
	assert.Equal(t, expected, actual, "For field %s, got the wrong value.", fieldName)
}

func TestValidate(t *testing.T) {
	tempFile, err := os.CreateTemp("", "server-ca-cert")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	defer os.Remove(tempFile.Name())
	tempFile.Close()

	_, nonExistentErr := os.Stat("non-existent-file.crt")

	for desc, tc := range map[string]struct {
		field    string
		value    interface{}
		expected error
	}{
		"ServerCaCert empty in TCP mode": {
			field:    "ServerCaCert",
			value:    "",
			expected: fmt.Errorf("server ca cert must be set when in TCP mode (uds-name is empty)"),
		},
		"ServerCaCert non-existent in TCP mode": {
			field:    "ServerCaCert",
			value:    "non-existent-file.crt",
			expected: fmt.Errorf("error checking server CA cert non-existent-file.crt, got %v", nonExistentErr),
		},
		"default": {
			field:    "",
			value:    nil,
			expected: nil,
		},
		"ReservedServerPort": {
			field:    "ServerPort",
			value:    1023,
			expected: fmt.Errorf("please do not try to use reserved port 1023 for the server port"),
		},
		"StartValidServerPort": {
			field:    "ServerPort",
			value:    1024,
			expected: nil,
		},
		"EndValidServerPort": {
			field:    "ServerPort",
			value:    49151,
			expected: nil,
		},
		"StartEphemeralServerPort": {
			field:    "ServerPort",
			value:    49152,
			expected: fmt.Errorf("please do not try to use ephemeral port 49152 for the server port"),
		},
		"ReservedAdminPort": {
			field:    "AdminPort",
			value:    1023,
			expected: fmt.Errorf("please do not try to use reserved port 1023 for the admin port"),
		},
		"StartValidAdminPort": {
			field:    "AdminPort",
			value:    1024,
			expected: nil,
		},
		"EndValidAdminPort": {
			field:    "AdminPort",
			value:    49151,
			expected: nil,
		},
		"StartEphemeralAdminPort": {
			field:    "AdminPort",
			value:    49152,
			expected: fmt.Errorf("please do not try to use ephemeral port 49152 for the admin port"),
		},
		"ReservedHealthPort": {
			field:    "HealthPort",
			value:    1023,
			expected: fmt.Errorf("please do not try to use reserved port 1023 for the health port"),
		},
		"StartValidHealthPort": {
			field:    "HealthPort",
			value:    1024,
			expected: nil,
		},
		"EndValidHealthPort": {
			field:    "HealthPort",
			value:    49151,
			expected: nil,
		},
		"StartEphemeralHealthPort": {
			field:    "HealthPort",
			value:    49152,
			expected: fmt.Errorf("please do not try to use ephemeral port 49152 for the health port"),
		},
		"CommaSparatedCipherSuites": {
			field:    "CipherSuites",
			value:    "TLS_AES_256_GCM_SHA384,TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA",
			expected: nil,
		},
		"ValidTLSMinVersion12": {
			field:    "TLSMinVersion",
			value:    "VersionTLS12",
			expected: nil,
		},
		"ValidTLSMinVersion13": {
			field:    "TLSMinVersion",
			value:    "VersionTLS13",
			expected: nil,
		},
		"InvalidTLSMinVersion": {
			field:    "TLSMinVersion",
			value:    "InvalidVersion",
			expected: fmt.Errorf("unsupported TLS version \"InvalidVersion\", supported values are: VersionTLS10, VersionTLS11, VersionTLS12, VersionTLS13"),
		},
		"Empty proxy strategies": {
			field:    "ProxyStrategies",
			value:    "",
			expected: fmt.Errorf("ProxyStrategies cannot be empty"),
		},
		"Invalid proxy strategies": {
			field:    "ProxyStrategies",
			value:    "invalid",
			expected: fmt.Errorf("invalid proxy strategies: unknown proxy strategy: invalid"),
		},
		"ZeroXfrChannelSize": {
			field:    "XfrChannelSize",
			value:    0,
			expected: fmt.Errorf("channel size 0 must be greater than 0"),
		},
		"NegativeXfrChannelSize": {
			field:    "XfrChannelSize",
			value:    -10,
			expected: fmt.Errorf("channel size -10 must be greater than 0"),
		},
		"ZeroFrontendWriteChannelSize": {
			field:    "FrontendWriteChannelSize",
			value:    0,
			expected: nil,
		},
		"NegativeFrontendWriteChannelSize": {
			field:    "FrontendWriteChannelSize",
			value:    -10,
			expected: fmt.Errorf("frontend write channel size -10 must be non-negative"),
		},
		"NegativeGracefulShutdownTimeout": {
			field:    "GracefulShutdownTimeout",
			value:    -1 * time.Second,
			expected: fmt.Errorf("graceful-shutdown-timeout must be >= 0, got -1s"),
		},
		"ZeroGracefulShutdownTimeout": {
			field:    "GracefulShutdownTimeout",
			value:    0 * time.Second,
			expected: nil,
		},
		"PositiveGracefulShutdownTimeout": {
			field:    "GracefulShutdownTimeout",
			value:    30 * time.Second,
			expected: nil,
		},
		"NegativeBackendDialTimeout": {
			field:    "BackendDialTimeout",
			value:    -1 * time.Second,
			expected: fmt.Errorf("backend-dial-timeout must be >= 0, got -1s"),
		},
		"ZeroBackendDialTimeout": {
			field:    "BackendDialTimeout",
			value:    0 * time.Second,
			expected: nil,
		},
		"PositiveBackendDialTimeout": {
			field:    "BackendDialTimeout",
			value:    30 * time.Second,
			expected: nil,
		},
		"ZeroKeepaliveTimeout": {
			field:    "KeepaliveTimeout",
			value:    0 * time.Second,
			expected: fmt.Errorf("keepalive-timeout must be > 0, got 0s"),
		},
		"PositiveKeepaliveTimeout": {
			field:    "KeepaliveTimeout",
			value:    5 * time.Second,
			expected: nil,
		},
	} {
		t.Run(desc, func(t *testing.T) {
			testServerOptions := NewProxyRunOptions()
			if tc.field != "ServerCaCert" {
				testServerOptions.ServerCaCert = tempFile.Name()
			}
			if tc.field == "CipherSuites" {
				testServerOptions.Flags().Set("cipher-suites", tc.value.(string))
			} else if tc.field != "" {
				rv := reflect.ValueOf(testServerOptions)
				rv = rv.Elem()
				fv := rv.FieldByName(tc.field)
				switch reflect.TypeOf(tc.value).Kind() {
				case reflect.String:
					svalue := tc.value.(string)
					fv.SetString(svalue)
				case reflect.Int:
					ivalue := tc.value.(int)
					fv.SetInt(int64(ivalue))
				case reflect.Int64:
					if duration, ok := tc.value.(time.Duration); ok {
						fv.SetInt(int64(duration))
					}
				}
			}
			actual := testServerOptions.Validate()
			assert.IsType(t, tc.expected, actual, "Validation for field %s, got the wrong type.", tc.field)
			assert.Equal(t, tc.expected, actual, "Validation for field %s, got the wrong value.", tc.field)
		})
	}
}

func TestValidateTLSGroups(t *testing.T) {
	tempFile, err := os.CreateTemp("", "server-ca-cert")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	defer os.Remove(tempFile.Name())
	tempFile.Close()

	tcs := map[string]struct {
		groups   []string
		expected error
	}{
		"no groups": {
			groups:   nil,
			expected: nil,
		},
		"valid groups": {
			groups:   []string{"x25519", "secp256r1"},
			expected: nil,
		},
		"an unrecognized name is an error": {
			groups:   []string{"x25519", "FutureGroup"},
			expected: fmt.Errorf("unrecognized TLS groups in --tls-groups: [FutureGroup]"),
		},
		"only unrecognized groups": {
			groups:   []string{"FutureGroup1", "FutureGroup2"},
			expected: fmt.Errorf("unrecognized TLS groups in --tls-groups: [FutureGroup1 FutureGroup2]"),
		},
		"only tls 1.3 groups with min version 1.2": {
			// warns, does not fail: TLS 1.3 clients can still connect
			groups:   []string{"X25519MLKEM768"},
			expected: nil,
		},
	}

	for desc, tc := range tcs {
		o := NewProxyRunOptions()
		o.ServerCaCert = tempFile.Name()
		o.Mode = "grpc"
		o.TLSGroups = tc.groups

		err := o.Validate()
		if tc.expected == nil {
			if err != nil {
				t.Errorf("[%s] unexpected error: %v", desc, err)
			}
			continue
		}
		if err == nil || err.Error() != tc.expected.Error() {
			t.Errorf("[%s] expected error %v, got %v", desc, tc.expected, err)
		}
	}
}

// TestTLSGroupsFlag verifies the comma-separated parsing of --tls-groups.
func TestTLSGroupsFlag(t *testing.T) {
	tempFile, err := os.CreateTemp("", "server-ca-cert")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	defer os.Remove(tempFile.Name())
	tempFile.Close()

	o := NewProxyRunOptions()
	o.ServerCaCert = tempFile.Name()
	o.Mode = "grpc"

	flags := o.Flags()
	if err := flags.Set("tls-groups", "x25519,secp256r1"); err != nil {
		t.Fatalf("failed to set --tls-groups: %v", err)
	}
	assert.Equal(t, []string{"x25519", "secp256r1"}, o.TLSGroups, "--tls-groups should be split on commas")
	if err := o.Validate(); err != nil {
		t.Errorf("unexpected validation error: %v", err)
	}

	// An explicitly empty --tls-groups must produce an empty list, which
	// means Go's default group selection and must not fail validation.
	o = NewProxyRunOptions()
	o.ServerCaCert = tempFile.Name()
	o.Mode = "grpc"
	if err := o.Flags().Set("tls-groups", ""); err != nil {
		t.Fatalf("failed to set --tls-groups to an empty value: %v", err)
	}
	assert.Empty(t, o.TLSGroups, "an empty --tls-groups value should produce an empty list")
	if err := o.Validate(); err != nil {
		t.Errorf("unexpected validation error for an empty --tls-groups: %v", err)
	}
}
