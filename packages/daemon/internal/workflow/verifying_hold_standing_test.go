package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func heldAt(id string, place record.TaskPlace, wait record.StepWait) Walk {
	w := standsAt(id, record.TaskRunning, place, "")
	w.Wait = wait
	return w
}

func TestARunningTaskHeldForTheVerifyingLeavesTheIssueInVerifying(t *testing.T) {
	t.Parallel()
	m := standsAt("m", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge}, "")
	for _, tc := range []struct {
		name  string
		own   record.IssueState
		tasks []Walk
		want  phase.Phase
	}{
		{"r held for the verifying while the issue verifies", record.IssueVerifying,
			[]Walk{m, heldAt("r", stepPlace(3), record.StepWaitVerifying)}, phase.Verifying},
		{"control: r waiting for its attestation while the issue verifies", record.IssueVerifying,
			[]Walk{m, heldAt("r", stepPlace(3), record.StepWaitAttestation)}, phase.Testing},
		{"control: r held beside b implementing", record.IssueVerifying,
			[]Walk{m, heldAt("r", stepPlace(3), record.StepWaitVerifying), standsAt("b", record.TaskRunning, stepPlace(2), "")}, phase.Implementing},
		{"control: r's hold once the issue no longer verifies", record.IssueStateNone,
			[]Walk{m, heldAt("r", stepPlace(3), record.StepWaitVerifying)}, phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := record.Issue{Key: waitRoot, OwnState: tc.own}
			before := slices.Clone(tc.tasks)
			got, hold := derivedStanding(issue, tc.tasks)
			if got != tc.want || hold != nil {
				t.Fatalf("the issue of %s stands in %s (hold %+v), want %s", tc.name, got, hold, tc.want)
			}
			if !reflect.DeepEqual(tc.tasks, before) {
				t.Fatalf("the derivation of %s wrote the walks it read: %+v, want %+v", tc.name, tc.tasks, before)
			}
		})
	}
}
