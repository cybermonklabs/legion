package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestAFactJudgesHeldChildrenWithAsManyStatementsWhateverNumberOfTreesHoldOne(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, trees int) int64 {
		t.Helper()
		pool := migratedPool(t)
		for i := range trees {
			root := fmt.Sprintf("LEGION-%d", 200+2*i)
			child := fmt.Sprintf("LEGION-%d", 201+2*i)
			seedWaiting(t, pool, root, fmt.Sprintf("A%04d", i))
			seedMirror(t, pool, root, "todo", "LEGION-UNFINISHED")
			putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Title: child, Tree: root, Parent: &root, Phase: phase.Admitted, Generation: 1,
				Status: "todo", Rank: fmt.Sprintf("B%04d", i), LastDispatchSeq: 1})
			seedMirror(t, pool, child, "todo")
		}
		counter := &statementCounter{}
		counted := countedPool(t, pool, counter)
		admission := newAdmission(t, 2*trees+2, slog.New(slog.NewTextHandler(io.Discard, nil)))
		handlers := []intake.Handler{blockers.NewMirror(record.NewStore(), testProject), admission.engine, admission}
		fact := intake.DispatchArtifact{Key: fmt.Sprintf("LEGION-%d", 200), ArtifactID: "spec", Kind: intake.DispatchArtifactVersion, Version: 2}
		if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(counted), "dispatch", "a document version", fact, handlers...); err != nil {
			t.Fatalf("apply a fact with %d trees holding a child: %v", trees, err)
		}
		settleOwedPasses(t, counted, admission)
		sent := counter.sent.Load()
		if sent == 0 {
			t.Fatalf("apply a fact with %d trees holding a child: the counting pool saw no statement", trees)
		}
		t.Logf("a fact with %d trees holding a child sent %d statements", trees, sent)
		if child := issue(t, pool, "LEGION-201"); child.Phase != phase.Admitted {
			t.Fatalf("the held child = %s, want it still admitted: its tree's root waits behind its blocker", child.Phase)
		}
		assertSlots(t, pool, nil)
		return sent
	}

	const many = 20
	few, lots := run(t, 1), run(t, many)
	if lots != few {
		t.Errorf("a fact sent %d statements with %d trees holding a child, %d with 1; want as many", lots, many, few)
	}
}
