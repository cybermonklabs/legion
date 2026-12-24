package workflowcore_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// The check states the daemon holds at a late tester's tested head decide its report when it is
// taken (workflow's TestALateTestersReportOnASerialRecordIsDecidedByTheCheckStates), so the event
// of that report loads them: the states at the head the report names, through the report's own
// serial. Task c stands at its review step, past its testing step, and its tester's report on
// that step comes after.
//
// The faults it catches: a loader that reads the check states of standing testers alone (no
// states load), and a fence read through another serial than the report's (serial 2 reads as
// reached).
func TestALateTestersReportLoadsTheCheckStatesTheStoreHoldsAtItsTestedHead(t *testing.T) {
	t.Parallel()
	headA, headC := strings.Repeat("a", 40), strings.Repeat("c", 40)
	r := newRig(t, phase.Admitted)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, true, contractTask{id: "a", roles: []string{"implementer"}},
			contractTask{id: "c", needs: []string{"a"}, roles: []string{"tester", "reviewer"}},
			contractTask{id: "d", needs: []string{"c"}, roles: []string{"implementer"}}); err != nil {
			return err
		}
		records := record.NewStore()
		a, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "a")
		if err != nil {
			return err
		}
		branch, err := records.AssignTaskBranch(ctx, tx, a)
		if err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issueKey, Task: "a", Repo: "sjawhar/legion", Number: 41,
			Branch: branch, HeadSHA: headA, Failing: []string{}, State: record.PullRequestMerged, Generation: 7}); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "a", contractStep(1), record.TaskPassed); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "c", contractStep(2), record.TaskRunning); err != nil {
			return err
		}
		if _, err := records.PutCheckSet(ctx, tx, issueKey, "sjawhar/legion", headC, []string{"k1"}, 1001); err != nil {
			return err
		}
		if _, err := records.PutCheckState(ctx, tx, record.HeldCheckState{Issue: issueKey, Repo: "sjawhar/legion", Head: headC, Check: "k1",
			State: "no", Reason: "fail", Roles: []string{"tester"}, Seq: 1001}); err != nil {
			return err
		}
		return records.PutCheckStateSerial(ctx, tx, issueKey, 1)
	})
	seeded := r.load(workflow.Event{})
	if i := slices.IndexFunc(seeded.Tasks, func(task workflow.Task) bool { return task.ID == "c" }); i < 0 ||
		seeded.Tasks[i].At != 2 || seeded.Tasks[i].State != workflow.TaskRunning || len(seeded.Tasks[i].Line) != 2 ||
		seeded.Tasks[i].Line[0].Role != workflow.Tester || len(seeded.Tested) != 0 {
		t.Fatalf("the store loads %s and check states %+v, want c running at its second step, past its tester's, and no states loaded without a report: this case proves nothing",
			describeTasks(seeded), seeded.Tested)
	}

	for _, at := range []struct {
		serial  int64
		reached bool
	}{{1, true}, {2, false}} {
		report := workflow.Report{Key: "late-tester-of-c", Claim: string(claim.RoleTester), Role: workflow.Tester, Task: "c", Place: 1,
			Generation: 7, Serving: 7, Commit: headC, Verdict: workflow.VerdictPass, Record: "rec-c", Version: 1,
			Serial: at.serial, SerialKnown: true}
		loaded := r.load(workflow.NewReport(0, report))
		if !slices.ContainsFunc(loaded.Tested, func(ts workflow.TestedStates) bool {
			return ts.Task == "c" && ts.Head == headC && ts.FenceReached == at.reached && ts.SetKnown && slices.Equal(ts.Checks, []string{"k1"}) &&
				len(ts.States) == 1 && ts.States[0].Check == "k1" && ts.States[0].State == "no"
		}) {
			t.Errorf("the late report on serial %d loads check states %+v, want k1's failure at c's tested head %s, the fence reached %t",
				at.serial, loaded.Tested, headC, at.reached)
		}
	}
}
