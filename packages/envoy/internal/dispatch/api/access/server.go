package access

import (
	"errors"

	"net/http"

	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// defaultCredentialCheck is CredentialCheck when DepsInput leaves it zero: one second
// (defaultSocketCheckBound says what that gives a sign-in and a personal token). A broker token's
// live socket and document socket close later: the answer each check reuses holds until its
// introspection's send plus the validity the broker stated (ciphertoken.ValidFor, at most eight
// seconds), and that send comes no later than the revoke. The check at that answer's end asks the
// broker again (ciphertoken.Verifier.LiveKeptUntil) and waits for it at most one second more: a
// not-live answer closes the socket as a revoke, and no answer by then closes it for a reopen,
// which asks the broker afresh (brokerTokenStillLive). So it closes within about eight seconds of
// the revoke when the broker answers at once, and at most about nine seconds after it. An upgrade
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
func SocketCheckRefusal(ended error) error {
	if refusal, refused := core.BrokerTokenRefusal(ended); refused {
		return refusal
	}
	return ended
}

// socketCheckEndKey carries, on the request whileCallerResolves hands its handler, the
// *socketCheckEnd of that request's socket.
type SocketCheckEndKey struct{}

// socketCheckEnd is the error of the check that closed a socket (whileCallerResolves' closeFor),
// held only where the socket's context was still live, so a close the client caused holds none.
// The live socket's sight gate reads it once its viewer read has failed (liveSocketViewer), and
// serveLiveSocket once its read of the page's build has returned (retiredBuild), before it
// upgrades; the document socket's gate reads it once its viewer read has failed
// (documentSocketViewer), and seenDocumentSocket once its room's reads have returned, before it
// hands the socket on. A check that closes the socket while any of those reads waits cancels that
// read, and the upgrade answers the check.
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
func SocketCheckEndOf(r *http.Request) error {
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

func (s *Server) settingsWriter(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	if s.CallerHoldsScope(r, model.ScopePerson) {
		return s.ActingPerson(w, r)
	}
	if !core.ActorNamesWriter(supplied) {
		sent := core.RequestSessionSent(r)
		core.WarnOfALoneCR(r, "session", sent)
		if session := strings.TrimSpace(sent); session != "" {
			supplied = &model.Actor{Kind: "session", ID: session}
		}
	}
	return s.RequireActor(w, r, supplied)
}
