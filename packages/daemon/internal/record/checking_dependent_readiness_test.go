package record_test

import (
	"testing"

	. "github.com/sjawhar/legion/daemon/internal/record"
)

func TestACheckingDependentUsesReadyWorkWhileAnOrdinaryDependentWaitsForItsDelivery(t *testing.T) {
	t.Parallel()
	for _, attestations := range []bool{true, false} {
		stored := mergeRulePlan([]PlanTask{{Task: "a", Merges: true}, {Task: "c", Needs: []string{"a"}}, {Task: "d", Needs: []string{"a"}}},
			map[string][]string{"a": {"implementer"}, "c": {"tester"}, "d": {"implementer"}})
		stored.TaskAttestations = attestations
		if stored.RequiresMergedNeed("c", "a") || stored.WaitsForDelivery("c", "a") {
			t.Errorf("with task attestations %t the checker c waits for a's delivery, want it to use a's finished report before the merge", attestations)
		}
		if !stored.RequiresMergedNeed("d", "a") || !stored.WaitsForDelivery("d", "a") {
			t.Errorf("with task attestations %t the ordinary dependent d does not wait for a's delivery, want it to wait", attestations)
		}
	}
}
