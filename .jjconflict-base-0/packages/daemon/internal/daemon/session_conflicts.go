package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *supervision) holdRecordedSessions(ctx context.Context) error {
	holding, endHolding := s.plan.claimCall(ctx, holdRecordedSessionsCall)
	defer endHolding()
	return store.Transact(holding, s.supervisor.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		held, err := s.supervisor.store.HoldRecordedSessions(ctx, s.plan.project, s.supervisor.dispatchProject, time.Now().UTC())
		if err != nil {
			return err
		}
		if held > 0 {
			pg.OnCommit(ctx, func() {
				s.log.Warn("supervise: held session names claims recorded while a daemon before the hold ran on this database",
					"names", held)
			})
		}
		return nil
	})
}

func (s *supervision) suspendSessionConflicts(ctx context.Context) error {
	reading, endReading := s.plan.claimCall(ctx, readSessionConflictsCall)
	conflicts, err := s.supervisor.store.SessionConflicts(reading, s.plan.project, s.supervisor.dispatchProject, time.Now().UTC())
	endReading()
	if err != nil {
		return err
	}
	suspended := map[claim.Token]bool{}
	for _, c := range conflicts {
		holder := string(c.Holder)
		if holder == "" {
			holder = "none"
		}
		if len(c.Claims) == 0 {
			s.log.Warn("supervise: a session name only an abandoned session records is held for another claim or for none; nothing resumes or enrolls an abandoned session, so no claim is suspended",
				"kind", c.Hold.Kind, "name", c.Hold.Name, "holder", holder, "abandoned", c.Abandoned)
			continue
		}
		line := []any{"kind", c.Hold.Kind, "name", c.Hold.Name, "holder", holder, "claims", c.Claims}
		if len(c.Abandoned) > 0 {
			line = append(line, "abandoned", c.Abandoned)
		}
		switch {
		case c.Unholdable:
			s.log.Error("supervise: a session name this daemon cannot hold, past the bound or not a clean path, is recorded by claims; each of them this daemon supervises is suspended until an operator gives it a new session",
				append(line, "bytes", len(c.Hold.Name))...)
		default:
			if c.Holder == "" {
				claims := make([]string, len(c.Claims))
				for i, token := range c.Claims {
					claims[i] = supervise.SQLLiteral(string(token))
				}
				line = append(line, "settle", "update claim_sessions set claim = '<token>' where project = "+supervise.SQLLiteral(s.plan.project)+
					" and kind = "+supervise.SQLLiteral(string(c.Hold.Kind))+" and name = "+supervise.SQLLiteral(c.Hold.Name)+" and claim = ''"+
					" and '<token>' in ("+strings.Join(claims, ", ")+")")
			}
			s.log.Error("supervise: a session name is recorded by claims that do not hold it; each of them this daemon supervises is suspended until an operator gives it a new session, or records it as the rightful holder of a name held for none, and resumes it", line...)
		}
		for _, token := range c.Claims {
			if err := ctx.Err(); err != nil {
				return err
			}
			m, ok := s.supervisor.Machine(token)
			if !ok || suspended[token] {
				continue
			}
			suspended[token] = true
			suspending, endSuspending := s.plan.claimCall(ctx, suspendCall(token))
			err := m.Handle(suspending, supervise.SuspendSessionNotHeld(token,
				fmt.Sprintf("session name not its own: %s %s", c.Hold.Kind, c.Hold.Name)))
			ended := suspending.Err()
			endSuspending()
			var refused *supervise.RefusedError
			switch {
			case err == nil:
			case errors.As(err, &refused):
				s.log.Warn("supervise: the suspension of a claim recording a session name it does not hold was refused; it is left as it is",
					"claim", token, "kind", c.Hold.Kind, "name", c.Hold.Name, "state", refused.State, "reason", refused.Reason, "error", err)
			case errors.Is(err, supervise.ErrSuspendHeld):
				s.log.Warn("supervise: the suspension of a claim recording a session name it does not hold waits for its turn or its launch",
					"claim", token, "kind", c.Hold.Kind, "name", c.Hold.Name)
			case ended != nil:
				return fmt.Errorf("suspend %s, which records the %s %s it does not hold: %w", token, c.Hold.Kind, c.Hold.Name, err)
			default:
				s.log.Error("supervise: the suspension of a claim recording a session name it does not hold failed; it is left as it is, contained: its hold refuses every relaunch, resume and new enrollment of it, its process's enrollment is revoked once the broker confirms the revocation (or recorded no longer if the broker refuses that for good), and the daemon publishes nothing to its role and sends it no task and no compaction; where the runtime refused the stop the process runs on, and the Envoy listener does not yet withhold its role, until it is stopped (legion claims suspend, or a stop of its pod or pane by hand); where another claim's live process runs under the same session id, the role stays with that session while it lives; the next boot asks again",
					"claim", token, "kind", c.Hold.Kind, "name", c.Hold.Name, "error", err)
			}
		}
	}
	return nil
}
