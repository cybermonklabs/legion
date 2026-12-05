package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func endingEngineAt(d time.Duration, ended *[]string) *Engine {
	e := readsAfter(d)
	e.cfg.MergeForwardEnded = func(key string) { *ended = append(*ended, key) }
	return e
}

// wantTakeMergeOwed reads, as the take of the tester's claim on entryIssue reads it, whether a merge
// forward is owed and to whom: on a run with no plan rows every role's agent reads the issue's own
// pull request.
func wantTakeMergeOwed(t *testing.T, pool *pgxpool.Pool, want claim.Role) {
	t.Helper()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		role, owed, err := MergeForwardOwed(ctx, record.NewStore(), tx, entryIssue, claim.RoleTester, "")
		if err == nil && (role != want || owed != (want != "")) {
			t.Errorf("merge forward owed to %q (owed %t), want %q", role, owed, want)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func wantMergeEnd(t *testing.T, ended []string) {
	t.Helper()
	if !slices.Equal(ended, []string{entryIssue}) {
		t.Fatalf("reported hold ends = %v, want [%s]", ended, entryIssue)
	}
}

func TestTakeHoldOfAnOwedMergeForwardEndsAtTheLanding(t *testing.T) {
	t.Parallel()
	pool := testerHeldWhileTheImplementerMerges(t)
	var ended []string
	applyRefusingNothing(t, pool, endingEngineAt(2*time.Minute+30*time.Second, &ended), conflictingRead(requiresCurrent))
	if len(ended) != 0 {
		t.Fatalf("a read that keeps the ask reported its end: %v", ended)
	}
	wantTakeMergeOwed(t, pool, claim.RoleImplementer)
	applyRefusingNothing(t, pool, endingEngineAt(3*time.Minute, &ended), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead, Sender: "legion-implementer[bot]"})
	wantMergeEnd(t, ended)
	wantTakeMergeOwed(t, pool, "")
}

func TestTakeHoldOfAnOwedMergeForwardEndsWhenAMoveBackIntoImplementingClearsIt(t *testing.T) {
	t.Parallel()
	pool := testerHeldWhileTheImplementerMerges(t)
	var ended []string
	applyRefusingNothing(t, pool, endingEngineAt(2*time.Minute, &ended), intake.BackwardMove{Issue: entryIssue, Requester: claim.RoleTester,
		To: phase.Implementing, Reason: "the test shows the work is not done"})
	if mf := recordedPR(t, pool, entryIssue).MergeForward; issuePhase(t, pool) != phase.Implementing || mf != nil {
		t.Fatalf("the move did not clear the old ask in implementing: %+v", mf)
	}
	wantMergeEnd(t, ended)
	wantTakeMergeOwed(t, pool, "")
}

func TestTakeHoldOfAnOwedMergeForwardEndsWhenAWriteWithdrawsIt(t *testing.T) {
	t.Parallel()
	pool := testerHeldWhileTheImplementerMerges(t)
	var ended []string
	e := endingEngineAt(2*time.Minute, &ended)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := e.store.PullRequest(ctx, tx, entryIssue)
		if err != nil || pr == nil || pr.MergeForward == nil {
			t.Fatalf("read the ask to withdraw: %+v, %v", pr, err)
		}
		pr.MergeForward.Withdrawn = true
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return err
		}
		if len(ended) != 0 {
			t.Errorf("the hold end was reported before commit: %v", ended)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wantMergeEnd(t, ended)
	wantTakeMergeOwed(t, pool, "")
}

func TestTakeHoldOfTheAskOfImplementingEndsWhenAMoveLeavesItOwedToNobody(t *testing.T) {
	t.Parallel()
	pool := plannedConflictIssue(t, phase.Implementing, settledGreen("lint"), "implementer")
	confirmsConflict(t, pool, &record.BaseRules{Unread: "HTTP 502"})
	wantTakeMergeOwed(t, pool, claim.RoleImplementer)
	var ended []string
	applyRefusingNothing(t, pool, endingEngineAt(2*time.Minute, &ended), intake.HandoffComplete{Generation: 1, Issue: entryIssue,
		Role: claim.RoleImplementer, Claim: "implement-claim", Summary: "implemented", Commit: conflictHead, HandoffRecord: "implement-1", HandoffVersion: 1})
	if mf := recordedPR(t, pool, entryIssue).MergeForward; issuePhase(t, pool) != phase.Retro || mf == nil || mf.Phase != phase.Implementing || mf.Landed != "" {
		t.Fatalf("the move did not leave an unowed ask of implementing in retro: %+v", mf)
	}
	wantMergeEnd(t, ended)
	wantTakeMergeOwed(t, pool, "")
}

func TestTakeHoldReadsTheRecordsAskAsOwedOnlyWhereTheMergeIsOwed(t *testing.T) {
	t.Parallel()
	implementer := record.MergeForward{Head: conflictHead, Base: "main", Role: claim.RoleImplementer, Phase: phase.Testing, Why: record.ConflictRequiresCurrent}
	merger := record.MergeForward{Head: conflictHead, Base: "main", Role: claim.RoleMerger, Phase: phase.Merging, Why: record.ConflictMergeNext}
	legacy, landed, withdrawn, old := implementer, implementer, implementer, implementer
	legacy.Role, landed.Landed, withdrawn.Withdrawn, old.Head = "", forwardHead, true, forwardHead
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		ask    *record.MergeForward
		closed bool
		want   claim.Role
	}{
		{"implementer", phase.Testing, &implementer, false, claim.RoleImplementer},
		{"legacy implementer", phase.Testing, &legacy, false, claim.RoleImplementer},
		{"implementer in a later phase", phase.Merging, &implementer, false, claim.RoleImplementer},
		{"merger", phase.Merging, &merger, false, claim.RoleMerger},
		{"merger outside merging", phase.Testing, &merger, false, ""},
		{"landed", phase.Testing, &landed, false, ""},
		{"withdrawn", phase.Testing, &withdrawn, false, ""},
		{"another head", phase.Testing, &old, false, ""},
		{"no ask", phase.Testing, nil, false, ""},
		{"closed pull request", phase.Testing, &implementer, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := settledGreen("lint")
			pr.MergeForward = tc.ask
			pool := seedConflictIssue(t, tc.at, PhaseStatus(tc.at), pr)
			if tc.closed {
				applyRefusingNothing(t, pool, readsAfter(time.Minute), closedAt(conflictHead, firstConflictRead.Add(time.Minute)))
			}
			wantTakeMergeOwed(t, pool, tc.want)
		})
	}
	t.Run("missing issue or pull request", func(t *testing.T) {
		pool := migratedPool(t)
		wantTakeMergeOwed(t, pool, "")
		standsIn(t, pool, phase.Testing, "testing")
		wantTakeMergeOwed(t, pool, "")
	})
}

func TestTakeHoldOfAnOwedMergeForwardEndsAtAReopenAtAHeadPushedWhileClosed(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	wantTakeMergeOwed(t, pool, claim.RoleMerger)
	// The close is already recorded when the daemon learns the new head on reopen.
	applyRefusingNothing(t, pool, readsAfter(10*time.Minute), closedAt(conflictHead, firstConflictRead.Add(10*time.Minute)))
	wantTakeMergeOwed(t, pool, "")
	var ended []string
	applyRefusingNothing(t, pool, endingEngineAt(20*time.Minute, &ended), reopensAt(forwardHead, 20*time.Minute))
	if mf := recordedPR(t, pool, entryIssue).MergeForward; mf == nil || mf.Head != conflictHead || mf.Landed != forwardHead {
		t.Fatalf("the reopen did not record the landing: %+v", mf)
	}
	wantMergeEnd(t, ended)
	wantTakeMergeOwed(t, pool, "")
}

func TestTakeHoldOfAnOwedMergeForwardIsKeptByASameHeadReopen(t *testing.T) {
	t.Parallel()
	pool := testerHeldWhileTheImplementerMerges(t)
	asksDelivered(t, pool, 1)
	var ended []string
	applyRefusingNothing(t, pool, endingEngineAt(10*time.Minute, &ended), closedAt(conflictHead, firstConflictRead.Add(10*time.Minute)))
	wantMergeEnd(t, ended)
	wantTakeMergeOwed(t, pool, "")
	applyRefusingNothing(t, pool, endingEngineAt(20*time.Minute, &ended), reopensAt(conflictHead, 20*time.Minute))
	wantMergeEnd(t, ended)
	wantTakeMergeOwed(t, pool, claim.RoleImplementer)
}
