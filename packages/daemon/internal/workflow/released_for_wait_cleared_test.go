package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAnIssueLeavingTheWorkflowCarriesNoReleasedForWaitMark(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 12, 7, 0, 0, 0, time.UTC)
	engine := New(record.NewStore(), Config{Project: "LEGION", Linger: time.Hour, ProductionCheckBound: 48 * time.Hour,
		Clock: func() time.Time { return now }}, nil, testCore)
	root, child := "LEGION-300", "LEGION-301"
	rootKey := root
	seedAt(t, pool, record.Issue{Key: root, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: root, Parent: &rootKey, Project: "LEGION", Title: "child", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1}, phase.Implementing)
	released := now.Add(-72 * time.Hour)
	if _, err := pool.Exec(ctx, "update issues set released_for_wait_at = $1 where key = $2", released, child); err != nil {
		t.Fatalf("mark %s released for its wait: %v", child, err)
	}

	applyFacts(t, pool, engine)("child-closed", intake.DispatchIssue{Key: child, ResolvedRepo: "sjawhar/legion", Seq: 2,
		Type: "issue.closed", Status: "done", Title: "child", Rank: "V", Parent: root})

	var left phase.Phase
	var mark *time.Time
	if err := pool.QueryRow(ctx, "select phase, released_for_wait_at from issues where key = $1", child).Scan(&left, &mark); err != nil {
		t.Fatalf("read %s: %v", child, err)
	}
	if left != phase.Done {
		t.Fatalf("%s left the workflow at phase %s, want %s: this test reads the leave that writes it", child, left, phase.Done)
	}
	if mark != nil {
		t.Errorf("%s left the workflow still marked released for a wait at %v, want no mark: nothing clears it after this, since admission reads the live issues alone", child, mark)
	}
}
