package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A default task's tester can complete its phase while a child is open, but its next start waits.
func TestAnOpenChildHoldsTheTestersNextStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := New(record.NewStore(), Config{
		Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour,
		ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		Clock: func() time.Time { return cwAt },
	}, nil, testCore)
	const key, child, number = "LEGION-600", "LEGION-900", 600
	cwSeedParent(t, pool, key, phase.Testing, number)
	seedMirrorChild(t, pool, child, "todo", key)

	cwTransition(t, pool, engine, key, TriggerTesterPassed, phase.Reviewing,
		record.PhaseRow{Issue: key, Role: claim.RoleTester, Summary: "the checks passed", Verdict: "pass"}, "")

	got := storedIssue(t, pool, key)
	if got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Start != phase.Reviewing {
		t.Fatalf("%s = phase %s, held start %+v; want awaiting_children holding reviewing, since %s is open",
			key, got.Phase, got.ChildrenWait, child)
	}
	if starts := roleStartsOf(t, pool, key, claim.RoleReviewer); len(starts) != 0 {
		t.Fatalf("reviewer starts of %s = %+v, want none while its child is open", key, starts)
	}
	if told := noticesOfKind(t, pool, key, AwaitingChildrenNoticeKind); len(told) != 1 {
		t.Fatalf("awaiting-children notices of %s = %+v, want one", key, told)
	}
}
