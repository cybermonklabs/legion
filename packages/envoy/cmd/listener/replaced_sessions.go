package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

var errReplacedUnrecorded = errors.New("the claim was not written, since the session that it replaces could not be recorded first, so claim again")

const replacedUnreadWarning = "the sessions that this session replaced could not be read, so this answer names none; GET /v1/sessions/{session_id}/successors answers them"

func replacedSessions(ctx context.Context, clk clock.Timeouts, known *session.KnownSessions, scope *edgeScope, sessionID string) ([]string, error) {
	own, state, err := recordedRegistration(ctx, clk, known, sessionID)
	switch {
	case err != nil:
		return nil, err
	case state == principalUnavailable:
		return nil, session.ErrKnownSessionsUnavailable
	case state != principalRecorded:
		return nil, nil
	}
	named := map[string]bool{sessionID: true}
	var replaced []string
	for from := own.Replaced; len(from) > 0; {
		var next []string
		for _, earlier := range from {
			if named[earlier] {
				continue
			}
			named[earlier] = true
			record, state, err := recordedRegistration(ctx, clk, known, earlier)
			switch {
			case err != nil:
				return nil, successorUnchecked{err: err}
			case state == principalUnavailable:
				return nil, session.ErrKnownSessionsUnavailable
			case state != principalRecorded || record.Principal != own.Principal:
				continue
			}
			next = append(next, record.Replaced...)
			if scope.showsRecord(record) {
				replaced = append(replaced, earlier)
			}
		}
		from = next
	}
	slices.Sort(replaced)
	return replaced, nil
}

func claimReplaced(ctx context.Context, r *http.Request, d *listenerDeps, logger *logging.Logger, claimant, named string) (replaced []string, warning string) {
	if named == "" {
		if record, _ := d.known.Get(claimant); len(record.Replaced) == 0 {
			return nil, ""
		}
	}
	replaced, err := replacedSessions(ctx, d.clk(), d.known, edgeScopeOf(r, nil), claimant)
	if err == nil {
		replaced, err = d.privateProjects.holdOf(r).shownSessions(d.sessions, d.known, replaced)
	}
	if err != nil {
		logger.Warn("listener role claim landed, but the sessions that its session replaced could not be read; the answer names none",
			slog.String("session_id", claimant), slog.String("error", err.Error()))
		return nil, replacedUnreadWarning
	}
	return replaced, ""
}
