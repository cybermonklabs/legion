package main

import (
	"net/http"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

type relayCaller struct {
	sockets  int
	buffered atomic.Int64
}

func relayCallerKey(caller ciphertoken.Caller) string {
	if caller.Person != "" {
		return "person " + caller.Person
	}
	return "service " + caller.Service
}

func (s *relaySockets) admit(socket *relaySocket) (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return http.StatusServiceUnavailable, "the listener is stopping; open the socket again on another replica"
	}
	held := s.open[socket.session]
	if len(held) >= relaySocketMaxPerSession {
		return http.StatusTooManyRequests, "this session already holds the most relay sockets a replica serves it"
	}
	key := relayCallerKey(socket.admitted)
	caller := s.callers[key]
	if caller != nil && caller.sockets >= relaySocketMaxPerCaller {
		return http.StatusTooManyRequests, "this token's person or service already holds the most relay sockets a replica serves one"
	}
	if s.count >= s.maxSockets {
		return http.StatusServiceUnavailable, "this replica holds the most relay sockets it serves; open the socket again on another replica"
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
	return 0, ""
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

// openCount is how many sockets the replica holds: each from its admission, before its upgrade,
// until release gives its place back, which follows its closed census record on every path, so a
// count of none read at the stopping record follows every closed record.
func (s *relaySockets) openCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count
}
