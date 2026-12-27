package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

const sessionSuccessorsPattern = "/v1/sessions/{session}/successors"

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
			if !errors.Is(err, errPrivateProjectsUnknown) {
				err = successorFailure(logger, sessionID, successorUnchecked{err: err}, true)
			}
			writePrivateHoldError(w, err)
			return
		}
		var replaced []string
		if !readPending {
			replaced, err = replacedSessions(ctx, d.clk(), d.known, edgeScopeOf(r, nil), sessionID)
			readPending = errors.Is(err, session.ErrKnownSessionsUnavailable)
			if err != nil && !readPending {
				writeBusUnavailable(w, successorFailure(logger, sessionID, err, sanitize))
				return
			}
			if replaced, err = hold.shownSessions(d.sessions, d.known, replaced); err != nil {
				if !errors.Is(err, errPrivateProjectsUnknown) {
					err = successorFailure(logger, sessionID, successorUnchecked{err: err}, true)
				}
				writePrivateHoldError(w, err)
				return
			}
		}
		fromDispatch := d.dispatchPrincipal != "" && verifiedPrincipal(r) == d.dispatchPrincipal
		if len(shown) == 0 || !fromDispatch {
			principal = ""
		}
		writeJSON(w, http.StatusOK, listenerwire.SessionSuccessors{
			SessionID: sessionID, Principal: principal, Successors: shown, Replaced: replaced, ReadPending: fromDispatch && readPending,
		})
	}
}

type successorUnchecked struct{ err error }

func (e successorUnchecked) Error() string { return e.err.Error() }

func (e successorUnchecked) Unwrap() error { return e.err }

type sanitizedFailure struct {
	text  string
	cause error
}

func (e sanitizedFailure) Error() string { return e.text }

func (e sanitizedFailure) Unwrap() error { return e.cause }

func successorFailure(logger *logging.Logger, sessionID string, err error, sanitize bool) error {
	var unchecked successorUnchecked
	if !sanitize || !errors.As(err, &unchecked) {
		return fmt.Errorf("read the sessions that replaced session %s: %w", sessionID, err)
	}
	logger.Warn("listener could not check a session in the chain of successors of a session; the read is answered naming no successor",
		slog.String("session_id", sessionID), slog.String("error", err.Error()))
	return sanitizedFailure{text: fmt.Sprintf("read the sessions that replaced session %s: %s", sessionID, errSuccessorUnchecked), cause: err}
}

var errSuccessorUnchecked = errors.New("a session in its chain of successors could not be checked")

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
			for _, successor := range slices.Concat(listed, known.ReplacedBy(replaced)) {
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
