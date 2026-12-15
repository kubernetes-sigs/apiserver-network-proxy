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

package server

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/metadata"
	"k8s.io/klog/v2"

	commonmetrics "sigs.k8s.io/apiserver-network-proxy/konnectivity-client/pkg/common/metrics"
	client "sigs.k8s.io/apiserver-network-proxy/konnectivity-client/proto/client"
	"sigs.k8s.io/apiserver-network-proxy/pkg/server/metrics"
	"sigs.k8s.io/apiserver-network-proxy/pkg/server/proxystrategies"
	"sigs.k8s.io/apiserver-network-proxy/proto/header"
)

// AgentStream is the backend half of a proxy session: the bidirectional packet
// stream between the proxy server and a connected Konnectivity agent.
//
// The generated gRPC agent.AgentService_ConnectServer satisfies it directly.
// Keeping Backend on this interface rather than on the generated type lets
// alternative agent transports be adapted the same way HTTP-CONNECT frontends
// are adapted to ProxyStream.
type AgentStream interface {
	Send(*client.Packet) error
	Recv() (*client.Packet, error)
	Context() context.Context
	SendHeader(metadata.MD) error
}

// Backend abstracts a connected Konnectivity agent.
//
// It wraps an AgentStream, provides synchronization and emits common stream
// metrics.
type Backend struct {
	sendLock   chan struct{}
	recvLock   sync.Mutex
	retireOnce sync.Once
	conn       AgentStream

	// cached from conn.Context()
	id     string
	idents header.Identifiers

	done chan struct{}

	// draining indicates if this backend is draining and should not accept new connections
	draining atomic.Bool

	// recvCh is assigned before the backend is published and is immutable
	// afterward. It is observed only to measure receive-path pressure.
	recvCh <-chan *client.Packet

	// receivedEOF is set before a clean receive-loop exit ends the gRPC
	// handler. Its context cancellation must not abort buffered responses.
	receivedEOF atomic.Bool

	// dialsInFlight counts DIAL_REQs sent over this backend without a DIAL_RSP
	// yet. Maintained by PendingDialManager.
	dialsInFlight atomic.Int64

	// queueMu guards queued and queueSending. queued holds the packets
	// queueSend has accepted and sendQueued has not yet sent; queueSending is
	// set while a sendQueued goroutine runs.
	queueMu      sync.Mutex
	queued       []*client.Packet
	queueSending bool

	dialLatencyMu sync.Mutex
	// dialLatency is a moving average of the completed dials' latency as seen
	// by the server; dialLatencyAt is when it was last updated.
	dialLatency   time.Duration
	dialLatencyAt time.Time
}

const (
	// dialLatencyWindow is how long a dial latency sample influences backend
	// selection. A slow agent is tried again after it.
	dialLatencyWindow = 30 * time.Second
	// dialLatencyFloor is the latency below which agents are equally fast.
	dialLatencyFloor = 5 * time.Millisecond
)

// observeDial records the latency of a dial completed over this backend.
func (b *Backend) observeDial(d time.Duration, now time.Time) {
	b.dialLatencyMu.Lock()
	defer b.dialLatencyMu.Unlock()
	if b.dialLatencyAt.IsZero() || now.Sub(b.dialLatencyAt) > dialLatencyWindow {
		b.dialLatency = d
	} else {
		b.dialLatency = (b.dialLatency + d) / 2
	}
	b.dialLatencyAt = now
}

// dialCost estimates how long a new dial over this backend takes: the recent
// dial latency, scaled by the dials already waiting on the agent. With no
// sample in the last dialLatencyWindow the agent is assumed fast.
func (b *Backend) dialCost(now time.Time) time.Duration {
	latency := dialLatencyFloor
	b.dialLatencyMu.Lock()
	if !b.dialLatencyAt.IsZero() && now.Sub(b.dialLatencyAt) <= dialLatencyWindow && b.dialLatency > latency {
		latency = b.dialLatency
	}
	b.dialLatencyMu.Unlock()
	inFlight := b.dialsInFlight.Load()
	if inFlight < 0 {
		inFlight = 0
	}
	return latency * time.Duration(inFlight+1)
}

// IsDraining returns true if the backend is draining
func (b *Backend) IsDraining() bool {
	return b.draining.Load()
}

// SetDraining marks the backend as draining
func (b *Backend) SetDraining() {
	b.draining.Store(true)
}

// RecvChannelOccupancy reports how much of the backend's receive channel is
// occupied. Channel length is safe to sample concurrently, but the result is
// only a point-in-time routing signal. An unavailable sample is treated as
// neutral.
func (b *Backend) RecvChannelOccupancy() float64 {
	if b.recvCh == nil || cap(b.recvCh) == 0 {
		return 0
	}
	return float64(len(b.recvCh)) / float64(cap(b.recvCh))
}

// Retire marks the backend as draining and closes Done once.
// It does not remove the backend from its backend managers.
func (b *Backend) Retire() {
	b.SetDraining()
	b.retireOnce.Do(func() {
		close(b.done)
	})
}

func (b *Backend) Done() <-chan struct{} {
	return b.done
}

func (b *Backend) lockSend(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case b.sendLock <- struct{}{}:
		return nil
	}
}

func (b *Backend) unlockSend() {
	<-b.sendLock
}

func (b *Backend) SendContext(ctx context.Context, p *client.Packet) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	lockStart := time.Now()
	err := b.lockSend(ctx)
	metrics.Metrics.ObserveBackendSendLockWait(time.Since(lockStart))
	if err != nil {
		return err
	}
	defer b.unlockSend()

	if err := ctx.Err(); err != nil {
		return err
	}

	const segment = commonmetrics.SegmentToAgent
	metrics.Metrics.ObservePacket(segment, p.Type)
	sendStart := time.Now()
	err = b.conn.Send(p)
	metrics.Metrics.ObserveBackendSendLatency(time.Since(sendStart))
	if err != nil && err != io.EOF {
		metrics.Metrics.ObserveStreamError(segment, err, p.Type)
	}
	return err
}

func (b *Backend) Send(p *client.Packet) error {
	return b.SendContext(b.Context(), p)
}

// queueSend sends p to the agent without waiting for the send to complete.
// Queued packets are sent in order by at most one goroutine per backend, so
// while the agent stream is stalled they accumulate as packets rather than as
// a blocked goroutine each. Once the agent connection ends, sending them fails
// and they are discarded.
func (b *Backend) queueSend(p *client.Packet) {
	b.queueMu.Lock()
	defer b.queueMu.Unlock()
	b.queued = append(b.queued, p)
	if !b.queueSending {
		b.queueSending = true
		go b.sendQueued()
	}
}

func (b *Backend) sendQueued() {
	for {
		b.queueMu.Lock()
		if len(b.queued) == 0 {
			b.queued = nil
			b.queueSending = false
			b.queueMu.Unlock()
			return
		}
		p := b.queued[0]
		b.queued[0] = nil
		b.queued = b.queued[1:]
		b.queueMu.Unlock()

		if err := b.Send(p); err != nil {
			klog.V(5).ErrorS(err, "Failed to send queued packet to agent", "agentID", b.id, "type", p.Type)
		}
	}
}

func (b *Backend) Recv() (*client.Packet, error) {
	b.recvLock.Lock()
	defer b.recvLock.Unlock()

	const segment = commonmetrics.SegmentFromAgent
	pkt, err := b.conn.Recv()
	if err != nil {
		if err != io.EOF {
			metrics.Metrics.ObserveStreamErrorNoPacket(segment, err)
		}
		return nil, err
	}
	metrics.Metrics.ObservePacket(segment, pkt.Type)
	return pkt, nil
}

func (b *Backend) Context() context.Context {
	// TODO: does Context require lock protection?
	return b.conn.Context()
}

func (b *Backend) GetAgentID() string {
	return b.id
}

func (b *Backend) GetAgentIdentifiers() header.Identifiers {
	return b.idents
}

func getAgentID(stream AgentStream) (string, error) {
	md, ok := metadata.FromIncomingContext(stream.Context())
	if !ok {
		return "", fmt.Errorf("failed to get context")
	}
	agentIDs := md.Get(header.AgentID)
	if len(agentIDs) != 1 {
		return "", fmt.Errorf("expected one agent ID in the context, got %v", agentIDs)
	}
	return agentIDs[0], nil
}

func getAgentIdentifiers(conn AgentStream) (header.Identifiers, error) {
	var agentIdentifiers header.Identifiers
	md, ok := metadata.FromIncomingContext(conn.Context())
	if !ok {
		return agentIdentifiers, fmt.Errorf("failed to get metadata from context")
	}
	agentIdent := md.Get(header.AgentIdentifiers)
	if len(agentIdent) > 1 {
		return agentIdentifiers, fmt.Errorf("expected at most one set of agent identifiers in the context, got %v", agentIdent)
	}
	if len(agentIdent) == 0 {
		return agentIdentifiers, nil
	}

	return header.GenAgentIdentifiers(agentIdent[0])
}

func NewBackend(conn AgentStream) (*Backend, error) {
	agentID, err := getAgentID(conn)
	if err != nil {
		return nil, err
	}
	agentIdentifiers, err := getAgentIdentifiers(conn)
	if err != nil {
		return nil, err
	}
	return &Backend{
		conn:     conn,
		id:       agentID,
		idents:   agentIdentifiers,
		done:     make(chan struct{}),
		sendLock: make(chan struct{}, 1),
	}, nil
}

// BackendStorage is an interface to manage the storage of the backend
// connections, i.e., get, add and remove
type BackendStorage interface {
	// addBackend adds a backend.
	addBackend(identifier string, idType header.IdentifierType, backend *Backend)
	// removeBackend removes a backend.
	removeBackend(identifier string, idType header.IdentifierType, backend *Backend)
	// NumBackends returns the number of backends.
	NumBackends() int
}

// BackendManager is an interface to manage backend connections, i.e.,
// connection to the proxy agents.
type BackendManager interface {
	// Backend returns a single backend.
	// WARNING: the context passed to the function should be a session-scoped
	// context instead of a request-scoped context, as the backend manager will
	// pick a backend for every tunnel session and each tunnel session may
	// contains multiple requests.
	Backend(ctx context.Context) (*Backend, error)
	// AddBackend adds a backend.
	AddBackend(backend *Backend)
	// RemoveBackend removes a backend.
	RemoveBackend(backend *Backend)
	BackendStorage
	ReadinessManager
}

// backendDrainingMarker is implemented by managers that maintain an index of
// non-draining backends and therefore need notification of state transitions.
// The caller must publish the backend's draining state before notification;
// implementations only reclassify their own index.
type backendDrainingMarker interface {
	markBackendDraining(backend *Backend)
}

var _ BackendManager = &DefaultBackendManager{}

// DefaultBackendManager is the default backend manager.
type DefaultBackendManager struct {
	*DefaultBackendStorage
}

func (dbm *DefaultBackendManager) Backend(_ context.Context) (*Backend, error) {
	klog.V(5).InfoS("Get a random backend through the DefaultBackendManager")
	return dbm.DefaultBackendStorage.GetRandomBackend()
}

func (dbm *DefaultBackendManager) AddBackend(backend *Backend) {
	agentID := backend.GetAgentID()
	klog.V(5).InfoS("Add the agent to DefaultBackendManager", "agentID", agentID)
	dbm.addBackend(agentID, header.UID, backend)
}

func (dbm *DefaultBackendManager) markBackendDraining(backend *Backend) {
	agentID := backend.GetAgentID()
	dbm.DefaultBackendStorage.markIdentifierBackendDraining(agentID, header.UID, backend)
}

func (dbm *DefaultBackendManager) RemoveBackend(backend *Backend) {
	agentID := backend.GetAgentID()
	klog.V(5).InfoS("Remove the agent from the DefaultBackendManager", "agentID", agentID)
	dbm.removeBackend(agentID, header.UID, backend)
}

// DefaultBackendStorage is the default backend storage.
type DefaultBackendStorage struct {
	mu sync.RWMutex //protects the following
	// A map between agentID and its grpc connections.
	// For a given agent, ProxyServer prefers backends[agentID][0] to send
	// traffic, because backends[agentID][1:] are more likely to be closed
	// by the agent to deduplicate connections to the same server.
	//
	// TODO: fix documentation. This is not always agentID, e.g. in
	// the case of DestHostBackendManager.
	backends map[string][]*Backend
	// These slices are the candidate index used by random routing. Each
	// registered agent ID appears in exactly one slice, classified by the
	// draining state of backends[agentID][0]. Destination-host routing does not
	// use this index.
	nonDrainingAgentIDs        []string
	drainingAgentIDs           []string
	maintainRandomRoutingIndex bool
	random                     *rand.Rand
	// idTypes contains the valid identifier types for this
	// DefaultBackendStorage. The DefaultBackendStorage may only tolerate certain
	// types of identifiers when associating to a specific BackendManager,
	// e.g., when associating to the DestHostBackendManager, it can only use the
	// identifiers of types, IPv4, IPv6 and Host.
	idTypes []header.IdentifierType
	// proxyStrategy is the proxy strategy of the backend manager this storage
	// belongs to.
	// It is used to record metrics.
	proxyStrategy proxystrategies.ProxyStrategy
}

// NewDefaultBackendManager returns a DefaultBackendManager.
func NewDefaultBackendManager() *DefaultBackendManager {
	return &DefaultBackendManager{
		DefaultBackendStorage: NewDefaultBackendStorage(
			[]header.IdentifierType{header.UID}, proxystrategies.ProxyStrategyDefault)}
}

// NewDefaultBackendStorage returns a DefaultBackendStorage
func NewDefaultBackendStorage(idTypes []header.IdentifierType, proxyStrategy proxystrategies.ProxyStrategy) *DefaultBackendStorage {
	// Set an explicit value, so that the metric is emitted even when
	// no agent ever successfully connects.
	metrics.Metrics.SetBackendCountDeprecated(0)
	metrics.Metrics.SetTotalBackendCount(proxyStrategy, 0)

	return &DefaultBackendStorage{
		backends: make(map[string][]*Backend),
		random:   rand.New(rand.NewSource(time.Now().UnixNano())), /* #nosec G404 */
		idTypes:  idTypes,
		maintainRandomRoutingIndex: proxyStrategy == proxystrategies.ProxyStrategyDefault ||
			proxyStrategy == proxystrategies.ProxyStrategyDefaultRoute,
		proxyStrategy: proxyStrategy,
	}
}

func containIDType(idTypes []header.IdentifierType, idType header.IdentifierType) bool {
	return slices.Contains(idTypes, idType)
}

// removeIdentifier removes identifier by replacing it with the final element.
// It does not preserve order.
func removeIdentifier(identifiers []string, identifier string) []string {
	for i := range identifiers {
		if identifiers[i] == identifier {
			identifiers[i] = identifiers[len(identifiers)-1]
			return identifiers[:len(identifiers)-1]
		}
	}
	return identifiers
}

// refreshIdentifierState reconciles identifier's routing-index membership with
// its primary backend. An identifier with no backends is removed from both
// lists; otherwise it belongs to exactly one list. The caller must hold s.mu.
func (s *DefaultBackendStorage) refreshIdentifierState(identifier string) {
	backends := s.backends[identifier]
	if len(backends) == 0 {
		s.nonDrainingAgentIDs = removeIdentifier(s.nonDrainingAgentIDs, identifier)
		s.drainingAgentIDs = removeIdentifier(s.drainingAgentIDs, identifier)
		return
	}
	if backends[0].IsDraining() {
		s.nonDrainingAgentIDs = removeIdentifier(s.nonDrainingAgentIDs, identifier)
		if slices.Contains(s.drainingAgentIDs, identifier) {
			return
		}
		s.drainingAgentIDs = append(s.drainingAgentIDs, identifier)
		return
	}
	s.drainingAgentIDs = removeIdentifier(s.drainingAgentIDs, identifier)
	if slices.Contains(s.nonDrainingAgentIDs, identifier) {
		return
	}
	s.nonDrainingAgentIDs = append(s.nonDrainingAgentIDs, identifier)
}

// addBackend adds a backend.
func (s *DefaultBackendStorage) addBackend(identifier string, idType header.IdentifierType, backend *Backend) {
	if !containIDType(s.idTypes, idType) {
		klog.V(3).InfoS("fail to add backend", "backend", identifier, "error", &ErrWrongIDType{idType, s.idTypes})
		return
	}
	klog.V(2).InfoS("Register backend for agent", "agentID", identifier)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.backends[identifier]
	if ok {
		for _, b := range s.backends[identifier] {
			if b == backend {
				klog.V(1).InfoS("This should not happen. Adding existing backend for agent", "agentID", identifier)
				return
			}
		}
		s.backends[identifier] = append(s.backends[identifier], backend)
		return
	}
	s.backends[identifier] = []*Backend{backend}
	if s.maintainRandomRoutingIndex {
		if backend.IsDraining() {
			s.drainingAgentIDs = append(s.drainingAgentIDs, identifier)
		} else {
			s.nonDrainingAgentIDs = append(s.nonDrainingAgentIDs, identifier)
		}
	}
	metrics.Metrics.SetBackendCountDeprecated(len(s.backends))
	metrics.Metrics.SetTotalBackendCount(s.proxyStrategy, len(s.backends))
}

// markIdentifierBackendDraining moves an identifier only when backend is its
// primary connection. A draining secondary affects routing only if it is later
// promoted.
func (s *DefaultBackendStorage) markIdentifierBackendDraining(identifier string, idType header.IdentifierType, backend *Backend) {
	if !containIDType(s.idTypes, idType) {
		klog.ErrorS(&ErrWrongIDType{idType, s.idTypes}, "fail to mark backend draining")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	backends, ok := s.backends[identifier]
	if !ok || len(backends) == 0 || backends[0] != backend {
		return
	}
	s.refreshIdentifierState(identifier)
}

// removeBackend removes a backend.
func (s *DefaultBackendStorage) removeBackend(identifier string, idType header.IdentifierType, backend *Backend) {
	if !containIDType(s.idTypes, idType) {
		klog.ErrorS(&ErrWrongIDType{idType, s.idTypes}, "fail to remove backend")
		return
	}
	klog.V(2).InfoS("Remove connection for agent", "agentID", identifier)
	s.mu.Lock()
	defer s.mu.Unlock()
	backends, ok := s.backends[identifier]
	if !ok {
		klog.V(1).InfoS("Cannot find agent in backends", "identifier", identifier)
		return
	}
	var found bool
	for i, b := range backends {
		if b == backend {
			s.backends[identifier] = append(s.backends[identifier][:i], s.backends[identifier][i+1:]...)
			if i == 0 && len(s.backends[identifier]) != 0 {
				klog.V(1).InfoS("This should not happen. Removed connection that is not the first connection", "agentID", identifier)
			}
			found = true
		}
	}
	if len(s.backends[identifier]) == 0 {
		delete(s.backends, identifier)
	}
	if s.maintainRandomRoutingIndex {
		s.refreshIdentifierState(identifier)
	}
	if !found {
		klog.V(1).InfoS("Could not find connection matching identifier to remove", "agentID", identifier, "idType", idType)
	}
	metrics.Metrics.SetBackendCountDeprecated(len(s.backends))
	metrics.Metrics.SetTotalBackendCount(s.proxyStrategy, len(s.backends))
}

// NumBackends resturns the number of available backends
func (s *DefaultBackendStorage) NumBackends() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.backends)
}

// ErrNotFound indicates that no backend can be found.
type ErrNotFound struct{}

// Error returns the error message.
func (e *ErrNotFound) Error() string {
	return "No agent available"
}

type ErrWrongIDType struct {
	got    header.IdentifierType
	expect []header.IdentifierType
}

func (e *ErrWrongIDType) Error() string {
	return fmt.Sprintf("incorrect id type: got %s, expect %s", e.got, e.expect)
}

func ignoreNotFound(err error) error {
	if _, ok := err.(*ErrNotFound); ok {
		return nil
	}
	return err
}

// lessOccupiedBackend returns the backend with less receive-channel pressure.
// Equal occupancy is resolved randomly so idle backends continue to share load.
// The caller must hold s.mu.
func (s *DefaultBackendStorage) lessOccupiedBackend(first, second *Backend) *Backend {
	firstOccupancy := first.RecvChannelOccupancy()
	secondOccupancy := second.RecvChannelOccupancy()
	if firstOccupancy < secondOccupancy {
		return first
	}
	if secondOccupancy < firstOccupancy {
		return second
	}
	if s.random.Intn(2) == 0 {
		return first
	}
	return second
}

// preferredBackend returns the candidate expected to complete a new dial
// sooner. A backend whose dial cost is at least twice the other's loses;
// otherwise receive-channel pressure and then chance decide, so that agents
// of similar speed keep sharing the load. The caller must hold s.mu.
func (s *DefaultBackendStorage) preferredBackend(first, second *Backend) *Backend {
	now := time.Now()
	firstCost, secondCost := first.dialCost(now), second.dialCost(now)
	if secondCost >= 2*firstCost {
		return first
	}
	if firstCost >= 2*secondCost {
		return second
	}
	return s.lessOccupiedBackend(first, second)
}

// GetRandomBackend samples two distinct non-draining agents and prefers the
// primary backend expected to dial sooner, see preferredBackend. A sole
// non-draining agent is used directly; draining agents are used only as a
// last resort.
// The storage must maintain the random-routing index; otherwise this method
// returns ErrNotFound even when backends are registered.
func (s *DefaultBackendStorage) GetRandomBackend() (*Backend, error) {
	// Selection may repair a state-list entry after observing a concurrently
	// published draining transition, and rand.Rand is not safe for concurrent use.
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.backends) == 0 {
		return nil, &ErrNotFound{}
	}
	for len(s.nonDrainingAgentIDs) > 0 {
		firstIndex := s.random.Intn(len(s.nonDrainingAgentIDs))
		firstAgentID := s.nonDrainingAgentIDs[firstIndex]
		first := s.backends[firstAgentID][0]
		// SetDraining publishes before each manager updates its state lists.
		// Repair that short-lived stale entry instead of routing to it.
		if first.IsDraining() {
			s.refreshIdentifierState(firstAgentID)
			continue
		}
		if len(s.nonDrainingAgentIDs) == 1 {
			klog.V(3).InfoS("Pick agent as backend", "agentID", firstAgentID)
			return first, nil
		}

		secondIndex := s.random.Intn(len(s.nonDrainingAgentIDs) - 1)
		if secondIndex >= firstIndex {
			secondIndex++
		}
		secondAgentID := s.nonDrainingAgentIDs[secondIndex]
		second := s.backends[secondAgentID][0]
		if second.IsDraining() {
			s.refreshIdentifierState(secondAgentID)
			// Redraw both candidates. Returning first here would degrade this
			// selection to a single random choice whenever a stale entry is found.
			continue
		}

		selected := s.preferredBackend(first, second)
		klog.V(3).InfoS("Pick agent as backend", "agentID", selected.GetAgentID())
		return selected, nil
	}

	if len(s.drainingAgentIDs) > 0 {
		agentID := s.drainingAgentIDs[s.random.Intn(len(s.drainingAgentIDs))]
		backend := s.backends[agentID][0]
		klog.V(3).InfoS("No non-draining backends available, using draining backend as fallback", "agentID", agentID)
		return backend, nil
	}

	klog.ErrorS(nil, "Backends exist but no agent identifiers are classified",
		"backendCount", len(s.backends),
		"nonDrainingAgentCount", len(s.nonDrainingAgentIDs),
		"drainingAgentCount", len(s.drainingAgentIDs),
		"maintainRandomRoutingIndex", s.maintainRandomRoutingIndex,
		"proxyStrategy", s.proxyStrategy)
	return nil, &ErrNotFound{}
}
