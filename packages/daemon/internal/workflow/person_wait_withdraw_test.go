package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// implementerRows is every merge-forward row the outbox holds for the implementer.
func implementerRows(t *testing.T, pool *pgxpool.Pool) []record.MergeForwardMessage {
	t.Helper()
	rows := []record.MergeForwardMessage{}
	for _, message := range mergeForwardMessages(t, pool) {
		if message.Role == claim.RoleImplementer {
			rows = append(rows, message)
		}
	}
	return rows
}

// While the tree waits on a person, a conflict confirmed in implementing records the implementer's
// ask with no row of it queued, so the record marks it unsent (record.MergeForward.Unsent). The
// implementer's completion then moves the issue into testing, whose round withdraws the ask
// (withdrawUnowed): an ask that never reached the implementer is withdrawn on the record alone,
// with no withdrawal sent, and the implementer is sent no merge-forward row at all. The control,
// with no question open, asks at the read and withdraws the ask by a message.
func TestAWithdrawalOfAnAskTheWaitNeverSentTellsNobody(t *testing.T) {
	t.Parallel()
	why := record.ConflictCheckNotGreen
	requiresCI := &record.BaseRules{Required: []string{"ci"}}
	for _, waits := range []bool{true, false} {
		name := "control: no question open"
		if waits {
			name = "with the question open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := plannedConflictIssue(t, phase.Implementing, settledGreen("lint"), "implementer", "tester")
			seedLaunch(t, pool, 1)
			if waits {
				waitsOnThePerson(t, pool)
			}
			confirmsConflict(t, pool, requiresCI)
			asked := recordedPR(t, pool, "LEGION-208").MergeForward
			if asked == nil || asked.Unsent != waits {
				t.Errorf("the record's merge forward after the confirmed conflict = %+v, want the implementer's ask with Unsent %t", asked, waits)
			}
			completesImplementingAt(t, pool)
			if got := issuePhase(t, pool); got != phase.Testing {
				t.Fatalf("after the implementer's completion the issue is in %s, want testing", got)
			}
			want := []record.MergeForwardMessage{withChecks(implementerAsked(phase.Implementing, why), "ci"), withdrawnIn(phase.Testing, why)}
			if waits {
				want = []record.MergeForwardMessage{}
			}
			if got := implementerRows(t, pool); !reflect.DeepEqual(got, want) {
				t.Fatalf("the implementer's merge-forward rows are %+v, want %+v", got, want)
			}
			if withdrawn := recordedPR(t, pool, "LEGION-208").MergeForward; withdrawn == nil || !withdrawn.Withdrawn {
				t.Fatalf("the record's merge forward after the move into testing = %+v, want it withdrawn", withdrawn)
			}
		})
	}
}

// An ask the implementer was told before the tree began to wait on a person still gets its
// withdrawal when the implementer completes during the wait: the implementer holds the ask, so
// only the withdrawal tells it not to merge the base into the tester's workspace once the wait
// ends. The withdrawal is not a push request, and the wait holds nothing of it.
func TestAWithdrawalOfAnAskToldBeforeTheWaitIsSentDuringIt(t *testing.T) {
	t.Parallel()
	why := record.ConflictCheckNotGreen
	pool := plannedConflictIssue(t, phase.Implementing, settledGreen("lint"), "implementer", "tester")
	seedLaunch(t, pool, 1)
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked == nil || asked.Unsent {
		t.Errorf("the record's merge forward after the ask was queued = %+v, want it sent", asked)
	}
	asksDelivered(t, pool, 1)
	waitsOnThePerson(t, pool)
	completesImplementingAt(t, pool)
	if got := issuePhase(t, pool); got != phase.Testing {
		t.Fatalf("after the implementer's completion the issue is in %s, want testing", got)
	}
	if got, want := implementerRows(t, pool), []record.MergeForwardMessage{withdrawnIn(phase.Testing, why)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the implementer's merge-forward rows are %+v, want the one withdrawal %+v", got, want)
	}
}

// The mark records whether a row of the ask was ever queued, and the first row queued clears it:
// the ask the wait held is unsent, and once the wait's end sends it (resumePushes, queueAsk) the
// record holds it sent, so a withdrawal after that tells the implementer.
func TestTheFirstRowOfAHeldAskMarksItSent(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
	seedLaunch(t, pool, 1)
	waitsOnThePerson(t, pool)
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked == nil || !asked.Unsent {
		t.Fatalf("the record's merge forward while the tree waits on a person = %+v, want it unsent", asked)
	}
	closesTheQuestion(t, pool, readsAfter(2*conflictConfirmWait))
	if got := implementerRows(t, pool); len(got) != 1 || got[0].Step != record.MergeForwardAsk {
		t.Fatalf("the implementer's merge-forward rows once the question closed are %+v, want the one ask", got)
	}
	if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked == nil || asked.Unsent {
		t.Fatalf("the record's merge forward once the wait's end queued its row = %+v, want it sent", asked)
	}
}

// A record an older release wrote names no mark (its jsonb has no `unsent` key), so it reads as
// sent: the release before this one sent every ask it recorded, and its withdrawal still goes out.
func TestAnAskARecordWithoutTheMarkHoldsIsWithdrawnByAMessage(t *testing.T) {
	t.Parallel()
	why := record.ConflictCheckNotGreen
	pool := plannedConflictIssue(t, phase.Implementing, settledGreen("lint"), "implementer", "tester")
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = $1 and issue = 'LEGION-208'`,
		string(record.OutboxKindMergeForward)); err != nil {
		t.Fatalf("deliver the ask's row: %v", err)
	}
	// The jsonb the release before writes: the fields it knows, and no role, sentLaunch or unsent.
	if _, err := pool.Exec(t.Context(), `update pull_requests set merge_forward = jsonb_build_object(
		'head', $1::text, 'base', 'main', 'phase', 'implementing', 'why', $2::text, 'askedAt', '2026-11-19T01:01:00Z')
		where issue = 'LEGION-208'`, conflictHead, string(why)); err != nil {
		t.Fatalf("write the record as the release before writes it: %v", err)
	}
	if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked == nil || asked.Unsent || asked.Asked() != claim.RoleImplementer {
		t.Fatalf("the record the release before wrote reads %+v, want the implementer's ask, sent", asked)
	}
	waitsOnThePerson(t, pool)
	completesImplementingAt(t, pool)
	if got, want := implementerRows(t, pool), []record.MergeForwardMessage{withdrawnIn(phase.Testing, why)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the implementer's merge-forward rows are %+v, want the one withdrawal %+v", got, want)
	}
}

// The merger's ask replaces the implementer's in merging (mergeForward's withdrawnBy), and an
// implementer's ask the wait kept unsent is replaced with no withdrawal sent: the implementer was
// never told to merge. The record is written as the wait leaves it, and the merger's ask, which is
// itself held while the tree waits, is the one the record holds after.
func TestTheMergersAskReplacesAnUnsentAskOfTheImplementerSilently(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Merging, PhaseStatus(phase.Merging), settledGreen("lint"))
	waitsOnThePerson(t, pool)
	engine := readsAfter(time.Minute)
	onStored(t, pool, engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		pr, err := engine.store.PullRequest(ctx, tx, issue.Key)
		if err != nil || pr == nil {
			return err
		}
		pr.MergeForward = &record.MergeForward{Head: conflictHead, Base: "main", Role: claim.RoleImplementer, Phase: phase.Implementing,
			Why: record.ConflictCheckNotGreen, AskedAt: firstConflictRead, Unsent: true}
		return engine.store.PutPullRequest(ctx, tx, *pr)
	})
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	if got := implementerRows(t, pool); len(got) != 0 {
		t.Fatalf("the implementer's merge-forward rows are %+v, want none: it was never told to merge", got)
	}
	if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked == nil || asked.Asked() != claim.RoleMerger || !asked.Unsent {
		t.Fatalf("the record's merge forward = %+v, want the merger's ask, unsent while the tree waits", asked)
	}
}
