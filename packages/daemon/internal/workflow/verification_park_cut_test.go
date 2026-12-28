package workflow

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestAControllersParkOfAVerifyingIssueCutsTheTurnOfEachOfItsWorkers(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				token, err := claim.NewToken("legion", waitChild, role)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := rig.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
					state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ($1, 'legion', $2, $3, $4, 1, $5, '/sessions/park.jsonl', 'idle', 0, 0, 0, 0)`,
					string(token), waitRoot, waitChild, string(role), "ses-"+string(role)); err != nil {
					t.Fatalf("seed the %s claim of %s: %v", role, waitChild, err)
				}
			}
			rig.mergeChild()
			rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated", Status: status, Title: waitChild,
				Parent: waitRoot, Rank: "V", DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: 2})
			rig.stands(waitChild, phase.Verifying, status)
			var roles []string
			for _, stop := range superviseRowsOf(t, rig.pool, waitChild, "end_session") {
				if !stop.CutsTurn {
					t.Errorf("the controller's %s of %s ended %s's session without cutting its turn: %+v", status, waitChild, stop.Role, stop)
				}
				roles = append(roles, string(stop.Role))
			}
			slices.Sort(roles)
			if want := []string{"architect", "implementer", "merger", "planner", "reviewer", "tester"}; !slices.Equal(roles, want) {
				t.Fatalf("the controller's %s of %s in verifying ended the sessions of %v, want each of its workers' once: %v", status, waitChild, roles, want)
			}
		})
	}
}
