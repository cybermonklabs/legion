//go:build testhooks

package core

import (
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

func (s *Server) shutAllLiveSockets(code int, reason string) {
	for _, socket := range s.LiveSockets.all() {
		socket.Shut.shutWith(code, reason)
	}
}

type LiveSocketShut struct {
	aged   clock.Timer
	mu     sync.Mutex
	code   int
	reason string
}

func (shut *LiveSocketShut) AfterAgeStarts(aged clock.Timer) { shut.aged = aged }

// shutWith ends the socket's age at once, so that the socket's own writer closes it, with this code
// in place of the age's.
func (shut *LiveSocketShut) shutWith(code int, reason string) {
	shut.mu.Lock()
	defer shut.mu.Unlock()
	if shut.code != 0 {
		return
	}
	shut.code, shut.reason = code, reason
	shut.aged.Reset(0)
}

func (shut *LiveSocketShut) AroundAge(code int, reason string) (int, string) {
	shut.mu.Lock()
	defer shut.mu.Unlock()
	if shut.code != 0 {
		return shut.code, shut.reason
	}
	return code, reason
}

// LiveSocketHooks holds what a test runs before a socket's writer picks its next frame. BeforePick
// may be nil.
type LiveSocketHooks struct {
	BeforePick func(socket *LiveSocket, takesStream bool) `json:"-" dispatch:"private"`
}

func (h LiveSocketHooks) beforePick(socket *LiveSocket, takesStream bool) {
	if h.BeforePick != nil {
		h.BeforePick(socket, takesStream)
	}
}

type openSocketsTestHooks struct {
	mu   sync.Mutex
	open map[*LiveSocket]struct{}
}

func (h *openSocketsTestHooks) afterOpen(socket *LiveSocket) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.open == nil {
		h.open = map[*LiveSocket]struct{}{}
	}
	h.open[socket] = struct{}{}
}

func (h *openSocketsTestHooks) afterClose(socket *LiveSocket) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.open, socket)
}

func (set *LiveSocketSet) all() []*LiveSocket {
	set.hooks.mu.Lock()
	defer set.hooks.mu.Unlock()
	sockets := make([]*LiveSocket, 0, len(set.hooks.open))
	for socket := range set.hooks.open {
		sockets = append(sockets, socket)
	}
	return sockets
}
