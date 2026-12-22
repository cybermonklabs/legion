package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A hand-over that carries its run reopens the report of each tester that waits on Dispatch's check
// states where the carried plan runs its task at that tester's step, or holds it there: the row
// reads no report, no serial, no return step, no failed task and no tested head, so the new
// generation runs the step again and its report is owed again. A tester's row that a verdict
// decided, a tester's row with a serial whose task stands at another step, and a tester's row with
// a serial whose task waits at that step for its attestation, which the check states decided and
// whose gate opens only for a completed row, are carried as they were. A reopened report keeps no
// pending attestation (verdict "") in the new generation, since the next report at that step would
// settle it at heads it never tested; its decided rows, every other report's rows and the old
// generation's rows stay.
//
// The faults it catches are a carry that keeps a waiting report (its control: the reopening
// statement left out of CarryPlan, which fails on task a's row), a carry that reopens only a
// running task's report (the state test of reopenCarriedWaitingTesters narrowed to running, which
// fails on held task h's row), a carry that reopens a report the check states decided (the
// step_wait guard left out, which fails on task e's row) and a carry that keeps a reopened report's
// pending rows (the delete left out of reopenCarriedWaitingTesters, which fails on the new
// generation's attestations).
func TestACarriedPlanReopensATestersReportThatWaitsOnCheckStates(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	serial := int64(3)
	issue := issueFixture(planIssue)
	gen := issue.Generation
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, NewStore(), issue))
		v := PlanVersion{Issue: planIssue, Generation: gen, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		tasks := []PlanTask{
			{Issue: planIssue, Generation: gen, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 2}},
			{Issue: planIssue, Generation: gen, Task: "c", PlanVersion: 1, BlockText: "Do c.", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 2}},
			{Issue: planIssue, Generation: gen, Task: "d", PlanVersion: 1, BlockText: "Do d.", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
			{Issue: planIssue, Generation: gen, Task: "e", PlanVersion: 1, BlockText: "Do e.", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 2}},
			{Issue: planIssue, Generation: gen, Task: "h", PlanVersion: 1, BlockText: "Do h.", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 2}},
		}
		var steps []PlanStep
		for _, task := range tasks {
			steps = append(steps,
				PlanStep{Issue: planIssue, Generation: gen, Task: task.Task, Position: 1, Role: "implementer", Type: "implementation"},
				PlanStep{Issue: planIssue, Generation: gen, Task: task.Task, Position: 2, Role: "tester", Type: "test"})
		}
		putPlan(t, tx, v, tasks, steps)
		report := func(task string, serial *int64, verdict string) PhaseRow {
			return PhaseRow{Issue: planIssue, Role: claim.RoleTester, Claim: claim.Token("tok-" + task), HandoffCommit: "h" + task,
				HandoffRecord: "rec-" + task, HandoffVersion: 1, HandoffReport: `{"head":"h` + task + `"}`, HandoffSession: "s-" + task,
				StatesSerial: serial, Verdict: verdict, Summary: "tests pass", CompletedAt: planGivenAt, ReturnTo: 1,
				FailedTasks: []string{"x"}, TestedHead: "h" + task, StepTask: task, StepPlace: 2}
		}
		must(t, NewStore().PutPhase(ctx, tx, report("a", &serial, "")))
		must(t, NewStore().PutPhase(ctx, tx, report("c", nil, "pass")))
		must(t, NewStore().PutPhase(ctx, tx, report("d", &serial, "")))
		must(t, NewStore().PutPhase(ctx, tx, report("e", &serial, "")))
		must(t, NewStore().PutPhase(ctx, tx, report("h", &serial, "")))
		since := planGivenAt
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, gen, "e", StepWaitAttestation, &since))
		must(t, NewStore().HoldTask(ctx, tx, tasks[4].ID, HoldEscalated))
		// Task a's and held task h's reports wait on the states, so their rows are pending, beside a
		// decided row an earlier report of a's step left. Task d stands at its implementer's step and
		// task e waits at its gate, so the carry reopens neither report and keeps their rows.
		attest := func(task, attester, verdict string) Attestation {
			return Attestation{Issue: planIssue, Generation: gen, Task: task, Attester: attester, Position: 2, Entry: 1,
				SourceHead: "src-" + task, ReadHead: "h" + attester, Verdict: verdict, Report: "rec-" + attester}
		}
		evidence := []Attestation{attest("a", "a", ""), attest("c", "a", ""), attest("d", "a", "pass"), attest("d", "d", ""),
			attest("e", "e", "pass"), attest("h", "h", "")}
		for _, a := range evidence {
			must(t, NewStore().PutAttestation(ctx, tx, a))
		}
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, gen, gen+1, true))

		rows, err := NewStore().Phases(ctx, tx, planIssue)
		must(t, err)
		byTask := map[string]PhaseRow{}
		for _, row := range rows {
			if row.Role == claim.RoleTester {
				byTask[row.StepTask] = row
			}
		}
		a := byTask["a"]
		if a.HandoffRecord != "" || a.HandoffCommit != "" || a.Completed() || a.StatesSerial != nil || a.TestedHead != "" ||
			a.ReturnTo != 0 || len(a.FailedTasks) != 0 || a.Summary != "" {
			t.Fatalf("task a's waiting tester row after the carry = %+v, want it reopened: no report, serial, return step, failed task or tested head", a)
		}
		if c := byTask["c"]; c.HandoffRecord != "rec-c" || c.Verdict != "pass" || !c.Completed() {
			t.Fatalf("task c's tester row, decided by its verdict, after the carry = %+v, want it as it was", c)
		}
		if d := byTask["d"]; d.HandoffRecord != "rec-d" || d.StatesSerial == nil || *d.StatesSerial != serial || d.TestedHead != "hd" {
			t.Fatalf("task d's tester row, whose task stands at its implementer's step, after the carry = %+v, want it as it was", d)
		}
		carried := readPlan(t, tx, planIssue, gen+1)
		if task, ok := carried.TaskOf("e"); !ok || task.State != TaskRunning || task.Place != (TaskPlace{Kind: PlaceStep, Position: 2}) ||
			task.StepWait != StepWaitAttestation {
			t.Fatalf("the carried plan holds task e as %+v (found %t), want it running at its tester's step and waiting for its attestation: this case proves nothing", task, ok)
		}
		if e := byTask["e"]; e.HandoffRecord != "rec-e" || !e.Completed() || e.StatesSerial == nil || *e.StatesSerial != serial || e.TestedHead != "he" {
			t.Fatalf("task e's tester row, whose task waits at its tester's step for its attestation, after the carry = %+v, want it as it was, completed for its gate", e)
		}
		if task, ok := carried.TaskOf("h"); !ok || task.State != TaskHeld || task.Place != (TaskPlace{Kind: PlaceStep, Position: 2}) ||
			task.StepWait != StepWaitNone {
			t.Fatalf("the carried plan holds task h as %+v (found %t), want it held at its tester's step, waiting for nothing: this case proves nothing", task, ok)
		}
		if h := byTask["h"]; h.HandoffRecord != "" || h.HandoffCommit != "" || h.Completed() || h.StatesSerial != nil || h.TestedHead != "" ||
			h.ReturnTo != 0 || len(h.FailedTasks) != 0 || h.Summary != "" {
			t.Fatalf("held task h's waiting tester row after the carry = %+v, want it reopened as a running task's: no report, serial, return step, failed task or tested head", h)
		}
		old, err := NewStore().Attestations(ctx, tx, planIssue, gen)
		must(t, err)
		if !reflect.DeepEqual(old, evidence) {
			t.Fatalf("generation %d's attestations after the carry = %+v, want them as written %+v", gen, old, evidence)
		}
		var want []Attestation
		for _, a := range []Attestation{evidence[2], evidence[3], evidence[4]} {
			a.Generation = gen + 1
			want = append(want, a)
		}
		got, err := NewStore().Attestations(ctx, tx, planIssue, gen+1)
		must(t, err)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("the carried attestations = %+v, want %+v: the reopened reports of a and h keep no pending row, and every other row is carried", got, want)
		}
	})
}
