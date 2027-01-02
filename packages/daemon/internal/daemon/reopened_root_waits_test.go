package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestAReopenedRootKeepsTheChildOfItsCancelledHandOver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		parked bool
	}{
		{name: "the root waits for its slot"},
		{name: "the root leaves the line for backlog", parked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newReopenedRoot(t, 1)
			f.cleanup()
			f.sweep()
			if got := f.api.uid(f.childSandbox); got != "sandbox-uid-child" {
				t.Fatalf("the child's Sandbox while its hand-over waits = %q, want it kept", got)
			}
			f.moveRoot("todo", 2)
			if live, err := f.st.TreeLive(f.ctx, "legion", f.rootKey); err != nil || live {
				t.Fatalf("the reopened root's tree is live = %t, %v; want it waiting for its slot", live, err)
			}
			if tc.parked {
				f.parkRoot()
			}
			f.sweep()
			if kept := f.api.uid(f.childSandbox) == "sandbox-uid-child" && f.api.disk(f.childSandbox); kept == tc.parked {
				t.Fatalf("the child's Sandbox after the sweep = %s (uid %q, disk %t), want it kept = %t",
					f.api.mode(f.childSandbox), f.api.uid(f.childSandbox), f.api.disk(f.childSandbox), !tc.parked)
			}
			if got := f.api.label(f.childSandbox, "legion.dev/tree"); !tc.parked && got != f.rootKey {
				t.Errorf("the child's Sandbox after the sweep is under tree %q, want %q", got, f.rootKey)
			}
		})
	}
}

func TestARootReopenedBeforeItsReservedCleanupRunsKeepsItsUnfinishedChild(t *testing.T) {
	t.Parallel()
	f := newReopenedRoot(t, 1)
	f.moveRoot("todo", 2)
	f.cleanup()
	f.sweep()
	if f.api.uid(f.childSandbox) != "sandbox-uid-child" || !f.api.disk(f.childSandbox) {
		t.Fatalf("the child's Sandbox after the cleanup = %s (uid %q, disk %t), want it kept",
			f.api.mode(f.childSandbox), f.api.uid(f.childSandbox), f.api.disk(f.childSandbox))
	}
}

type reopenedRoot struct {
	*carriedCleanup
	engine    *workflow.Engine
	admission *admit.Admission
}

func newReopenedRoot(t *testing.T, slots int) *reopenedRoot {
	t.Helper()
	f := newCarriedCleanup(t, false)
	child := f.child
	child.Tree, child.Generation, child.HandedOver, child.Status, child.DispatchStatus = f.rootKey, 1, false, "in_progress", "in_progress"
	other := record.Issue{Key: "LEGION-300", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-300", Title: "other",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Rank: "0", LastDispatchSeq: 1}
	for _, issue := range []record.Issue{child, other} {
		putOutboxIssue(t, f.pool, f.records, issue)
	}
	if _, err := f.st.OpenTreeLifecycle(f.ctx, "legion", other.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(f.ctx, f.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := f.records.PutSlot(ctx, tx, record.Slot{Issue: other.Key, Index: 0, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		return f.records.PutHandover(ctx, tx, record.Handover{Issue: f.childKey, Tree: f.rootKey, Generation: 1})
	}); err != nil {
		t.Fatal(err)
	}
	confirmOutboxNeverMerged(t, f.pool, f.rootKey)
	engine := workflow.New(f.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	return &reopenedRoot{carriedCleanup: f, engine: engine, admission: admit.New(f.records, engine, slots, "LEGION", quietLogger())}
}

func (f *reopenedRoot) moveRoot(status string, seq int64) {
	f.t.Helper()
	if _, err := intake.ApplyFact(f.ctx, f.pool, "dispatch", "root-"+status, intake.DispatchIssue{
		Key: f.rootKey, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status, StatusChanged: true, Title: "root", Rank: "A", HandedOver: true,
	}, f.engine, f.admission); err != nil {
		f.t.Fatalf("move the root to %s: %v", status, err)
	}
	if _, err := intake.ApplyFact(f.ctx, f.pool, "owed-pass", "after-root-"+status, intake.OwedPass{Since: time.Now()}, f.admission); err != nil {
		f.t.Fatalf("the admission pass after the root's move to %s: %v", status, err)
	}
}

func (f *reopenedRoot) cleanup() {
	f.t.Helper()
	if err := f.st.CleanupReservedTree(f.ctx, "legion", f.rootKey, f.lifecycle.Epoch, f.rt); err != nil {
		f.t.Fatalf("the root's cleanup: %v", err)
	}
}

func (f *reopenedRoot) sweep() {
	f.t.Helper()
	if err := f.newRuntime().ReconcileOrphans(f.ctx, nil, 0); err != nil {
		f.t.Fatal(err)
	}
}

func (f *reopenedRoot) parkRoot() {
	f.t.Helper()
	if err := store.Transact(f.ctx, f.pool, func(ctx context.Context, tx pgx.Tx) error {
		root, err := f.records.Issue(ctx, tx, f.rootKey)
		if err != nil {
			return err
		}
		root.Status, root.DispatchStatus = "backlog", "backlog"
		_, err = seedIssueAt(ctx, tx, f.records, *root, root.Phase)
		return err
	}); err != nil {
		f.t.Fatalf("park the root: %v", err)
	}
}
