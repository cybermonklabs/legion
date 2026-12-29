package natscallout

import (
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
)

// signInWait is how long after the find of an end a server's answer begins to count for the finish of its
// cut. It has to outlast a sign-in that was judged before the end and that the server does not list yet:
// nats-server waits its auth_timeout for the client's CONNECT, and then as long again for our answer.
const signInWait = 5 * time.Second

// authTimeout keeps the first auth_timeout that is too long for signInWait, for one line in the log. The
// hub's request ends at its own time plus that timeout, both cut to whole seconds, so it can show one
// second less than the server has.
type authTimeout struct {
	long   atomic.Pointer[longAuthTimeout]
	logged bool
}

type longAuthTimeout struct {
	server  string
	timeout time.Duration
}

func newAuthTimeout(services []config.NATSService) *authTimeout {
	if !slices.ContainsFunc(services, func(entry config.NATSService) bool { return entry.Kind == config.NATSConnectionCut }) {
		return nil
	}
	return &authTimeout{}
}

func (a *authTimeout) read(server string, issued, expires int64) {
	timeout := time.Duration(expires-issued) * time.Second
	if a == nil || 2*timeout < signInWait || a.long.Load() != nil {
		return
	}
	a.long.CompareAndSwap(nil, &longAuthTimeout{server: server, timeout: timeout})
}

// take is for the one goroutine that writes the log.
func (a *authTimeout) take() (longAuthTimeout, bool) {
	if a == nil || a.logged {
		return longAuthTimeout{}, false
	}
	long := a.long.Load()
	if long == nil {
		return longAuthTimeout{}, false
	}
	a.logged = true
	return *long, true
}
