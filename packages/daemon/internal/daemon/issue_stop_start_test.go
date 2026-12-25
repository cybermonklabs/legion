package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAHeldStartOfAClaimTakesNoWorkRightAfterAStop(t *testing.T) {
	t.Parallel()
	const parent = "LEGION-5"
	for _, tc := range []struct {
		name string
		stop *intake.DispatchIssue
	}{
		{"the parent moved to the backlog by a person", &intake.DispatchIssue{Key: parent, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "backlog", Title: parent, Parent: doorRoot, Rank: "T", HandedOver: true, PersonActor: "smoke"}},
		{"the parent's legion label removed by a person", &intake.DispatchIssue{Key: parent, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "in_progress", Title: parent, Parent: doorRoot, Rank: "T", PersonActor: "smoke"}},
		{"control: nothing stopped", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newChildArchitectRig(t)
			above := rig.member(parent, doorRoot, phase.Implementing, "in_progress", "T")
			above.HandedOver = true
			rig.put(above)
			holdSlot(t, rig.pool, parent)
			if _, _, err := createPinnedForTest(t, rig.sup, rig.ctx, supervise.Claim{Token: mustClaimToken(t, parent, claim.RoleArchitect), Project: "legion",
				Tree: doorRoot, Issue: parent, Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1,
				State: supervise.StateWorking, Session: "ses-parent-architect", SessionFile: doorSessionFile("ses-parent-architect")}, ""); err != nil {
				t.Fatalf("create the architect of %s: %v", parent, err)
			}
			token := mustClaimToken(t, doorChild, claim.RoleArchitect)
			rig.personMoves("child-todo", dispatch.Issue{Key: doorChild, Status: "todo", Title: doorChild, Parent: new(parent), Rank: "V",
				ResolvedRepo: "acme/widgets", LastSeq: 2})
			rig.drain()
			rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
			held, err := record.NewOutboxRow(doorChild, record.SuperviseRequest{Op: "start", Tree: doorRoot, Role: claim.RoleArchitect,
				Generation: 1, Task: "Continue the design."}, time.Now())
			if err != nil {
				t.Fatalf("build the held start: %v", err)
			}
			if tc.stop != nil {
				rig.apply("parent-stop", *tc.stop)
				rig.drain()
				if child := readIssue(t, rig.pool, doorChild); record.InWorkflow(*child) {
					t.Fatalf("premise: %s beneath the stopped %s stands at %s, in the workflow", doorChild, parent, child.Phase)
				}
			}
			called := len(rig.rt.Calls())
			if err := rig.runner.execute(rig.ctx, held); err != nil {
				t.Fatalf("the held start = %v, want it run or finished", err)
			}
			got := rig.machine(doorChild, claim.RoleArchitect).Claim()
			launches := launchesSince(rig.rt, token, called)
			took := got.Pending != nil && strings.Contains(got.Pending.Task, "Continue the design.")
			if tc.stop == nil {
				if !took && len(launches) == 0 {
					t.Fatalf("control: the held start with nothing stopped gave the claim no task and no launch, so this test cannot see work taken")
				}
				return
			}
			if took || len(launches) != 0 {
				t.Fatalf("the start held from before the stop of %s took work after it: task taken %t, launches %+v", parent, took, launches)
			}
		})
	}
}
