/*
Copyright 2017 The Kubernetes Authors.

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
)

type Direction string

const (
	Namespace = "konnectivity_network_proxy"
	Subsystem = "agent"

	// DirectionToServer indicates that the agent attempts to send a packet
	// to the proxy server.
	DirectionToServer Direction = "to_server"
	// DirectionFromServer indicates that the agent attempts to receive a
	// packet from the proxy server.
	DirectionFromServer Direction = "from_server"
)

var (
	// Use buckets ranging from 5 ms to 30 seconds.
	latencyBuckets = []float64{0.005, 0.025, 0.1, 0.5, 2.5, 10, 30}
	// sendDurationBuckets, in seconds, has the same values as latencyBuckets in
	// pkg/server/metrics, so the send histograms compare across server and agent.
	sendDurationBuckets = []float64{0.000001, 0.00001, 0.0001, 0.005, 0.025, 0.1, 0.5, 2.5, 12.5}

	// Metrics provides access to all dial metrics.
	Metrics = newAgentMetrics()
)

// AgentMetrics includes all the metrics of the proxy agent.
type AgentMetrics struct {
	dialLatencies             *prometheus.HistogramVec
	serverFailures            *prometheus.CounterVec
	dialFailures              *prometheus.CounterVec
	serverConnections         *prometheus.GaugeVec
	serverConnectionsLost     *prometheus.CounterVec
	serverConnectionsAttempts *prometheus.CounterVec
	serverCount               prometheus.Gauge
	endpointConnections       *prometheus.GaugeVec
	serverSendLockWait        *prometheus.HistogramVec
	serverSendLatencies       *prometheus.HistogramVec
	dataChEnqueueDurations    *prometheus.HistogramVec
	sendChEnqueueDurations    *prometheus.HistogramVec
	blockedDataChannels       *prometheus.GaugeVec
	streamPackets             *prometheus.CounterVec
	streamErrors              *prometheus.CounterVec
	leaseLists                *prometheus.CounterVec
	leaseWatches              *prometheus.CounterVec
	leaseListLatencies        *prometheus.HistogramVec
	tlsReloadFailures         *prometheus.CounterVec
	tlsReloadLastSuccess      *prometheus.GaugeVec
}

// newAgentMetrics create a new AgentMetrics, configured with default metric names.
func newAgentMetrics() *AgentMetrics {
	dialLatencies := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "dial_duration_seconds",
			Help:      "Latency of dial to the remote endpoint in seconds",
			Buckets:   latencyBuckets,
		},
		[]string{},
	)
	serverFailures := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "server_connection_failure_count",
			Help:      "Count of failures to send to or receive from the proxy server, labeled by the direction (from_server or to_server). DEPRECATED, please use stream_events_error_total",
		},
		[]string{"direction"},
	)
	dialFailures := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "endpoint_dial_failure_total",
			Help:      "Number of failures dialing the remote endpoint, by reason (example: timeout).",
		},
		[]string{"reason"},
	)
	serverConnections := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "open_server_connections",
			Help:      "Current number of open server connections.",
		},
		[]string{},
	)
	serverConnectionsLost := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "server_connection_lost_total",
			Help:      "Number of established proxy server connections lost without the agent closing them, by how the loss was detected (example: recv_error).",
		},
		[]string{"reason"},
	)
	serverConnectionsAttempts := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "server_connection_attempts_total",
			Help:      "Number of attempts to connect to a proxy server, by result: connected (new server), error.",
		},
		[]string{"result"},
	)
	serverCount := prometheus.NewGauge(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "known_server_count",
			Help:      "Current number of servers agent is trying to connect to.",
		},
	)
	endpointConnections := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "open_endpoint_connections",
			Help:      "Current number of open endpoint connections.",
		},
		[]string{},
	)
	serverSendLockWait := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "server_send_lock_wait_duration_seconds",
			Help:      "Time in seconds a packet waited for the send lock of a proxy server connection.",
			Buckets:   sendDurationBuckets,
		},
		[]string{},
	)
	serverSendLatencies := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "server_send_duration_seconds",
			Help:      "Proxy server Send duration in seconds, excluding the wait for the send lock.",
			Buckets:   sendDurationBuckets,
		},
		[]string{},
	)
	dataChEnqueueDurations := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "data_channel_enqueue_duration_seconds",
			Help:      "Time in seconds to enqueue DATA from the proxy server onto the endpoint connection's data channel.",
			Buckets:   sendDurationBuckets,
		},
		[]string{},
	)
	sendChEnqueueDurations := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "send_channel_enqueue_duration_seconds",
			Help:      "Time in seconds to enqueue data read from an endpoint connection onto its send channel.",
			Buckets:   sendDurationBuckets,
		},
		[]string{},
	)
	blockedDataChannels := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "blocked_data_channels",
			Help:      "Number of proxy server connections currently blocked sending to a full data channel.",
		},
		[]string{},
	)
	leaseLists := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "lease_lists_total",
			Help:      "Count of server lease list calls made by the agent to the k8s apiserver, labeled by HTTP response code and reason",
		},
		[]string{"http_response_code", "reason"},
	)
	leaseWatches := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "lease_watches_total",
			Help:      "Count of server lease watch calls made by the agent to the k8s apiserver, labeled by HTTP response code and reason",
		},
		[]string{"http_response_code", "reason"},
	)
	leaseListLatencies := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "lease_list_latency_seconds",
			Help:      "Latency of server lease listing in seconds",
			Buckets:   latencyBuckets,
		},
		[]string{"http_response_code"},
	)
	// The TLS reload metrics are vectors without labels, which export nothing
	// until the first observation. An agent that does not reload its TLS files
	// therefore does not report them.
	tlsReloadFailures := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "tls_certificate_reload_failure_total",
			Help:      "Count of failed TLS certificate reload attempts.",
		},
		nil,
	)
	tlsReloadLastSuccess := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Subsystem: Subsystem,
			Name:      "tls_certificate_last_reload_success_timestamp_seconds",
			Help:      "Unix timestamp of the last TLS certificate reload attempt that confirmed valid files, including attempts that found them unchanged.",
		},
		nil,
	)
	streamPackets := commonmetrics.MakeStreamPacketsTotalMetric(Namespace, Subsystem)
	streamErrors := commonmetrics.MakeStreamErrorsTotalMetric(Namespace, Subsystem)
	prometheus.MustRegister(tlsReloadFailures)
	prometheus.MustRegister(tlsReloadLastSuccess)
	prometheus.MustRegister(dialLatencies)
	prometheus.MustRegister(serverFailures)
	prometheus.MustRegister(dialFailures)
	prometheus.MustRegister(serverConnections)
	prometheus.MustRegister(serverConnectionsLost)
	prometheus.MustRegister(serverConnectionsAttempts)
	prometheus.MustRegister(endpointConnections)
	prometheus.MustRegister(serverSendLockWait)
	prometheus.MustRegister(serverSendLatencies)
	prometheus.MustRegister(dataChEnqueueDurations)
	prometheus.MustRegister(sendChEnqueueDurations)
	prometheus.MustRegister(blockedDataChannels)
	prometheus.MustRegister(streamPackets)
	prometheus.MustRegister(streamErrors)
	prometheus.MustRegister(serverCount)
	prometheus.MustRegister(leaseLists)
	prometheus.MustRegister(leaseWatches)
	prometheus.MustRegister(leaseListLatencies)
	return &AgentMetrics{
		dialLatencies:             dialLatencies,
		serverFailures:            serverFailures,
		dialFailures:              dialFailures,
		serverConnections:         serverConnections,
		serverConnectionsLost:     serverConnectionsLost,
		serverConnectionsAttempts: serverConnectionsAttempts,
		endpointConnections:       endpointConnections,
		serverSendLockWait:        serverSendLockWait,
		serverSendLatencies:       serverSendLatencies,
		dataChEnqueueDurations:    dataChEnqueueDurations,
		sendChEnqueueDurations:    sendChEnqueueDurations,
		blockedDataChannels:       blockedDataChannels,
		streamPackets:             streamPackets,
		streamErrors:              streamErrors,
		serverCount:               serverCount,
		leaseLists:                leaseLists,
		leaseWatches:              leaseWatches,
		leaseListLatencies:        leaseListLatencies,
		tlsReloadFailures:         tlsReloadFailures,
		tlsReloadLastSuccess:      tlsReloadLastSuccess,
	}

}

// Reset resets the metrics.
func (a *AgentMetrics) Reset() {
	a.dialLatencies.Reset()
	a.serverFailures.Reset()
	a.dialFailures.Reset()
	a.serverConnections.Reset()
	a.serverConnectionsLost.Reset()
	a.serverConnectionsAttempts.Reset()
	a.endpointConnections.Reset()
	a.serverSendLockWait.Reset()
	a.serverSendLatencies.Reset()
	a.dataChEnqueueDurations.Reset()
	a.sendChEnqueueDurations.Reset()
	a.blockedDataChannels.Reset()
	a.streamPackets.Reset()
	a.streamErrors.Reset()
	a.leaseLists.Reset()
	a.tlsReloadFailures.Reset()
	a.tlsReloadLastSuccess.Reset()
}

// ObserveTLSReloadFailure records a failed TLS certificate reload attempt.
func (a *AgentMetrics) ObserveTLSReloadFailure() {
	a.tlsReloadFailures.WithLabelValues().Inc()
}

// ObserveTLSReloadSuccess records the time of a TLS certificate reload attempt
// that found valid files.
func (a *AgentMetrics) ObserveTLSReloadSuccess() {
	// Export the failure count from the first load, starting at 0.
	a.tlsReloadFailures.WithLabelValues()
	a.tlsReloadLastSuccess.WithLabelValues().SetToCurrentTime()
}

// ObserveServerFailure records a failure to send to or receive from the proxy
// server, labeled by the direction.
func (a *AgentMetrics) ObserveServerFailureDeprecated(direction Direction) {
	a.serverFailures.WithLabelValues(string(direction)).Inc()
}

type DialFailureReason string

const (
	DialFailureTimeout DialFailureReason = "timeout"
	DialFailureUnknown DialFailureReason = "unknown"
)

// ObserveDialLatency records the latency of dial to the remote endpoint.
func (a *AgentMetrics) ObserveDialLatency(elapsed time.Duration) {
	a.dialLatencies.WithLabelValues().Observe(elapsed.Seconds())
}

// ObserveServerSendLockWait records how long a packet waited for the send
// lock of a proxy server connection.
func (a *AgentMetrics) ObserveServerSendLockWait(elapsed time.Duration) {
	a.serverSendLockWait.WithLabelValues().Observe(elapsed.Seconds())
}

// ObserveServerSendLatency records how long the Send call to the proxy server
// takes once the send lock is held.
func (a *AgentMetrics) ObserveServerSendLatency(elapsed time.Duration) {
	a.serverSendLatencies.WithLabelValues().Observe(elapsed.Seconds())
}

// ObserveDataChannelEnqueueDuration records how long it takes to enqueue DATA
// from the proxy server onto the endpoint connection's data channel.
func (a *AgentMetrics) ObserveDataChannelEnqueueDuration(elapsed time.Duration) {
	a.dataChEnqueueDurations.WithLabelValues().Observe(elapsed.Seconds())
}

// ObserveSendChannelEnqueueDuration records how long it takes to enqueue data
// read from an endpoint connection onto its send channel.
func (a *AgentMetrics) ObserveSendChannelEnqueueDuration(elapsed time.Duration) {
	a.sendChEnqueueDurations.WithLabelValues().Observe(elapsed.Seconds())
}

// BlockedDataChannels returns the number of proxy server connections
// currently blocked sending to a full data channel.
func (a *AgentMetrics) BlockedDataChannels() prometheus.Gauge {
	return a.blockedDataChannels.WithLabelValues()
}

// ObserveDialFailure records a remote endpoint dial failure.
func (a *AgentMetrics) ObserveDialFailure(reason DialFailureReason) {
	a.dialFailures.WithLabelValues(string(reason)).Inc()
}

func (a *AgentMetrics) SetServerConnectionsCount(count int) {
	a.serverConnections.WithLabelValues().Set(float64(count))
}

// ServerConnectionLostReason describes how the agent detected that an
// established proxy server connection was gone.
type ServerConnectionLostReason string

const (
	// ServerConnectionLostEOF: the server ended the Connect stream.
	ServerConnectionLostEOF ServerConnectionLostReason = "eof"
	// ServerConnectionLostCancelled: the stream was cancelled by the server side.
	ServerConnectionLostCancelled ServerConnectionLostReason = "cancelled"
	// ServerConnectionLostRecvError: reading from the stream failed (connection reset, transport closed, ...).
	ServerConnectionLostRecvError ServerConnectionLostReason = "recv_error"
	// ServerConnectionLostSendError: writing to the stream failed.
	ServerConnectionLostSendError ServerConnectionLostReason = "send_error"
	// ServerConnectionLostProbe: the connectivity probe found the gRPC connection not ready.
	ServerConnectionLostProbe ServerConnectionLostReason = "probe"
)

// ObserveServerConnectionLost records an established server connection that
// was lost without the agent closing it.
func (a *AgentMetrics) ObserveServerConnectionLost(reason ServerConnectionLostReason) {
	a.serverConnectionsLost.WithLabelValues(string(reason)).Inc()
}

// ServerConnectionAttemptResult is the outcome of one attempt to connect to a proxy server.
type ServerConnectionAttemptResult string

const (
	// ServerConnectionAttemptConnected: a connection to a server not yet connected was established.
	ServerConnectionAttemptConnected ServerConnectionAttemptResult = "connected"
	// ServerConnectionAttemptError: the attempt failed.
	ServerConnectionAttemptError ServerConnectionAttemptResult = "error"
)

// ObserveServerConnectionAttempt records the result of one attempt to connect to a proxy server.
func (a *AgentMetrics) ObserveServerConnectionAttempt(result ServerConnectionAttemptResult) {
	a.serverConnectionsAttempts.WithLabelValues(string(result)).Inc()
}

func (a *AgentMetrics) SetServerCount(count int) {
	a.serverCount.Set(float64(count))
}

func (a *AgentMetrics) ObserveLeaseList(httpCode int, reason string) {
	a.leaseLists.WithLabelValues(strconv.Itoa(httpCode), reason).Inc()
}

func (a *AgentMetrics) ObserveLeaseWatch(httpCode int, reason string) {
	a.leaseLists.WithLabelValues(strconv.Itoa(httpCode), reason).Inc()
}

func (a *AgentMetrics) ObserveLeaseListLatency(latency time.Duration, httpCode int) {
	a.leaseListLatencies.WithLabelValues(strconv.Itoa(httpCode)).Observe(latency.Seconds())
}

// EndpointConnectionInc increments a new endpoint connection.
func (a *AgentMetrics) EndpointConnectionInc() {
	a.endpointConnections.WithLabelValues().Inc()
}

// EndpointConnectionDec decrements a finished endpoint connection.
func (a *AgentMetrics) EndpointConnectionDec() {
	a.endpointConnections.WithLabelValues().Dec()
}

func (a *AgentMetrics) ObservePacket(segment commonmetrics.Segment, packetType client.PacketType) {
	commonmetrics.ObservePacket(a.streamPackets, segment, packetType)
}

func (a *AgentMetrics) ObserveStreamErrorNoPacket(segment commonmetrics.Segment, err error) {
	commonmetrics.ObserveStreamErrorNoPacket(a.streamErrors, segment, err)
}

func (a *AgentMetrics) ObserveStreamError(segment commonmetrics.Segment, err error, packetType client.PacketType) {
	commonmetrics.ObserveStreamError(a.streamErrors, segment, err, packetType)
}
