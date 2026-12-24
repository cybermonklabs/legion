//go:build testhooks

package api

import (
	"net/http"
	"sync"
)

func (s *server) disconnectLiveSockets(w http.ResponseWriter, r *http.Request) {
	s.shutLiveSockets(w, r, hookDisconnectSockets)
}

func (s *server) rotateLiveSockets(w http.ResponseWriter, r *http.Request) {
	s.shutLiveSockets(w, r, hookRotateSockets)
}

func (s *server) shutLiveSockets(w http.ResponseWriter, r *http.Request, hook string) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.runTestHookEverywhere(w, r, testHookCall{Hook: hook})
}

func (s *server) shutAllLiveSockets(code int, reason string) {
	for _, socket := range s.liveSockets.all() {
		socket.shut.shutWith(code, reason)
	}
}

type liveSocketShut struct {
	ch     chan struct{}
	once   sync.Once
	code   int
	reason string
}

func (shut *liveSocketShut) open() { shut.ch = make(chan struct{}) }

func (shut *liveSocketShut) shutWith(code int, reason string) {
	shut.once.Do(func() {
		shut.code, shut.reason = code, reason
		close(shut.ch)
	})
}

func (shut *liveSocketShut) asked() <-chan struct{} { return shut.ch }

func (shut *liveSocketShut) codeAndReason() (int, string) { return shut.code, shut.reason }
