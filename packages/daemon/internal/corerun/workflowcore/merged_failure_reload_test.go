package workflowcore_test

import (
	"context"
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

// The check states decide a tester's report at an event after the report's own, so the failure of
// an input already on main ends the step and records its defect at that later event. Task b, a's
// own input, is still open, so c, the task that merges, waits at its gate across a reload, and the
// end of its step when the gate opens must still read the failure on main.
func TestATestingFailOfAnInputOnMainStandsAfterAReload(t *testing.T) {
	t.Parallel()
	headA, headC := strings.Repeat("a", 40), strings.Repeat("c", 40)
	r := newRig(t, phase.Admitted)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, true, contractTask{id: "b", roles: []string{"implementer"}},
			contractTask{id: "a", needs: []string{"b"}, roles: []string{"implementer"}},
			contractTask{id: "c", needs: []string{"a"}, roles: []string{"tester"}}); err != nil {
			return err
		}
		records := record.NewStore()
		c, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "c")
		if err != nil {
			return err
		}
		if _, err := records.AssignTaskBranch(ctx, tx, c); err != nil {
			return err
		}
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
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1,
			HandoffCommit: headA, CompletedAt: epoch.Add(-30 * time.Minute)}); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "a", contractStep(1), record.TaskPassed); err != nil {
			return err
		}
		read := map[string]string{"a": headA}
		if err := records.SetJoinedHeads(ctx, tx, issueKey, 7, "c", headC, map[string]string{"a": headA, record.HeadReadKey("c"): headC,
			record.ReadInputsKey("c"): record.ReadInputsDigest(read)}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set join_attempt = 1 where issue = $1 and generation = 7 and task = 'c'`, issueKey); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "b", contractStep(1), record.TaskRunning); err != nil {
			return err
		}
		return standTask(ctx, tx, "c", contractStep(1), record.TaskRunning)
	})
	taskNamed := func(s workflow.State, id string) workflow.Task {
		t.Helper()
		i := slices.IndexFunc(s.Tasks, func(task workflow.Task) bool { return task.ID == id })
		if i < 0 {
			t.Fatalf("the store loads %s, want task %s: this case proves nothing", describeTasks(s), id)
		}
		return s.Tasks[i]
	}
	testerRow := func(s workflow.State) workflow.Row {
		i := slices.IndexFunc(s.Rows, func(row workflow.Row) bool {
			return row.Task == "c" && row.Place == 1 && row.Role == workflow.Tester
		})
		if i < 0 {
			return workflow.Row{}
		}
		return s.Rows[i]
	}
	type mark struct {
		recorded, noRun bool
		entry, attempt  int64
	}
	markOf := func(row workflow.Row) mark {
		return mark{recorded: row.MainFailureRecorded, noRun: row.MainFailureNoRun, entry: row.MainFailureEntry, attempt: row.MainFailureAttempt}
	}

	seeded := r.load(workflow.Event{})
	a, c := taskNamed(seeded, "a"), taskNamed(seeded, "c")
	if !seeded.Attests || a.State != workflow.TaskPassed || a.PullState != workflow.PullRequestMerged || c.At != 1 ||
		c.State != workflow.TaskRunning || c.Wait != "" || c.JoinAttempt != 1 || !workflow.Merges(c) || !c.Line[0].Attests {
		t.Fatalf("the store loads %s (attests %t), a's pull request %q, c's line %+v; want a passed with its pull request merged and c, which merges, at its attesting tester's step: this case proves nothing",
			describeTasks(seeded), seeded.Attests, a.PullState, c.Line)
	}

	report := workflow.Report{Key: "tester-of-c", Claim: c.Line[0].Claim, Role: workflow.Tester, Task: "c", Generation: 7, Serving: 7,
		Commit: headC, Verdict: workflow.VerdictPass, Summary: "tests pass", Body: `{"head":"` + headC + `"}`, Record: "rec-c",
		Version: 1, Session: "ses-tester", Serial: 1, SerialKnown: true}
	reported := r.apply(report.Key, workflow.NewReport(0, report))
	if row := testerRow(r.load(workflow.Event{})); row.Completed != reported.At || row.Verdict != "" || !row.SerialKnown || row.Serial != 1 ||
		row.TestedHead != headC {
		t.Fatalf("after the report the tester's row is %+v and the report emitted %v; want it completed at %d on serial 1 at %s with no verdict: this case proves nothing",
			row, kindsOf(workflowEffects(reported.Effects)), reported.At, headC)
	}

	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, err := records.PutCheckSet(ctx, tx, issueKey, "sjawhar/legion", headC, []string{"k1"}, 1001); err != nil {
			return err
		}
		if _, err := records.PutCheckState(ctx, tx, record.HeldCheckState{Issue: issueKey, Repo: "sjawhar/legion", Head: headC, Check: "k1",
			State: "no", Reason: "fail", Roles: []string{"tester"}, Seq: 1001}); err != nil {
			return err
		}
		return records.PutCheckStateSerial(ctx, tx, issueKey, 1)
	})
	r.clock.Advance(time.Minute)
	stateFails := workflow.NewTesting(0, workflow.CauseState, workflow.TestingWait{})
	marked, _ := workflow.Step(r.load(stateFails), stateFails)
	decided := r.apply("state-fails", stateFails)
	effects := workflowEffects(decided.Effects)
	defects := slices.DeleteFunc(slices.Clone(effects), func(e workflow.Effect) bool { return e.Kind != workflow.EffectRecordDefect })
	ends := slices.DeleteFunc(slices.Clone(effects), func(e workflow.Effect) bool { return e.Kind != workflow.EffectEndStep })
	if decided.At <= reported.At || len(defects) != 1 || defects[0].Defect.Task != "a" || len(ends) != 1 || ends[0].Step.Task != "c" ||
		ends[0].Step.Result != workflow.ResultFailed || ends[0].Step.ReturnedTo != 0 || !markOf(testerRow(marked)).recorded ||
		taskNamed(marked, "c").Wait != workflow.WaitAttestation {
		t.Fatalf("the state event at %d after the report at %d emitted %v, marked the tester's row %+v and left %s; want a later event that records a's defect, ends c's step failed returning nowhere, marks the failure on main and leaves c waiting for its attestation: this case proves nothing",
			decided.At, reported.At, kindsOf(effects), markOf(testerRow(marked)), describeTasks(marked))
	}

	reloaded := r.load(workflow.Event{})
	waiting := taskNamed(reloaded, "c")
	if waiting.At != 1 || waiting.State != workflow.TaskRunning || waiting.Wait != workflow.WaitAttestation {
		t.Fatalf("after the state event the store loads %s with %d stored attestation waits of c, want c waiting for its attestation at its tester's step: this case proves nothing",
			describeTasks(reloaded), r.count(`select count(*) from plan_tasks where issue = $1 and generation = 7 and task = 'c' and step_wait = 'attestation'`, issueKey))
	}
	if got, want := markOf(testerRow(reloaded)), markOf(testerRow(marked)); got != want {
		t.Errorf("the reloaded tester's row marks the failure on main as %+v, want %+v as the state event left it", got, want)
	}

	for _, next := range []struct {
		key   string
		event workflow.Event
	}{
		{"settle-after-reload", workflow.NewSettle(0)},
		{"state-after-reload", stateFails},
	} {
		r.clock.Advance(time.Minute)
		again := workflowEffects(r.apply(next.key, next.event).Effects)
		if slices.ContainsFunc(again, func(e workflow.Effect) bool {
			switch e.Kind {
			case workflow.EffectRecordDefect:
				return true
			case workflow.EffectEndStep:
				return e.Step.Task != "b"
			case workflow.EffectOweTask:
				return e.Owe.Task != "b"
			case workflow.EffectStartCarriedTask:
				return e.CarriedTask != "b"
			}
			return false
		}) {
			t.Errorf("the %s emitted %v, want no defect recorded again, no step ended and no work sent back", next.key, kindsOf(again))
		}
		after := r.load(workflow.Event{})
		if a, c := taskNamed(after, "a"), taskNamed(after, "c"); a.State != workflow.TaskPassed || a.Pass != 0 || c.At != 1 ||
			c.Wait != workflow.WaitAttestation || c.Pass != waiting.Pass || c.JoinAttempt != waiting.JoinAttempt {
			t.Errorf("after the %s the store loads %s (a at pass %d, c at pass %d and join attempt %d), want a passed at pass 0 and c still waiting at its tester's step at pass %d and join attempt %d",
				next.key, describeTasks(after), a.Pass, c.Pass, c.JoinAttempt, waiting.Pass, waiting.JoinAttempt)
		}
	}
	if n := r.count(`select count(*) from defects where issue = $1 and kind = 'defect'`, issueKey); n != 1 {
		t.Errorf("the issue holds %d defects, want the one the state event recorded", n)
	}

	r.write(func(ctx context.Context, tx pgx.Tx) error {
		headB := strings.Repeat("b", 40)
		records := record.NewStore()
		b, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "b")
		if err != nil {
			return err
		}
		branch, err := records.AssignTaskBranch(ctx, tx, b)
		if err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issueKey, Task: "b", Repo: "sjawhar/legion", Number: 42,
			Branch: branch, HeadSHA: headB, Failing: []string{}, State: record.PullRequestMerged, Generation: 7}); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, issueKey, 7, "b", headB); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleImplementer, StepTask: "b", StepPlace: 1,
			HandoffCommit: headB, CompletedAt: epoch.Add(-40 * time.Minute)}); err != nil {
			return err
		}
		return standTask(ctx, tx, "b", contractStep(1), record.TaskPassed)
	})
	r.clock.Advance(time.Minute)
	opened := workflowEffects(r.apply("gate-opens", workflow.NewSettle(0)).Effects)
	gate := slices.DeleteFunc(slices.Clone(opened), func(e workflow.Effect) bool {
		return e.Kind != workflow.EffectEndStep || e.Step.Task != "c" || e.Step.Place != 1
	})
	if len(gate) != 1 {
		t.Fatalf("once b passed the settle emitted %v and the store loads %s, want c's gate to open and end its tester's step: this case proves nothing",
			kindsOf(opened), describeTasks(r.load(workflow.Event{})))
	}
	if gate[0].Step.Result != workflow.ResultFailed {
		t.Errorf("the gate ended c's tester's step %q, want %q: the failure on main the state event recorded before the reload", gate[0].Step.Result, workflow.ResultFailed)
	}
}
