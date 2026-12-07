package main

// relay_socket_caller.go is what an edge replica's relay sockets count per pair of a token and a
// session and per person: the places a socket takes (admit) and gives back (release), and the
// person each socket's places and held bytes are counted against (relayCaller,
// relaySocketMaxPerCaller, relaySocketCallerPendingBytes).

import (
	"net/http"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/agenttoken"
)

// relayCaller is one person's sockets on the replica: how many are open, under relaySockets.mu,
// and the bytes they hold for their clients, which relaySockets.callerBudget bounds. It is
// forgotten once its last socket is released, which comes after that socket's pump has given back
// the last frame it held (read), so both counts end together.
type relayCaller struct {
	sockets  int
	buffered atomic.Int64
}

// relayCallerKey is the person a socket's places and bytes are counted against: the person
// Dispatch answers the socket's token acts for (agenttoken.Caller.Owner), whichever of their
// tokens opened it.
func relayCallerKey(caller agenttoken.Caller) string {
	return caller.Owner
}

// admit records socket as open, counted against its pair of a token and a session and against
// its person, or answers the status it is refused with: 503 once the listener is stopping or holds
// its cap of sockets (maxSockets), on which the client opens it on another replica, and 429 when
// its pair already holds relaySocketMaxPerPair or its person relaySocketMaxPerCaller.
func (s *relaySockets) admit(socket *relaySocket) (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return http.StatusServiceUnavailable, "the listener is stopping; open the socket again on another replica"
	}
	pair := socket.pair()
	held := s.open[pair]
	if len(held) >= relaySocketMaxPerPair {
		return http.StatusTooManyRequests, "this token already holds the most relay sockets of this session a replica serves it"
	}
	key := relayCallerKey(socket.admitted)
	caller := s.callers[key]
	if caller != nil && caller.sockets >= relaySocketMaxPerCaller {
		return http.StatusTooManyRequests, "this token's person already holds the most relay sockets a replica serves one"
	}
	if s.count >= s.maxSockets {
		return http.StatusServiceUnavailable, "this replica holds the most relay sockets it serves; open the socket again on another replica"
	}
	if held == nil {
		held = map[*relaySocket]struct{}{}
		s.open[pair] = held
	}
	if caller == nil {
		caller = &relayCaller{}
		s.callers[key] = caller
	}
	held[socket] = struct{}{}
	caller.sockets++
	socket.caller = caller
	s.count++
	return 0, ""
}

// release forgets socket, whatever ended it.
func (s *relaySockets) release(socket *relaySocket) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pair := socket.pair()
	if _, held := s.open[pair][socket]; !held {
		return
	}
	s.count--
	delete(s.open[pair], socket)
	if len(s.open[pair]) == 0 {
		delete(s.open, pair)
	}
	socket.caller.sockets--
	if socket.caller.sockets == 0 {
		delete(s.callers, relayCallerKey(socket.admitted))
	}
}
