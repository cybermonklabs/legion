package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The controller's todo reaches a labelled child whose next change runs in implementing, through
// the workflow and then admission, as the daemon applies a Dispatch event. Under a live tree the
// workflow keeps that change: the child keeps its generation, its change markers and its tree,
// takes the observation and is set back to in_progress, and admission stops at the sequence fence
// the kept observation wrote. Under a tree whose root closed and lingers, the workflow writes
// nothing, so admission's orphan door still takes the child as a root of its own
// (readmitOrphan), as before: it carries its run's phase and takes the slot the closed root
// released. A kept observation there would have stopped admission as outdated and stranded the
// child in a tree that runs nothing.
func TestATodoOnARunningNextChangeIsKeptInALiveTreeAndIsAnOrphanOfALingeringOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		lingering bool
	}{
		{name: "live tree"},
		{name: "lingering tree", lingering: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil)
			const root, child, artifact = "LEGION-1", "LEGION-2", "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26"
			approved := 1
			seedSlotted(t, pool, root, "A")
			parent := root
			inTx(t, pool, func(tx pgx.Tx) {
				records, ctx := record.NewStore(), context.Background()
				rootIssue, err := records.Issue(ctx, tx, root)
				if err != nil {
					t.Fatalf("read root: %v", err)
				}
				rootIssue.Phase = phase.Implementing
				if tc.lingering {
					until := fixedNow.Add(time.Hour)
					rootIssue.Phase, rootIssue.Status, rootIssue.LingerUntil = phase.Done, "done", &until
					if err := records.ReleaseSlot(ctx, tx, root); err != nil {
						t.Fatalf("release root slot: %v", err)
					}
				}
				for _, put := range []error{
					records.PutIssue(ctx, tx, *rootIssue),
					records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: artifact, LatestVersion: 1, ApprovedVersion: &approved}),
					records.PutIssue(ctx, tx, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
						Project: testProject, Title: "child", Parent: &parent, Phase: phase.Implementing, Generation: 2, NextChange: 2, NextChanges: 1,
						Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 2, HandedOver: true}),
				} {
					if put != nil {
						t.Fatalf("seed: %v", put)
					}
				}
			})

			apply(t, pool, admission, "controller-todo", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
				Status: "todo", Title: "child", Parent: root, Rank: "B", HandedOver: handed, DaemonActor: true, StatusMove: true,
				Requester: claim.RoleController}, engine)
			got := issue(t, pool, child)
			reasserts := 0
			for _, effect := range effects(t, pool) {
				if write, ok := effect.payload.(record.StatusWrite); ok && effect.issue == child && write.Kind == record.ReassertStatusRow {
					reasserts++
				}
			}
			if !tc.lingering {
				if got.Tree != root || got.Generation != 2 || got.NextChange != 2 || got.NextChanges != 1 || got.Phase != phase.Implementing ||
					got.Status != "in_progress" || got.DispatchStatus != "todo" || got.LastDispatchSeq != 3 || reasserts != 1 {
					t.Fatalf("the child under its live tree = %#v with %d re-assertions, want it in tree %s at generation 2 on its first next change 2, "+
						"implementing at in_progress, Dispatch at todo at sequence 3, and one re-assertion", got, reasserts, root)
				}
				return
			}
			if got.Tree != child || got.Phase != phase.Implementing || reasserts != 0 {
				t.Fatalf("the child under its lingering tree = %#v with %d re-assertions, want admission's orphan door to make it a root of its own "+
					"that carries its run in implementing, with no re-assertion", got, reasserts)
			}
			assertSlots(t, pool, []record.Slot{{Issue: child, Index: 0, AdmittedAt: fixedNow}})
		})
	}
}
