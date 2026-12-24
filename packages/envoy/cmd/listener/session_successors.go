package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// sessionSuccessorsPattern is the route of a session's successors (sessionSuccessorsHandler), one
// segment the session.
const sessionSuccessorsPattern = "/v1/sessions/{session}/successors"

// sessionSuccessorsHandler answers GET /v1/sessions/<session_id>/successors: the sessions that
// replaced that session (handoverSuccessors) as listenerwire.SessionSuccessors, the empty list for
// a session no one replaced. A handover record copies the replaced session's unread direct
// messages to its successor (role_handover.go, handOverDirectFrame), and each copy keeps the
// message's own delivery, so Dispatch reads this to let the successor answer that delivery
// (internal/dispatch/api, lookUpRoleHolderReply).
//
// The route holds the records to the rule the claim route wrote them under (handoverRefusal): it
// follows a chain of records only through sessions whose last registration names the principal
// the replaced session last registered as, each read from the known-session bucket's leader
// (recordedPrincipal), so a session that registered as another principal since the claim may no
// longer answer the replaced session's deliveries. A record stays on the stream, and names its
// successor here, for as long as the stream keeps it, a finished one included, since the copies
// it made stay on the successor's subject.
//
// The answer names that principal (Principal) only to Dispatch's own verified identity
// (ENVOY_DISPATCH_PRINCIPAL, the one caller whose send may carry a role mark,
// dispatchFieldRefusal): Dispatch holds a successor's reply on a broker token to it
// (actsForSuccessorPrincipal), and no other caller needs it. Every other caller - a session's
// broker token, the shared token, another identity, an open /v1, and every caller of a listener
// that names no Dispatch principal - is answered the same successors with no principal, so no
// session reads which person or service another session registered as. A principal-less answer
// names a principal no broker token acts for, so Dispatch refuses every broker-token successor
// reply it reads it for, as it refuses one against a listener that predates the route.
//
// The read runs within the route's budget (listenerSendRequestBudget) of the request's own
// context, as the registry route's does, on the listener's clock (listenerDeps.clk, the real one
// in every deployment), as is each read of a principal inside it (recordedPrincipal), and one that
// did not answer is the bus-unavailable 503 with Retry-After: 1 (writeBusUnavailable), naming only
// the session asked about (errSuccessorUnchecked) and logging the cause, which may name a successor.
// While the store is not open, keep the empty 200 answer that older readers expect.
// Mark the read pending for authenticated Dispatch so a handover check can retry.
// A broker token can read another session's records here, as it can on the registry route.
//
// An edge listener reads the records too: its grant (natsgrant.Edge) keeps the stream's
// STREAM.INFO, though it publishes no takeover lane and so writes no record of its own; the
// records are the shared listeners'. A successor is another session, so the edge names one only
// where it shows that session, confirmed by its stored record as a row of the session list is
// (shownSuccessors); a confirmation that did not answer is the bus-unavailable 503. Every other
// listener holds a broker token so to the private projects it names (privateHold.hidesSession): a
// session the rule hides is answered with no successors before its chain is read, and a successor
// the rule hides is left out; while the listener cannot tell, the read is the 503
// private_projects_unknown, and a known-session store that does not answer for a session the
// decision needs is the bus-unavailable 503.
func sessionSuccessorsHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		sessionID := r.PathValue("session")
		if sessionID == "" {
			writeJSONError(w, http.StatusBadRequest, "session_id is required", "session_id")
			return
		}
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
		defer cancel()
		// A session the private rule hides has no successor the read names, so its chain is not
		// read at all: nothing a read of it fails on can name a session to the caller.
		hold := d.privateProjects.holdOf(r)
		hidden, err := hold.hidesSession(d.sessions, d.known, sessionID)
		if err != nil {
			writePrivateHoldError(w, err)
			return
		}
		if hidden {
			writeJSON(w, http.StatusOK, listenerwire.SessionSuccessors{SessionID: sessionID, Successors: []string{}})
			return
		}
		// A read that failed is answered as the bus answer maps it (writeBusUnavailable): a
		// caller's invalid or oversized session id keeps its 400 or 413. Where the failure is of a
		// successor's own records (successorUnchecked), and the read is held to a scope - the edge's,
		// or the private rule's for a broker token - its text names no session but the one asked
		// about, its status and retry kept, and the log names the cause (successorFailure).
		sanitize := edgeScopeOf(r, nil) != nil || hold.mayHide()
		principal, successors, err := handoverSuccessors(ctx, d.clk(), d.client, d.known, sessionID)
		readPending := errors.Is(err, session.ErrKnownSessionsUnavailable)
		if err != nil && !readPending {
			writeBusUnavailable(w, successorFailure(logger, sessionID, err, sanitize))
			return
		}
		shown, err := shownSuccessors(ctx, edgeScopeOf(r, nil), d.sessions, successors)
		if err != nil {
			writeBusUnavailable(w, err)
			return
		}
		if shown, err = hold.shownSessions(d.sessions, d.known, shown); err != nil {
			// The visibility check of a successor reads that successor's records, and a read that
			// failed names it (stoppedScopes): the answer names it no more than the chain's read
			// does.
			if !errors.Is(err, errPrivateProjectsUnknown) {
				err = successorFailure(logger, sessionID, successorUnchecked{err: err}, true)
			}
			writePrivateHoldError(w, err)
			return
		}
		// Dispatch holds a successor's reply to this principal (lookUpRoleHolderReply), so it is
		// named only beside a session it is the principal of, and only to Dispatch itself.
		fromDispatch := d.dispatchPrincipal != "" && verifiedPrincipal(r) == d.dispatchPrincipal
		if len(shown) == 0 || !fromDispatch {
			principal = ""
		}
		writeJSON(w, http.StatusOK, listenerwire.SessionSuccessors{
			SessionID: sessionID, Principal: principal, Successors: shown, ReadPending: fromDispatch && readPending,
		})
	}
}

// successorUnchecked is a failed read of a successor's own records - its known-session record, or
// the handover records naming who replaced it - rather than of the session asked about: its error
// names that successor (handoverSuccessors, the visibility check).
type successorUnchecked struct{ err error }

func (e successorUnchecked) Error() string { return e.err.Error() }

func (e successorUnchecked) Unwrap() error { return e.err }

// sanitizedFailure is a failure whose text names only what its caller may see, with its cause kept
// beneath for the answer's classification: writeBusUnavailable's status, Retry-After and prefix,
// and writePrivateHoldError's choice of answer, read the cause, and the body carries the text.
type sanitizedFailure struct {
	text  string
	cause error
}

func (e sanitizedFailure) Error() string { return e.text }

func (e sanitizedFailure) Unwrap() error { return e.cause }

// successorFailure is err, the failed read of sessionID's successors, as its answer carries it:
// where sanitize is set and err is a successor's (successorUnchecked), text that names sessionID
// and no successor (errSuccessorUnchecked) over the cause, which the log names whole; and err as it
// is, naming the session asked about, otherwise - a read of that session's own records, and every
// read a service credential makes, which acts for any project.
func successorFailure(logger *logging.Logger, sessionID string, err error, sanitize bool) error {
	var unchecked successorUnchecked
	if !sanitize || !errors.As(err, &unchecked) {
		return fmt.Errorf("read the sessions that replaced session %s: %w", sessionID, err)
	}
	logger.Warn("listener could not check a session in the chain of successors of a session; the read is answered naming no successor",
		slog.String("session_id", sessionID), slog.String("error", err.Error()))
	return sanitizedFailure{text: fmt.Sprintf("read the sessions that replaced session %s: %s", sessionID, errSuccessorUnchecked), cause: err}
}

// errSuccessorUnchecked is the text of a successor read's answer for a successor that could not be
// checked: it names no session, since the read that failed may be of a successor the caller may not
// see, and the listener's log names the cause.
var errSuccessorUnchecked = errors.New("a session in its chain of successors could not be checked")

// handoverSuccessors is every session that replaced sessionID, sorted and each once, and the
// principal sessionID last registered as (recordedPrincipal), which each of them last registered
// as too: each session a handover record names as the successor of sessionID
// (bus.Client.HandoverSuccessors), and each session that replaced one of those in turn, however
// long the chain, since a copy of a message handed to a session that is replaced before it reads
// it is handed on to the session that replaced it, its delivery unchanged, and the copies have no
// bound on their hops. A session is followed only while its last registration names that
// principal, the rule each record was written under (handoverRefusal); one that does not is not
// named, nor is any session only it leads to. Each session is read once, so a chain that comes
// back round ends there. A session with no recorded principal has no confirmed successors.
// An unavailable store returns ErrKnownSessionsUnavailable. An unfinished read never returns a
// partial chain. Each read of a principal is bounded on clk (recordedPrincipal). A failed read of
// a successor's own records - its known-session record, or the handover records naming who
// replaced it - is successorUnchecked, since its error names that successor; a failed read of
// sessionID's own is answered as it is.
func handoverSuccessors(ctx context.Context, clk clock.Timeouts, client *bus.Client, known *session.KnownSessions, sessionID string) (string, []string, error) {
	principal, state, err := recordedPrincipal(ctx, clk, known, sessionID)
	if err == nil && state == principalUnavailable {
		return "", nil, session.ErrKnownSessionsUnavailable
	}
	if err != nil || state != principalRecorded {
		return "", []string{}, err
	}
	named := map[string]bool{sessionID: true}
	successors := []string{}
	for from := []string{sessionID}; len(from) > 0; {
		var next []string
		for _, replaced := range from {
			listed, err := client.HandoverSuccessors(ctx, replaced)
			if err != nil {
				if replaced != sessionID {
					err = successorUnchecked{err: err}
				}
				return "", nil, err
			}
			for _, successor := range listed {
				if named[successor] {
					continue
				}
				named[successor] = true
				other, state, err := recordedPrincipal(ctx, clk, known, successor)
				if err != nil {
					return "", nil, successorUnchecked{err: err}
				}
				if state == principalUnavailable {
					return "", nil, session.ErrKnownSessionsUnavailable
				}
				if state == principalRecorded && other == principal {
					successors = append(successors, successor)
					next = append(next, successor)
				}
			}
		}
		from = next
	}
	slices.Sort(successors)
	return principal, successors, nil
}

// shownSuccessors is successors, in their order, less each session scope does not show confirmed
// by its stored record (edgeScope.showsConfirmed, judged on the entry this listener's cache holds
// for it, and on none for a session it holds no entry of), and the empty list, never nil, for
// none. A nil scope, every listener but the edge, shows them all and reads nothing. A
// confirmation that did not answer is its error, which names no session (confirmUnanswered).
func shownSuccessors(ctx context.Context, scope *edgeScope, sessions *session.SessionRegistry, successors []string) ([]string, error) {
	shown := make([]string, 0, len(successors))
	if scope == nil {
		return append(shown, successors...), nil
	}
	for _, successor := range successors {
		entry, _ := sessions.Get(successor)
		ok, err := scope.showsConfirmed(ctx, sessions, successor, entry)
		if err != nil {
			return nil, err
		}
		if ok {
			shown = append(shown, successor)
		}
	}
	return shown, nil
}
