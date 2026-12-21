package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The one reader of a worker-loss mark reads back every field its writer wrote, a task id with a
// colon in it whole, and refuses a mark cut short; the core's loader and the entry repair's fence
// both read marks through it.
func TestAWorkerLossMarkReadsBackWhatItsWriterWrote(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Generation: 3}
	for _, p := range []workflow.LostWorker{
		{Claim: "legion-legion-legion-208-implementer", Task: "default", Place: 1, Entry: 4, N: 2, At: core.Time(1700000000)},
		{Claim: "legion-legion-legion-208-reviewer-b", Task: "a:part:two", Place: 3, Entry: 12, N: 1, At: core.Time(1)},
	} {
		key := workflowcore.LostWorkerKey(issue, p)
		gotIssue, gotGeneration, got, err := workflowcore.ParseLostWorkerKey(key)
		if err != nil {
			t.Fatalf("read the mark %q: %v", key, err)
		}
		if gotIssue != issue.Key || gotGeneration != uint64(issue.Generation) || got != p {
			t.Errorf("mark %q read as %s:%d %+v, want %s:%d %+v", key, gotIssue, gotGeneration, got, issue.Key, issue.Generation, p)
		}
	}
	if _, _, _, err := workflowcore.ParseLostWorkerKey("LEGION-208:3:claim:1:4"); err == nil {
		t.Error("a mark with five fields was read, want a refusal")
	}
}

// A step whose role the deployment no longer defines loads as the plan writes it, its role read
// plainly: the core keeps no lost state, since the daemon boots with no deployment that loses a
// role a registered plan uses.
func TestAStepOfARoleTheDeploymentLostLoadsAsThePlanWritesIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_steps set role = 'gone-role' where issue = $1 and position = 3`, issueKey)
		return err
	})
	line := r.load(workflow.Event{}).Tasks[0].Line
	if len(line) < 3 || line[2].Role != "gone-role" {
		t.Fatalf("the line reads %+v, want step 3 read with its role gone-role", line)
	}
}
