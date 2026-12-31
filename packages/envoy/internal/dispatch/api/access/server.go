package access

import (
	"errors"

	"net/http"

	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// defaultCredentialCheck is CredentialCheck when DepsInput leaves it zero: one second
// (defaultSocketCheckBound says what that gives a sign-in and a personal token). A broker token's
// live socket and document socket close later: the answer each check reuses holds until its
// introspection's send plus the validity the broker stated, of which at most six seconds count
// (ciphertoken.ValidFor), and that send comes no later than the revoke. The check at that answer's end asks the
// broker again (ciphertoken.Verifier.LiveKeptUntil) and waits for it at most one second more: a
// not-live answer closes the socket as a revoke, and no answer by then closes it for a reopen,
// which asks the broker afresh (brokerTokenStillLive). So it closes within about six seconds of
// the revoke when the broker answers at once, and at most about seven seconds after it. An upgrade
// the live socket's sight gate holds in its viewer read is checked so too, since its checks run
// from its resolution on, beside that read (liveSocketViewer): the gate's wait adds nothing to
// either figure.
const DefaultCredentialCheck = time.Second

// socketCheckRefusal is the answer to an upgrade whose socket's check ended with ended before
// the upgrade was admitted: what a request with the same credential is answered where the check
// judged it, and a fault of the server's where it had no answer in time. A check past its bound
// or its own broker deadline is errCheckPastBound, which is 500 INTERNAL, not a token refusal.
// A prompt broker failure keeps its 503 and retry interval; an established socket uses that
// same cause to reconnect instead (whileCallerResolves).
func socketCheckRefusal(ended error) error {
	if refusal, refused := core.BrokerTokenRefusal(ended); refused {
		return refusal
	}
	return ended
}

func (s *Server) RefusedBySocketCheck(w http.ResponseWriter, r *http.Request) bool {
	ended := socketCheckEndOf(r)
	if ended == nil {
		return false
	}
	s.WriteAuthenticationError(w, r, socketCheckRefusal(ended))
	return true
}

// socketCheckEndKey carries, on the request whileCallerResolves hands its handler, the
// *socketCheckEnd of that request's socket.
type SocketCheckEndKey struct{}

// socketCheckEnd is the error of the check that closed a socket (whileCallerResolves' closeFor),
// held only where the socket's context was still live, so a close the client caused holds none.
// Both sockets' sight gates read it through writeSocketRefusal, serveLiveSocket through
// refusedBySocketCheck after retiredBuild, and seenDocumentSocket through refusedBySocketCheck
// after its room reads and before handing the socket on. A check that closes the socket while any
// of those reads waits cancels that read, and the upgrade answers the check.
type SocketCheckEnd struct {
	mu  sync.Mutex
	err error
}

func (e *SocketCheckEnd) Hold(err error) {
	e.mu.Lock()
	e.err = err
	e.mu.Unlock()
}

// socketCheckEndOf is the error the check that closed r's socket ended with, or nil where none has
// or r carries no socketCheckEnd.
func socketCheckEndOf(r *http.Request) error {
	end, ok := r.Context().Value(SocketCheckEndKey{}).(*SocketCheckEnd)
	if !ok {
		return nil
	}
	end.mu.Lock()
	defer end.mu.Unlock()
	return end.err
}

// errCheckPastBound is startBoundedCheck's answer for a check that did not answer within
// socketCheckBound, on which whileCallerResolves closes the socket for a reopen.
var ErrCheckPastBound = errors.New("the socket's check did not answer within its bound")

const SelectNowQuery = "select now()"
