package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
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
			t.Fatalf("the held child = %s, want it still admitted: its tree has no open gate", child.Phase)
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

func TestOneFactStartsTheChildOfTheTreeWhoseGateIsOpenAndLeavesTheOtherHeld(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	closed, open := "LEGION-300", "LEGION-400"
	closedChild, openChild := "LEGION-307", "LEGION-407"
	for _, tree := range []struct{ root, child string }{{closed, closedChild}, {open, openChild}} {
		root, child := tree.root, tree.child
		seedSlotted(t, pool, root, root)
		putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testProject, Title: child, Tree: root, Parent: &root, Phase: phase.Admitted, Generation: 1,
			Status: "todo", Rank: root + "-B", LastDispatchSeq: 1})
		seedMirror(t, pool, child, "todo")
	}
	approved := 2
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.PutGate(context.Background(), tx, record.DesignGate{Issue: open, ArtifactID: "spec-open", LatestVersion: 2, ApprovedVersion: &approved}); err != nil {
			t.Fatalf("put the open gate: %v", err)
		}
		if err := records.PutGate(context.Background(), tx, record.DesignGate{Issue: closed, ArtifactID: "spec-closed", LatestVersion: 3, ApprovedVersion: &approved}); err != nil {
			t.Fatalf("put the closed gate: %v", err)
		}
	})

	seedNoRankRoute(t, pool)
	admission := newAdmission(t, 4, slog.New(slog.NewTextHandler(io.Discard, nil)))
	fact := intake.DispatchArtifact{Key: open, ArtifactID: "spec-open", Kind: intake.DispatchArtifactVersion, Version: 2}
	ctx := context.WithValue(t.Context(), taskAdmissionReadKey{}, map[string]taskAdmissionRead{
		openChild:   {revision: 1, parent: open, facts: dispatch.WorkflowAdmission{Eligible: true}},
		closedChild: {revision: 1, parent: closed, facts: dispatch.WorkflowAdmission{Eligible: true}},
	})
	applyUnsettled(t, pool, "dispatch", "a document version", fact,
		blockers.NewMirror(record.NewStore(), testProject), admission.engine, admission)
	owed, paid, last := admission.OwedPasses()
	if owed <= paid {
		t.Fatal("the document write left no admission pass owed")
	}
	if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := admission.Apply(ctx, tx, intake.OwedPass{Since: last.Began})
		return err
	}); err != nil {
		t.Fatalf("apply the owed pass with one open and one closed tree: %v", err)
	}

	if started := issue(t, pool, openChild); started.Status != "in_progress" || !holdsSlot(t, pool, openChild) || architectStarts(t, pool, openChild) != 1 {
		t.Errorf("the child of the tree whose gate is open = %+v, want it active with its own slot and architect", started)
	}
	if held := issue(t, pool, closedChild); held.Status != "todo" || holdsSlot(t, pool, closedChild) || architectStarts(t, pool, closedChild) != 0 {
		t.Errorf("the child of the tree whose gate is closed = %+v, want it todo with no slot or architect", held)
	}
}
