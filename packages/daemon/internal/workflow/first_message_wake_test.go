package workflow

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAFirstKeptMessageStartsTheAbsentFutureRoleWithoutWork(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(role), func(t *testing.T) {
			rig := newWakeRig(t)
			seedTasks(t, rig.pool, "LEGION-208", wakeIssueGeneration, planTask{
				id: "a", steps: []string{"implementer", "tester", "reviewer"},
				agents: []claim.Agent{"implementer", "tester", "reviewer"},
				state:  record.TaskRunning, place: stepPlace(1),
			})
			token := wakeToken(t, role)
			var fact intake.ListenerWake
			wire := fmt.Appendf(nil, `{"Kind":"role_message","Role":%q,"Report":"first-message","Kept":true}`, token)
			if err := json.Unmarshal(wire, &fact); err != nil {
				t.Fatalf("read the wake report: %v", err)
			}
			fact.At = wakeAt
			// The same report replay must not queue a second process.
			rig.apply("first-message", fact)
			rig.apply("first-message-replayed", fact)
			starts := wakeStarts(t, rig.pool)
			if len(starts) != 1 || starts[0].Role != role || starts[0].Task != "" {
				t.Fatalf("start rows = %+v, want one taskless start of %s", starts, role)
			}
		})
	}
}

func TestAFirstMessageWakeStartsOnlyAKeptAssignedLiveRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		steps      []string
		agents     []claim.Agent
		kept       bool
		state      record.TaskState
		wantStarts int
	}{
		{name: "kept and assigned", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, kept: true, state: record.TaskRunning, wantStarts: 1},
		{name: "unkept", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, state: record.TaskRunning},
		{name: "role not in task", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, kept: true, state: record.TaskRunning},
		{name: "task stopped", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, kept: true, state: record.TaskStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			seedTasks(t, rig.pool, "LEGION-208", wakeIssueGeneration, planTask{
				id: "a", steps: tc.steps, agents: tc.agents, state: tc.state, place: stepPlace(1),
			})
			token := wakeToken(t, claim.RoleTester)
			var fact intake.ListenerWake
			wire := fmt.Appendf(nil, `{"Kind":"role_message","Role":%q,"Report":"first-message","Kept":%t}`, token, tc.kept)
			if err := json.Unmarshal(wire, &fact); err != nil {
				t.Fatalf("read the wake report: %v", err)
			}
			fact.At = wakeAt
			rig.apply("first-message", fact)
			if starts := wakeStarts(t, rig.pool); len(starts) != tc.wantStarts {
				t.Fatalf("start rows = %+v, want %d", starts, tc.wantStarts)
			}
		})
	}
}
