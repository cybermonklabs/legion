package admit

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// grantTakeKey marks the context of the approval whose takes the test records.
type grantTakeKey struct{}

// An approval of the reviewed head moves its issue out of reviewing, which binds the issue's slot
// past the review under the daemon's rule (record.SlotRule.BindsPastReview), and admission restores
// the slot the issue gave back in the same fact (SettleFact, readPass, restoreOwedSlots): a grant
// whose reads cross the project (record's LiveIssues, Slots and the line's facts, each a project
// read). treelock.ForApproval begins such an approval exclusive, and its read under the key ends a
// stale shared attempt; behind both, those reads' ProjectRead guards refuse a grant reached under a
// tree scope. This test reaches one: a scope seam (intake.UseScopeOverride) runs the approval on
// its issue's tree with neither read, so the approval moves the issue out of reviewing under the
// tree's key alone, and admission's grant reads the project under that shared scope. The guard
// answers ErrNeedsExclusive, the approval runs again exclusive (one "needs exclusive" fallback),
// and the slot is restored: its takes are the tree's key, then the exclusive barrier. With
// LiveIssues's guard removed, Slots's guard refuses the same grant (a stack probe of the run).
// Control: ProjectRead answering nil under a tree scope: the grant writes the slot under the tree's
// key, the write fence refuses it, and the test fails on its fallback, "fence" in place of "needs
// exclusive".
func TestAnOwedSlotGrantReachedUnderATreeScopeRunsAgainExclusive(t *testing.T) {
	// Not parallel: treelock.UseHooks and intake.UseScopeOverride are the process's.
	pool := migratedPool(t)
	const reviewed, holder = "ACME-77", "ACME-78"
	acmeRoot(t, pool, reviewed, phase.Reviewing, "needs_review", "a", nil, nil)
	approvedGate(t, pool, reviewed)
	pwPullRequest(t, pool, reviewed, record.PullRequestOpen)
	spSeedPhase(t, pool, record.PhaseRow{Issue: reviewed, Role: claim.RoleReviewer, Claim: "reviewer",
		Summary: pwReviewSummary, HandoffCommit: "head-42", HandoffRecord: "review-1", HandoffVersion: 1,
		CompletedAt: fixedNow.Add(-time.Hour), Entry: 1, EntryRaisedAt: fixedNow.Add(-2 * time.Hour)})
	// An earlier release for a wait, and another issue filling the cap: only the owed-slot grant
	// can give the reviewed issue its slot back.
	takeSlot(t, pool, reviewed)
	releaseForWaitAt(t, pool, reviewed, fixedNow.Add(-time.Minute))
	acmeRoot(t, pool, holder, phase.Implementing, "in_progress", "b", nil, nil)
	takeSlot(t, pool, holder)
	admission := ruledAdmission(t, 1, record.MainRule, silent())
	seedFixtureRank(t, pool, admission)
	// The fallback below must come from restoring the slot, not a first-use scan of the
	// composed core's spent points.
	if _, err := pool.Exec(t.Context(), `insert into core_obligation_tables (core, project, state)
		values ('workflow', $1, '{"Table":{}}') on conflict do nothing`, acmeProject); err != nil {
		t.Fatalf("seed the initialized workflow core: %v", err)
	}

	review := pwReview("APPROVED", "the change is right")
	review.ID = 9077
	t.Cleanup(intake.UseScopeOverride(func(fact intake.Fact) (treelock.Scope, bool) {
		if r, ok := fact.(intake.PullRequestReview); ok && r.ID == review.ID {
			return treelock.ForTrees(reviewed), true
		}
		return treelock.Scope{}, false
	}))
	var mu sync.Mutex
	var takes []string
	t.Cleanup(treelock.UseHooks(treelock.Hooks{AfterTake: func(ctx context.Context, scope treelock.Scope, roots []string) error {
		if ctx.Value(grantTakeKey{}) != nil {
			mu.Lock()
			defer mu.Unlock()
			if scope.Kind == treelock.KindExclusive {
				takes = append(takes, "exclusive")
			} else {
				takes = append(takes, "trees "+strings.Join(roots, ","))
			}
		}
		return nil
	}}))
	// treelock.NoteFallback logs each fallback's reason on the default logger.
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	ctx := context.WithValue(context.Background(), grantTakeKey{}, true)
	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", "review-approved", review,
		Handlers(record.NewStore(), acmeProject, admission.engine, admission)...)
	slog.SetDefault(previous)
	var reasons []string
	for line := range bytes.Lines(logs.Bytes()) {
		var entry struct{ Msg, Reason string }
		if json.Unmarshal(line, &entry) == nil && entry.Msg == "tree lock: retrying transaction" {
			reasons = append(reasons, entry.Reason)
		}
	}
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the approval = %+v, %v", result.Refusal, err)
	}
	if got := issue(t, pool, reviewed); got.Phase != phase.Accepting || got.LiveSlotBinding() == nil {
		t.Fatalf("premise: %s after the approval = %s with binding %v, want accepting with a live binding", reviewed, got.Phase, got.LiveSlotBinding())
	}
	if got := slotWord(t, pool, reviewed); got != reviewed+" holds a slot" {
		t.Fatalf("premise: after the approval %q, want the owed slot restored", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"trees " + reviewed, "exclusive"}; !slices.Equal(takes, want) || !slices.Equal(reasons, []string{"needs exclusive"}) {
		t.Fatalf("the approval took %v and fell back for %q, want %v and one \"needs exclusive\" fallback: its grant read the project "+
			"under the tree's key, which the reads' ProjectRead refuses", takes, reasons, want)
	}
}
