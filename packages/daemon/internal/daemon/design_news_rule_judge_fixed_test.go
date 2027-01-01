package daemon

import "testing"

// TestNewsJudgeFixedWalks plays, on the commit without a planted fault, the shortest walks that broke the promise with a
// planted fault. A walk that passes here and failed with the fault is the fault's.
func TestNewsJudgeFixedWalks(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		agent judgeAgent
		walk  []string
	}{
		{"F1 architect seed 35 shortest", judgeTypedArchitect, []string{"version-approved", "task", "task", "stop"}},
		{"F1 architect seed 35 whole", judgeTypedArchitect, []string{"task", "version", "version", "version-approved", "take", "version-approved",
			"looks", "version-approved", "starts", "stop", "task", "task", "task", "looks", "take", "restart", "fail", "looks", "stop", "fresh", "stop"}},
		{"F2 architect seed 21 shortest", judgeTypedArchitect, []string{"version-approved", "stop", "looks", "starts", "fresh"}},
		{"F2 reviewer seed 35 shortest", judgeTypedWorker, []string{"stop", "version-approved", "fresh", "stop"}},
		{"F2 reviewer seed 23 shortest", judgeTypedWorker, []string{"version", "stop", "fresh", "stop"}},
		{"F3 architect seed 39 shortest", judgeTypedArchitect, []string{"version-approved", "task"}},
		{"F3 architect seed 37 shortest", judgeTypedArchitect, []string{"task", "version"}},
		{"F3 reviewer seed 0 shortest", judgeTypedWorker, []string{"version-approved", "looks", "begun"}},
		{"F5 reviewer seed 27 shortest", judgeTypedWorker, []string{"version-approved", "looks", "version", "begun"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			j := playNewsJudge(t, c.agent, 0, c.walk)
			t.Logf("OBSERVED: walk %v played %v, steps %v, told version %d of %d", c.walk, j.walk, j.steps, j.toldVersion(), j.approved)
			if j.violation != "" {
				t.Fatalf("the walk broke the promise (%s): %s", j.kind, j.violation)
			}
		})
	}
}
