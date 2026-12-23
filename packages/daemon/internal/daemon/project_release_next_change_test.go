package daemon

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// verifyingRoot is LEGION-208 as its merge leaves it: a root that waits in verifying at
// generation 1, its status testing.
func verifyingRoot() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: "testing", Rank: "U"}
}

// The daemon's boot writes no start for a claim the project release stopped that a queued start
// already covers (workflow's startReleaseStopped), so the claim's one start may be a start of the
// issue's generation: the boot's own start of a claim that works no step of the issue
// (record.ReleaseStoppedStart), or, on an issue in verifying, the start of the open look of its
// production check. A next change of the issue (workflow.Engine.StartNextChange) can come before
// that start runs: it raises the issue's generation and closes the check as not run. The outbox's
// generation fence then ends the boot's start, and its look fence ends the look's start. Either
// start still starts the claim, on the session it kept and with no task, where the boot would
// start it: the issue is in the workflow and its tree runs (releaseStoppedInRun). The same start of
// a claim whose session the daemon ended, and of a claim of a tree that does not run, finishes
// without acting, and the claim stays as it was.
//
// The negative control is each fence finishing every start it ends: the claim stays queued with
// the release's mark, and every delivery for it waits for a start that never comes
// (bootStartComing).
func TestAStartANextChangeEndsStillStartsTheClaimTheProjectReleaseStopped(t *testing.T) {
	t.Parallel()
	for _, fence := range []struct {
		name string
		// start writes the tester's one start on root, which waits in verifying.
		start func(t *testing.T, rig *releaseDeliveryRig, root record.Issue)
	}{
		{name: "the generation fence, the boot's start", start: func(t *testing.T, rig *releaseDeliveryRig, root record.Issue) {
			rig.enqueue(t, record.ReleaseStoppedStart(root.Tree, claim.RoleTester, "", root.Generation))
		}},
		{name: "the look fence, the start of the check's open look", start: func(t *testing.T, rig *releaseDeliveryRig, root record.Issue) {
			check := openCheck(root, "a1b2c3d4")
			check.Role = claim.RoleTester
			putProductionCheck(t, rig.pool, rig.records, check)
			look := supervise.CheckLook{Look: 1, OpenedAt: check.OpenedAt}
			if why := record.WhyLookDoesNotHold(&root, &check, claim.RoleTester, look, checkLookID); why != "" {
				t.Fatalf("the premise: before the next change the look of %s does not hold: %s", root.Key, why)
			}
			rig.enqueue(t, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleTester, Generation: root.Generation,
				CheckLook: look.Look, CheckOpenedAt: look.OpenedAt, LookID: checkLookID, Task: "Production check of " + root.Key})
		}},
	} {
		for _, tc := range []struct {
			name string
			// marked is whether the claim holds the project release's mark (ProjectReleaseStopped):
			// without it the claim is queued as any claim whose session the daemon ended.
			marked  bool
			runs    bool
			started bool
		}{
			{"a claim the project release stopped", true, true, true},
			{"a claim whose session the daemon ended", false, true, false},
			{"a claim the project release stopped in a tree that does not run", true, false, false},
		} {
			t.Run(fence.name+": "+tc.name, func(t *testing.T) {
				ctx := context.Background()
				stored := stoppedByRelease(t, claim.RoleTester)
				stored.ProjectReleaseStopped = tc.marked
				rig := newReleaseDeliveryRig(t, stored)
				root := verifyingRoot()
				putOutboxIssue(t, rig.pool, rig.records, root)
				if tc.runs {
					openTree(t, rig.pool, root.Project, root.Tree)
				}
				machine := rig.supervise(t, stored)
				rig.sup.deps.Conns.(*fake.Conns).Register(stored.Token, fake.NewConn())
				fence.start(t, rig, root)

				engine := workflow.New(rig.records, workflow.Config{Project: root.Project, Repositories: testRepositories,
					Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
				if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := engine.StartNextChange(ctx, tx, root, nil, workflow.ChangeInPlace(root))
					return err
				}); err != nil {
					t.Fatalf("the next change of %s: %v", root.Key, err)
				}
				// The rows the next change queued beside the start are not this test's: the outbox
				// below runs the tester's one start alone.
				if _, err := rig.pool.Exec(ctx, `delete from outbox where not (kind = 'supervise' and payload->>'op' = 'start')`); err != nil {
					t.Fatalf("deliver the rows of the next change: %v", err)
				}
				if changed := readIssue(t, rig.pool, root.Key); changed == nil || changed.Generation != 2 || changed.Phase != phase.Admitted {
					t.Fatalf("the premise: %s after its next change is %+v, want it at admitted on generation 2", root.Key, changed)
				}
				if starts := startRequestsOf(t, rig.pool, root.Key); len(starts) != 1 || starts[0].Generation != root.Generation {
					t.Fatalf("the premise: the starts of %s after its next change are %+v, want the tester's one start of generation %d alone",
						root.Key, starts, root.Generation)
				}

				rig.run(t)
				if left := outboxRows(t, rig.pool); left != 0 {
					t.Fatalf("outbox rows left = %d, want the start finished", left)
				}
				held := machine.Claim()
				if !tc.started {
					if held.State != supervise.StateQueued || held.ProjectReleaseStopped != tc.marked {
						t.Fatalf("the tester is %s (release mark %t), want it left queued with the mark %t: the fence finishes this start",
							held.State, held.ProjectReleaseStopped, tc.marked)
					}
					return
				}
				if held.State != supervise.StateLaunching {
					t.Fatalf("the tester is %s, want it started and launching: the start the next change ended was its one start",
						held.State)
				}
				if held.Pending != nil {
					t.Fatalf("the started tester holds the task %q, want none: the start put in place of a start the next change ended carries no task",
						held.Pending.Task)
				}
			})
		}
	}
}

// The start a fence puts in place of a start of a claim the project release stopped serves the run
// a start of the claim's role serves when the fence runs (record.Issue.GenerationOf), whatever the
// generation of the row it replaces: the issue's own generation for a tester after the issue's next
// change, and the tree's run for a root's architect, which the root's next change leaves.
//
// The negative control is that start written at the generation of the row it replaces: the
// tester's at the generation before the next change, and the architect's at the root's own.
func TestTheStartPutInPlaceOfAStoppedClaimsStartServesItsRolesRunNow(t *testing.T) {
	t.Parallel()
	root := verifyingRoot()
	root.Phase, root.Status, root.DispatchStatus, root.Generation, root.TreeGeneration = phase.Admitted, "todo", "todo", 2, 1
	for _, tc := range []struct {
		name      string
		role      claim.Role
		row, want uint64
	}{
		{"a tester's start of the generation before the next change", claim.RoleTester, 1, 2},
		{"a root's architect's start of the root's own generation", claim.RoleArchitect, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := stoppedByRelease(t, tc.role)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			if _, _, err := createPinnedForTest(t, sup, context.Background(), stored, ""); err != nil {
				t.Fatalf("supervise the %s: %v", tc.role, err)
			}
			runner := &outbox{supervisor: sup, log: quietLogger()}
			row := record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: tc.role, Generation: tc.row, RuleResume: true}
			started, run := runner.releaseStoppedStart(stored.Token, row, root, "serves an earlier generation")
			if want := record.ReleaseStoppedStart(root.Tree, tc.role, "", tc.want); !run || !reflect.DeepEqual(started, want) {
				t.Fatalf("the start put in place of %+v = %+v, %t; want %+v, true", row, started, run, want)
			}
		})
	}
}
