//go:build testhooks

package core

import "sync"

func (s *Server) shutAllLiveSockets(code int, reason string) {
	for _, socket := range s.LiveSockets.all() {
		socket.Shut.shutWith(code, reason)
	}
}

type LiveSocketShut struct {
	ch     chan struct{}
	once   sync.Once
	code   int
	reason string
}

func (shut *LiveSocketShut) Open() { shut.ch = make(chan struct{}) }

func (shut *LiveSocketShut) shutWith(code int, reason string) {
	shut.once.Do(func() {
		shut.code, shut.reason = code, reason
		close(shut.ch)
	})
}

func (shut *LiveSocketShut) asked() <-chan struct{} { return shut.ch }

func (shut *LiveSocketShut) afterAsked(socket *LiveSocket) { socket.close(shut.code, shut.reason) }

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
