package main

import (
	"net/http"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/listenerwire"
)

type relayCaller struct {
	sockets  int
	buffered atomic.Int64
}

// relayCallerKey is whose relay sockets a socket counts among: its person's, its service's, or for a
// project's workload session, which has neither, its principal's (project:<KEY>), which every
// workload session of the project shares.
func relayCallerKey(caller ciphertoken.Caller) string {
	switch {
	case caller.Person != "":
		return "person " + caller.Person
	case caller.Service == "" && caller.WorkloadPrincipal != "":
		return "principal " + caller.Principal()
	}
	return "service " + caller.Service
}

func (s *relaySockets) admit(socket *relaySocket) (int, listenerwire.APIError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return http.StatusServiceUnavailable, listenerwire.APIError{Code: listenerwire.CodeListenerStopping,
			Error: "the listener is stopping; open the socket again on another replica"}
	}
	held := s.open[socket.session]
	if len(held) >= relaySocketMaxPerSession {
		return http.StatusTooManyRequests, listenerwire.APIError{Error: "this session already holds the most relay sockets a replica serves it"}
	}
	key := relayCallerKey(socket.admitted)
	caller := s.callers[key]
	if caller != nil && caller.sockets >= relaySocketMaxPerCaller {
		return http.StatusTooManyRequests, listenerwire.APIError{Error: "this token's person, service or project already holds the most relay sockets a replica serves one"}
	}
	if s.count >= s.maxSockets {
		return http.StatusServiceUnavailable, listenerwire.APIError{Code: listenerwire.CodeRelaySocketsFull,
			Error: "this replica holds the most relay sockets it serves; open the socket again on another replica"}
	}
	if held == nil {
		held = map[*relaySocket]struct{}{}
		s.open[socket.session] = held
	}
	if caller == nil {
		caller = &relayCaller{}
		s.callers[key] = caller
	}
	held[socket] = struct{}{}
	caller.sockets++
	socket.caller = caller
	s.count++
	return 0, listenerwire.APIError{}
}

func (s *relaySockets) release(socket *relaySocket) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, held := s.open[socket.session][socket]; !held {
		return
	}
	s.count--
	delete(s.open[socket.session], socket)
	if len(s.open[socket.session]) == 0 {
		delete(s.open, socket.session)
	}
	socket.caller.sockets--
	if socket.caller.sockets == 0 {
		delete(s.callers, relayCallerKey(socket.admitted))
	}
}

func (s *relaySockets) openCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count
}
