package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAFinishedMemberAPersonPutBackToWorkIsHandedOverWhenTheTreeCloses(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	now := time.Date(2026, 11, 4, 4, 0, 0, 0, time.UTC)
	engine := New(record.NewStore(), Config{Project: "LEGION", Linger: time.Hour, ProductionCheckBound: 48 * time.Hour,
		Clock: func() time.Time { return now }}, nil, testCore)
	root, revived, finished := "LEGION-208", "LEGION-210", "LEGION-211"
	rootKey := root
	seedIssue(t, pool, record.Issue{Key: root, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: root, Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 7,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1})
	for _, member := range []struct{ key, status string }{
		{key: revived, status: "in_progress"},
		{key: finished, status: "done"},
	} {
		seedAt(t, pool, record.Issue{Key: member.key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: root, Parent: &rootKey, Project: "LEGION", Title: member.key, Phase: phase.Done, Generation: 7,
			Status: member.status, DispatchStatus: member.status, Rank: "V", LastDispatchSeq: 1}, phase.Done)
	}

	apply := applyFacts(t, pool, engine)
	apply("closed-by-hand", intake.DispatchIssue{Key: root, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.closed",
		Status: "done", Title: "root", Rank: "U"})
	recordTheStatusAMoveShows(t, pool, root, "done")

	apply("linger", intake.LingerExpired{Issue: root, Generation: 7})

	assertHandedOver(t, pool, revived, root, 7)
	if got := handoverFences(t, pool); len(got) != 1 || got[0] != revived {
		t.Fatalf("hand-over fences = %v, want %s's alone: a member Dispatch shows done stays with the tree that closed", got, revived)
	}
}
