package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestTheIdleRigsDispatchFakeHoldsDispatchsTaskLaunchRules(t *testing.T) {
	t.Parallel()
	launch := func(number uint64, retired bool, binding string) dispatch.WorkflowLaunch {
		return dispatch.WorkflowLaunch{Number: number, Retired: retired, BindingID: binding}
	}
	t.Run("a bind", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			rows    []dispatch.WorkflowLaunch
			number  uint64
			refused string
		}{
			{name: "the first launch of an attempt stands", number: 1},
			{name: "a first launch numbered past one is refused", number: 2, refused: "not the attempt's first launch"},
			{name: "the same launch again stands", rows: []dispatch.WorkflowLaunch{launch(1, false, "b1")}, number: 1},
			{name: "the next launch while the one before it is unretired is refused",
				rows: []dispatch.WorkflowLaunch{launch(1, false, "b1")}, number: 2, refused: "while launch 1 is not retired"},
			{name: "the next launch after a retired one stands",
				rows: []dispatch.WorkflowLaunch{launch(1, true, "b1")}, number: 2},
			{name: "a launch that skips a number is refused",
				rows: []dispatch.WorkflowLaunch{launch(1, true, "b1")}, number: 3, refused: "not the number after the attempt's launch 1"},
			{name: "a launch older than the attempt's latest is refused",
				rows: []dispatch.WorkflowLaunch{launch(1, true, "b1"), launch(2, false, "b2")}, number: 1, refused: "older than the attempt's launch 2"},
			{name: "a retired launch bound again is refused",
				rows: []dispatch.WorkflowLaunch{launch(1, true, "b1")}, number: 1, refused: "launch 1 is retired"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				refused := taskFakeBindRefusal(tc.rows, tc.number)
				if tc.refused == "" && refused != "" || tc.refused != "" && !strings.Contains(refused, tc.refused) {
					t.Errorf("the fake refused the bind of launch %d with %q, want %q", tc.number, refused, tc.refused)
				}
			})
		}
	})

	t.Run("the launches a close names to end", func(t *testing.T) {
		t.Parallel()
		rows := []dispatch.WorkflowLaunch{launch(1, true, "b1"), launch(2, false, "b2")}
		census := taskFakeUnretired("a-1", rows, false)
		if len(census) != 1 || census[0] != (dispatch.TaskLaunchEnd{Attempt: "a-1", Number: 2}) {
			t.Errorf("the close named %+v, want the one unretired launch 2 of a-1 and no binding", census)
		}
		owed := taskFakeUnretired("a-1", rows, true)
		if len(owed) != 1 || owed[0] != (dispatch.TaskLaunchEnd{Attempt: "a-1", Number: 2, BindingID: "b2"}) {
			t.Errorf("the open owes the ends %+v, want launch 2 of a-1 under its binding b2", owed)
		}
	})

	t.Run("an open", func(t *testing.T) {
		t.Parallel()
		closed := idleRigTaskSlot{closed: true, releaseID: "r-1"}
		owed := []dispatch.TaskLaunchEnd{{Attempt: "a-1", Number: 2, BindingID: "b2"}}
		for _, tc := range []struct {
			name    string
			slot    idleRigTaskSlot
			asked   string
			ended   []dispatch.TaskLaunchEnd
			owed    []dispatch.TaskLaunchEnd
			refused string
		}{
			{name: "an open that proves each end stands", slot: closed, asked: "r-1", ended: owed, owed: owed},
			{name: "an open with no end proof is refused", slot: closed, asked: "r-1",
				ended: []dispatch.TaskLaunchEnd{}, owed: owed, refused: "the close named the launches"},
			{name: "an open that names another release is refused", slot: closed, asked: "r-2", ended: owed, owed: owed,
				refused: `the open names the release "r-2"`},
			{name: "an open whose proof names another binding is refused", slot: closed, asked: "r-1",
				ended: []dispatch.TaskLaunchEnd{{Attempt: "a-1", Number: 2, BindingID: "b9"}}, owed: owed,
				refused: "proves no end of launch 2"},
			{name: "an open whose proof names another launch is refused", slot: closed, asked: "r-1",
				ended: []dispatch.TaskLaunchEnd{{Attempt: "a-1", Number: 3, BindingID: "b2"}}, owed: owed,
				refused: "proves no end of launch 2"},
			{name: "an open of a task that stands open proves nothing", slot: idleRigTaskSlot{}, owed: owed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				refused := taskFakeOpenRefusal(tc.slot, tc.asked, tc.ended, tc.owed)
				if tc.refused == "" && refused != "" || tc.refused != "" && !strings.Contains(refused, tc.refused) {
					t.Errorf("the fake refused the open with %q, want %q", refused, tc.refused)
				}
			})
		}
	})
}
