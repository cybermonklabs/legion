package daemon

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func verifyingRoot() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: "testing", Rank: "U"}
}

func TestAnEarlierStartStillStartsTheClaimTheProjectReleaseStopped(t *testing.T) {
	t.Parallel()
	for _, fence := range []struct {
		name  string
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
				t.Fatalf("the premise: the look of %s does not hold in generation %d: %s", root.Key, root.Generation, why)
			}
			rig.enqueue(t, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleTester, Generation: root.Generation,
				CheckLook: look.Look, CheckOpenedAt: look.OpenedAt, LookID: checkLookID, Task: "Production check of " + root.Key})
		}},
	} {
		for _, tc := range []struct {
			name    string
			marked  bool
			runs    bool
			started bool
		}{
			{"a claim the project release stopped", true, true, true},
			{"a claim whose session the daemon ended", false, true, false},
			{"a claim the project release stopped in a tree that does not run", true, false, false},
		} {
			t.Run(fence.name+": "+tc.name, func(t *testing.T) {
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

				root.Phase, root.Status, root.DispatchStatus, root.Generation = phase.Admitted, "todo", "todo", 2
				putOutboxIssue(t, rig.pool, rig.records, root)
				if starts := startRequestsOf(t, rig.pool, root.Key); len(starts) != 1 || starts[0].Generation != 1 {
					t.Fatalf("the premise: the starts of %s after it advanced a generation are %+v, want the tester's one start of generation 1",
						root.Key, starts)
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
					t.Fatalf("the tester is %s, want its queued replacement start to launch it", held.State)
				}
				if held.Pending != nil {
					t.Fatalf("the started tester holds the task %q, want the replacement start to carry no task", held.Pending.Task)
				}
			})
		}
	}
}

func TestTheStartPutInPlaceOfAStoppedClaimsStartServesItsRolesRunNow(t *testing.T) {
	t.Parallel()
	root := verifyingRoot()
	root.Phase, root.Status, root.DispatchStatus, root.Generation, root.TreeGeneration = phase.Admitted, "todo", "todo", 2, 1
	for _, tc := range []struct {
		name      string
		role      claim.Role
		row, want uint64
		release   uint64 // the stopped generation a root architect's bare restart binds
	}{
		{"a tester's start of an earlier issue generation", claim.RoleTester, 1, 2, 0},
		{"a root's architect's start of the root's own generation", claim.RoleArchitect, 2, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := stoppedByRelease(t, tc.role)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			if _, _, err := createPinnedForTest(t, sup, context.Background(), stored); err != nil {
				t.Fatalf("supervise the %s: %v", tc.role, err)
			}
			runner := &outbox{supervisor: sup, log: quietLogger()}
			row := record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: tc.role, Generation: tc.row, RuleResume: true}
			started, run := runner.releaseStoppedStart(stored.Token, row, root, "serves an earlier generation")
			want := record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: tc.role, Generation: tc.want, RuleResume: true,
				ReleaseGeneration: tc.release}
			if !run || !reflect.DeepEqual(started, want) {
				t.Fatalf("the start put in place of %+v = %+v, %t; want %+v, true", row, started, run, want)
			}
			if tc.role == claim.RoleArchitect && started.ReleaseGeneration != stored.Generation {
				t.Fatalf("the start put in place of the root architect's start binds generation %d, want the stopped process's %d",
					started.ReleaseGeneration, stored.Generation)
			}
		})
	}
}
