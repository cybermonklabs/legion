package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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
		answer, err := sessionSuccessors(ctx, d, sessionID, edgeScopeOf(r, nil), d.privateProjects.holdOf(r),
			d.dispatchPrincipal != "" && verifiedPrincipal(r) == d.dispatchPrincipal, logger)
		if err != nil {
			writePrivateHoldError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, answer)
	}
}

func sessionSuccessors(ctx context.Context, d *listenerDeps, sessionID string, scope *edgeScope, hold *privateHold, forDispatch bool, logger *logging.Logger) (listenerwire.SessionSuccessors, error) {
	var none listenerwire.SessionSuccessors
	hidden, err := hold.hidesNamed(d.sessions, d.known, sessionID)
	if err == nil && !hidden {
		hidden, err = scope.hidesNamed(d.sessions, d.known, sessionID)
	}
	if err != nil {
		return none, err
	}
	if hidden {
		return listenerwire.SessionSuccessors{SessionID: sessionID, Successors: []string{}}, nil
	}
	sanitize := scope != nil || hold.mayHide()
	principal, successors, err := handoverSuccessors(ctx, d, sessionID, sanitize)
	readPending := errors.Is(err, session.ErrKnownSessionsUnavailable)
	if err != nil && !readPending {
		return none, successorFailure(logger, sessionID, err, sanitize)
	}
	shown, err := shownSuccessors(ctx, scope, d.sessions, successors)
	if err != nil {
		return none, err
	}
	if shown, err = hold.shownSessions(d.sessions, d.known, shown); err != nil {
		if !errors.Is(err, errPrivateProjectsUnknown) {
			err = successorFailure(logger, sessionID, successorUnchecked{err: err}, true)
		}
		return none, err
	}
	if len(shown) == 0 || !forDispatch {
		principal = ""
	}
	return listenerwire.SessionSuccessors{
		SessionID: sessionID, Principal: principal, Successors: shown, ReadPending: forDispatch && readPending,
	}, nil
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

var errLinksUnread = errors.New("this listener cannot read whether the role service knows more sessions that replaced it")

func handoverSuccessors(ctx context.Context, d *listenerDeps, sessionID string, withoutLists bool) (string, []string, error) {
	lists := sessionLists{d: d, off: withoutLists, read: map[string]listedSession{}}
	principal, state, err := lists.principal(ctx, sessionID)
	switch {
	case err != nil:
		return "", []string{}, err
	case state == principalUnavailable:
		return "", nil, session.ErrKnownSessionsUnavailable
	}
	recorded := state == principalRecorded
	linked, err := d.sides.linksSessions(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", errLinksUnread, err)
	}
	successors := []string{}
	if !recorded {
		if !linked {
			return "", successors, nil
		}
		chain, err := lists.chain(ctx, sessionID)
		if err != nil {
			return "", nil, err
		}
		for _, link := range chain {
			successors = append(successors, link.Successor)
		}
		slices.Sort(successors)
		return "", successors, nil
	}
	named := map[string]bool{sessionID: true}
	for from := []string{sessionID}; len(from) > 0; {
		var next []string
		for _, replaced := range from {
			listed, err := lists.successors(ctx, replaced, linked)
			if err != nil {
				if replaced != sessionID {
					err = successorUnchecked{err: err}
				}
				return "", nil, err
			}
			for successor, ofOnePrincipal := range listed {
				if named[successor] {
					continue
				}
				other, state, err := lists.principal(ctx, successor)
				if err != nil {
					return "", nil, successorUnchecked{err: err}
				}
				if state == principalUnavailable {
					return "", nil, session.ErrKnownSessionsUnavailable
				}
				if state == principalRecorded {
					ofOnePrincipal = other == principal
				}
				if ofOnePrincipal {
					named[successor] = true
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

type listedSession struct {
	node      mailrules.HandoverNode
	principal string
}

type sessionLists struct {
	d    *listenerDeps
	off  bool
	read map[string]listedSession
}

func (l sessionLists) last(ctx context.Context, sessionID string) (listedSession, error) {
	if listed, ok := l.read[sessionID]; ok || l.off || !native.ValidNativeSessionID(sessionID) {
		return listed, nil
	}
	entry, err := lastListEntry(ctx, l.d.client, sessionID)
	if err != nil {
		return listedSession{}, err
	}
	listed := listedSession{node: entry.node(sessionID)}
	if entry != nil && listed.node.OnNewPath {
		side := l.d.consumers.askSide(ctx, sessionID, nil)
		switch {
		case side.Lack == sessionpath.LacksRead:
			return listedSession{}, fmt.Errorf("read which path serves session %s: %w", sessionID, &sideNotKnownError{lack: side.Lack})
		case side.Moved && side.Side == sessionpath.Old:
			listed.node.OnNewPath, listed.node.To = false, ""
		default:
			rights, err := entry.rights(sessionID)
			if err != nil {
				return listedSession{}, err
			}
			listed.principal = oauthwire.Principal(rights.OnBehalfOf, rights.Scope, rights.Projects, rights.ReadOnly)
		}
	}
	l.read[sessionID] = listed
	return listed, nil
}

func (l sessionLists) principal(ctx context.Context, sessionID string) (string, principalRecord, error) {
	listed, err := l.last(ctx, sessionID)
	switch {
	case err != nil:
		return "", principalUnavailable, err
	case listed.principal != "":
		return listed.principal, principalRecorded, nil
	}
	return recordedPrincipal(ctx, l.d.clk(), l.d.known, sessionID)
}

func (l sessionLists) successors(ctx context.Context, replaced string, linked bool) (map[string]bool, error) {
	recorded, err := l.d.client.HandoverSuccessors(ctx, replaced)
	if err != nil {
		return nil, err
	}
	inList, err := l.successor(ctx, replaced)
	if err != nil {
		return nil, err
	}
	if inList != "" {
		recorded = append(recorded, inList)
	}
	listed := make(map[string]bool, len(recorded))
	for _, successor := range recorded {
		listed[successor] = false
	}
	if !linked {
		return listed, nil
	}
	chain, err := l.chain(ctx, replaced)
	if err != nil {
		return nil, err
	}
	for _, link := range chain {
		if link.Predecessor == replaced {
			listed[link.Successor] = true
		}
	}
	return listed, nil
}

func (l sessionLists) chain(ctx context.Context, replaced string) ([]native.RoleChainRow, error) {
	ctx, cancel := clock.WithShownTimeout(l.d.clk(), ctx, sendRequestBound(handoverReadBound))
	defer cancel()
	chain, err := l.d.sides.service.replacedBy(ctx, replaced)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errLinksUnread, err)
	}
	return chain, nil
}

func (l sessionLists) successor(ctx context.Context, replaced string) (string, error) {
	first, err := l.last(ctx, replaced)
	if err != nil || first.node.To == "" {
		return "", err
	}
	way, err := handoverWay(first.node, func(next string) (mailrules.HandoverNode, error) {
		listed, err := l.last(ctx, next)
		return listed.node, err
	})
	if err != nil || mailrules.FollowHandovers(replaced, way).End == "" {
		return "", err
	}
	return first.node.To, nil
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
