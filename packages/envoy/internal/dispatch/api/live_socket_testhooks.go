//go:build testhooks

package api

import (
	"net/http"
	"sync"
)

// disconnectLiveSockets closes every open GET /ws/live socket on every process with 1012, as a
// restart does, so a test can drive the page's reconnect, its resume and its refresh of what the
// socket does not keep live, and answers once every process has (runTestHookEverywhere).
// Test-only: mounted only under Deps.TestHooks.Enabled.
func (s *server) disconnectLiveSockets(w http.ResponseWriter, r *http.Request) {
	s.shutLiveSockets(w, r, hookDisconnectSockets)
}

// rotateLiveSockets closes every open GET /ws/live socket on every process with 4001 (max age),
// as its age does, so a test can drive the page's quiet reopen without waiting half an hour, and
// answers once every process has. Test-only: mounted only under Deps.TestHooks.Enabled.
func (s *server) rotateLiveSockets(w http.ResponseWriter, r *http.Request) {
	s.shutLiveSockets(w, r, hookRotateSockets)
}

func (s *server) shutLiveSockets(w http.ResponseWriter, r *http.Request, hook string) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.runTestHookEverywhere(w, r, testHookCall{Hook: hook})
}

// shutAllLiveSockets is the local half of those hooks: every socket this process holds, closed
// with code and reason.
func (s *server) shutAllLiveSockets(code int, reason string) {
	for _, socket := range s.liveSockets.all() {
		socket.shut.shutWith(code, reason)
	}
}

// liveSocketShut is a test hook's ask to close one socket (shutAllLiveSockets): asked closes at
// the first ask, which also sets the code and the reason the writer then closes the socket with.
// The production build's twin is struct{}.
type liveSocketShut struct {
	ch     chan struct{}
	once   sync.Once
	code   int
	reason string
}

// open makes the channel that the first ask closes; newLiveSocket calls it.
func (shut *liveSocketShut) open() { shut.ch = make(chan struct{}) }

// shutWith asks the writer to close the socket with code and reason; the first ask wins.
func (shut *liveSocketShut) shutWith(code int, reason string) {
	shut.once.Do(func() {
		shut.code, shut.reason = code, reason
		close(shut.ch)
	})
}

// asked closes once a hook has asked to close the socket.
func (shut *liveSocketShut) asked() <-chan struct{} { return shut.ch }

// codeAndReason is the close the first ask named, read once asked has closed.
func (shut *liveSocketShut) codeAndReason() (int, string) { return shut.code, shut.reason }
