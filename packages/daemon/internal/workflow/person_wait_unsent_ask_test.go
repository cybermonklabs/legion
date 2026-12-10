package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// implementerSteps is each merge-forward row the outbox holds for the implementer, by step.
func implementerSteps(t *testing.T, pool *pgxpool.Pool) []record.MergeForwardStep {
	t.Helper()
	steps := []record.MergeForwardStep{}
	for _, message := range mergeForwardMessages(t, pool) {
		if message.Role == claim.RoleImplementer {
			steps = append(steps, message.Step)
		}
	}
	return steps
}

// While the tree waits on a person, a conflict confirmed in implementing records the implementer's
// ask and queues no row of it. The implementer then completes, and the move into testing withdraws
// the ask: no merge-forward row of any step may reach the implementer, which was never told to
// merge, so nothing wakes it during the wait. The record still holds the ask withdrawn.
func TestAWithdrawalOfAnAskNeverSentSendsNothing(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
	seedLaunch(t, pool, 1)
	waitsOnThePerson(t, pool)
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	if got := implementerSteps(t, pool); len(got) != 0 {
		t.Fatalf("merge-forward rows to the implementer %v after the held conflict, want none", got)
	}
	completesImplementingAt(t, pool)
	if at := storedIssue(t, pool, "LEGION-208").Phase; at != phase.Testing {
		t.Fatalf("after the implementer's completion the issue is in %s, want testing", at)
	}
	if got := implementerSteps(t, pool); len(got) != 0 {
		t.Fatalf("merge-forward rows to the implementer %v while the tree waits on a person, want none: the ask was never sent", got)
	}
	if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked == nil || !asked.Withdrawn {
		t.Fatalf("the record's merge forward = %+v, want the implementer's ask withdrawn", asked)
	}
}

// The opposite: an ask told before the wait began, then the wait, then the implementer's
// completion. The implementer holds the ask, so the move into testing tells it the withdrawal
// during the wait.
func TestAWithdrawalOfAnAskToldBeforeTheWaitIsSent(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
	seedLaunch(t, pool, 1)
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	asksDelivered(t, pool, 1)
	waitsOnThePerson(t, pool)
	completesImplementingAt(t, pool)
	got := implementerSteps(t, pool)
	if len(got) != 1 || got[0] != record.MergeForwardWithdrawn {
		t.Fatalf("merge-forward rows to the implementer %v, want its one withdrawal", got)
	}
}

// A record an older release wrote names no role, no sentLaunch and no unsent: it reads as sent,
// and its withdrawal goes out at the implementer's completion, wait or no wait.
func TestAnOlderReleasesAskReadsAsSent(t *testing.T) {
	t.Parallel()
	for _, waits := range []bool{true, false} {
		name := "no question open"
		if waits {
			name = "with the question open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
			seedLaunch(t, pool, 1)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), `update pull_requests set merge_forward = jsonb_build_object(
					'head', $1::text, 'base', 'main', 'phase', 'implementing', 'why', 'required-check-not-green',
					'askedAt', $2::text) where issue = 'LEGION-208'`, conflictHead, firstConflictRead.Add(time.Minute).Format(time.RFC3339Nano))
				return err
			})
			asked := recordedPR(t, pool, "LEGION-208").MergeForward
			if asked == nil || asked.Unsent || asked.Asked() != claim.RoleImplementer || asked.SentLaunch != 0 {
				t.Fatalf("the older release's record reads %+v, want the implementer's ask, sent", asked)
			}
			if waits {
				waitsOnThePerson(t, pool)
			}
			completesImplementingAt(t, pool)
			got := implementerSteps(t, pool)
			if len(got) != 1 || got[0] != record.MergeForwardWithdrawn {
				t.Fatalf("merge-forward rows to the implementer %v, want its one withdrawal", got)
			}
		})
	}
}
