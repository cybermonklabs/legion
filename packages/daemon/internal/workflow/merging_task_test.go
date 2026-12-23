package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A task at its merge whose plan holds another task that no task needs, and that other task still
// has work, is not held: the core keeps no stored hold of a plan's shape. The plan is stored
// directly to its rows, a's steps passed on a run of task attestation and b at its merge with its
// merger's run open, so a and b are two tasks that no task needs (record.MergingTaskOf names
// neither). After the boot the issue stands unheld, and the operator's retry of b's merger is taken
// and queues the merger's start of b. Before, the boot held the issue for its plan's two such tasks
// and the retry was refused, so no merger started. The control is a plan of one such task, b
// needing a, a done: the boot leaves it unheld and the same retry starts b's merger.
func TestATaskAtItsMergeBesideATaskWithWorkStartsItsMerger(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shape mergeShape
	}{
		{name: "two tasks that no task needs, the other with work", shape: mergeShape{attests: true,
			tasks: []planTask{atStep("a", record.TaskPassed), atMerge("b", record.TaskRunning)}}},
		{name: "control: one task that no task needs", shape: mergeShape{
			tasks: []planTask{atStep("a", record.TaskDone), atMerge("b", record.TaskRunning, "a")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root, mergers := seedMergeShape(t, tc.shape)
			if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Held || issue.Hold != nil {
				t.Fatalf("%s after the boot stands %s, want it unheld", root.Key, sinksSeen(t, pool, engine, root.Key))
			}
			mark := lastOutboxID(t, pool)
			mustSpend(t, "the operator's retry of b's merger", applyFacts(t, pool, engine)("retry",
				intake.RestartPhase{Issue: root.Key, Role: claim.RoleMerger, Claim: mergers["b"]}))
			starts := phaseStartsOf(supervisesSince(t, pool, root.Key, mark), phase.Merging)
			if len(starts) != 1 || starts[0].Role != claim.RoleMerger || starts[0].PlanTask != "b" {
				t.Fatalf("the merger's starts after the retry = %+v, want one start of b's merger; the issue: %s",
					starts, sinksSeen(t, pool, engine, root.Key))
			}
		})
	}
}
