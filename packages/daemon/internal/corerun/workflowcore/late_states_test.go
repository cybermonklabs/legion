package workflowcore_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestALateTestersReportIsDecidedByTheCheckStatesTheStoreHoldsAtItsTestedHead(t *testing.T) {
	t.Parallel()
	headA, headC := strings.Repeat("a", 40), strings.Repeat("c", 40)
	serial := int64(1)
	r := newRig(t, phase.Admitted)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, true, contractTask{id: "a", roles: []string{"implementer"}},
			contractTask{id: "c", needs: []string{"a"}, roles: []string{"tester"}},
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
		if err := records.SetPassedHead(ctx, tx, issueKey, 7, "a", headA); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "a", contractStep(1), record.TaskPassed); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleTester, StepTask: "c", StepPlace: 1,
			HandoffCommit: headC, HandoffRecord: "rec-c", HandoffVersion: 1, CompletedAt: epoch.Add(-10 * time.Minute),
			StatesSerial: &serial, TestedHead: headC}); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "c", contractStep(1), record.TaskPassed); err != nil {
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
	i := slices.IndexFunc(seeded.Rows, func(row workflow.Row) bool { return row.Task == "c" && row.Place == 1 && row.Role == workflow.Tester })
	if i < 0 || !seeded.Rows[i].SerialKnown || seeded.Rows[i].TestedHead != headC || seeded.Rows[i].Completed == 0 {
		t.Fatalf("the store loads rows %+v, want c's tester's row completed on serial 1 at %s: this case proves nothing", seeded.Rows, headC)
	}
	row := seeded.Rows[i]
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().MarkProcessed(ctx, tx, workflow.ToldLateStates, fmt.Sprintf("%s:%d:c:1:%d", issueKey, 7, row.Completed))
		return err
	})

	loaded := r.load(workflow.NewTesting(0, workflow.CauseState, workflow.TestingWait{}))
	if late := workflow.LateTesters(loaded); len(late) != 1 || late[0].Task != "c" || late[0].Place != 1 {
		t.Errorf("the store loads late reports %+v, want c's tester's report, whose mark the store holds", late)
	}
	if !slices.ContainsFunc(loaded.Tested, func(ts workflow.TestedStates) bool {
		return ts.Task == "c" && ts.Head == headC && ts.FenceReached && ts.SetKnown && slices.Equal(ts.Checks, []string{"k1"})
	}) {
		t.Errorf("the store loads check states %+v, want those at c's tested head %s, the fence reached", loaded.Tested, headC)
	}

	decided := workflowEffects(r.apply("state", workflow.NewTesting(0, workflow.CauseState, workflow.TestingWait{})).Effects)
	if defects := slices.DeleteFunc(slices.Clone(decided), func(e workflow.Effect) bool { return e.Kind != workflow.EffectRecordDefect }); len(defects) != 1 ||
		defects[0].Defect.Task != "a" {
		t.Errorf("the state event emitted %v, want one defect of a, the merged input the failing check names", kindsOf(decided))
	}
	if late := workflow.LateTesters(r.load(workflow.Event{})); len(late) != 0 {
		t.Errorf("after the state event the store loads late reports %+v, want none: the decision is stored", late)
	}
}
