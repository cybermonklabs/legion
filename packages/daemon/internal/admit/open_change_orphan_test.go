package admit

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
		listing   bool
	}{
		{name: "live tree"},
		{name: "lingering tree", lingering: true},
		{name: "listing recovery", listing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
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
					seedPut(ctx, tx, records, *rootIssue),
					records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: artifact, LatestVersion: 1, ApprovedVersion: &approved}),
					seedPut(ctx, tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
						Project: testProject, Title: "child", Parent: &parent, Phase: phase.Implementing, Generation: 2, NextChange: 2, NextChanges: 1,
						Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 2, HandedOver: true}),
				} {
					if put != nil {
						t.Fatalf("seed: %v", put)
					}
				}
				if tc.listing {
					for _, err := range []error{
						records.PutGate(ctx, tx, record.DesignGate{Issue: child, ArtifactID: artifact, LatestVersion: 1, ApprovedVersion: &approved}),
						replaceSeededPlan(ctx, tx, records, child, record.PlanVersion{Issue: child, Generation: 2, Version: 1, Source: record.PlanSourceOwner,
							ArtifactID: artifact, GivenBy: "seeded-owner", GivenAt: fixedNow},
							[]record.PlanTask{{Issue: child, Generation: 2, Task: "a", PlanVersion: 1, BlockText: "Fix the child.", State: record.TaskWaiting}},
							[]record.PlanStep{{Issue: child, Generation: 2, Task: "a", Position: 1, Role: "implementer", Type: planwords.TypeImplementation}}, phase.Implementing),
						records.PutReturnCounts(ctx, tx, child, 2, "a", record.ReturnCounts{Pass: 4}),
					} {
						if err != nil {
							t.Fatalf("seed the listing identity: %v", err)
						}
					}
					if _, err := recordtest.SeedEntry(ctx, tx, records, child, claim.RoleImplementer,
						record.RunEntry{Entry: 9, Task: "Continue the child's existing implementation."}, fixedNow); err != nil {
						t.Fatalf("seed the listing entry: %v", err)
					}
				}
			})

			identity := func() (*record.StoredPlan, map[record.DesignStep]record.DesignGate, []record.PhaseRow, []record.Run) {
				t.Helper()
				var stored *record.StoredPlan
				var gates map[record.DesignStep]record.DesignGate
				var phases []record.PhaseRow
				var runs []record.Run
				inTx(t, pool, func(tx pgx.Tx) {
					ctx, records := context.Background(), record.NewStore()
					var err error
					if stored, err = records.Plan(ctx, tx, child, 2); err != nil {
						t.Fatal(err)
					}
					if gates, err = records.GatesOf(ctx, tx, child); err != nil {
						t.Fatal(err)
					}
					if phases, err = records.Phases(ctx, tx, child); err != nil {
						t.Fatal(err)
					}
					if runs, err = records.OpenRuns(ctx, tx, []string{child}); err != nil {
						t.Fatal(err)
					}
				})
				return stored, gates, phases, runs
			}
			if tc.listing {
				beforePlan, beforeGates, beforePhases, beforeRuns := identity()
				if len(beforeRuns) != 1 || beforeRuns[0].Entry.Entry != 9 || beforeRuns[0].Entry.Task != "Continue the child's existing implementation." {
					t.Fatalf("the seeded runs of %s = %+v, want its implementer's open run with entry 9 and its task", child, beforeRuns)
				}
				// No stream is opened. The supplied caught-up position lets the listing
				// apply its strictly newer summary instead of deferring it to a consumer.
				reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{{Key: child, ResolvedRepo: "acme/widgets", LastSeq: 3,
					Status: "todo", Title: "child", Parent: &parent, Rank: "B", HandedOver: true}}, 1, 1, false)
				afterPlan, afterGates, afterPhases, afterRuns := identity()
				if got := issue(t, pool, child); got.Generation != 2 || got.NextChange != 2 ||
					!reflect.DeepEqual(afterPlan, beforePlan) || !reflect.DeepEqual(afterGates, beforeGates) || !reflect.DeepEqual(afterPhases, beforePhases) ||
					!reflect.DeepEqual(afterRuns, beforeRuns) {
					t.Fatalf("listing-recovery identity changed: issue %+v, plan %+v, gates %+v, phases %+v, runs %+v; want generation/change 2 and the original task, pass, gates and phase entry",
						got, afterPlan, afterGates, afterPhases, afterRuns)
				}
			} else {
				apply(t, pool, admission, "controller-todo", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
					Status: "todo", Title: "child", Parent: root, Rank: "B", HandedOver: handed, DaemonActor: true, StatusMoveSeq: 3,
					Requester: claim.RoleController}, engine)
			}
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
