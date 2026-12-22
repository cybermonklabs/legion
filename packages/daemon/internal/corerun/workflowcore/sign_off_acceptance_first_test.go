package workflowcore_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// putAcceptanceFirstPlan writes version 1 of the plan of the issue's generation 7: the one task
// default, waiting at no act, whose first step is the owner's acceptance (the role acceptance under
// the key owner, as plan.Supported takes it) and whose second is the implementer's, with no
// attestation. A task merges by itself only where it does work of the type implementation
// (plan.TaskMerges), so the implementer's step makes the task one that merges, and the loader ends
// its line with the retro and the merge (linesOf): its first step is the owner's acceptance and its
// last place is the merge.
func putAcceptanceFirstPlan(ctx context.Context, tx pgx.Tx) error {
	records, roles := record.NewStore(), plan.BuiltinRoles()
	version := record.PlanVersion{Issue: issueKey, Generation: 7, Version: 1, Source: record.PlanSourceDefault, GivenAt: epoch.Add(-time.Hour)}
	task := record.PlanTask{Issue: issueKey, Generation: 7, Task: plan.DefaultTask, PlanVersion: 1, BlockText: "Accept the work.",
		State: record.TaskWaiting}
	steps := []record.PlanStep{
		{Issue: issueKey, Generation: 7, Task: plan.DefaultTask, Position: 1, Role: "acceptance", Type: roles["acceptance"].Type, AgentKey: "owner"},
		{Issue: issueKey, Generation: 7, Task: plan.DefaultTask, Position: 2, Role: "implementer", Type: roles["implementer"].Type},
	}
	return records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
}

// seedAcceptanceFirst is a rig whose issue holds putAcceptanceFirstPlan's plan, seeded at at
// (recordtest.SeedAt): the plan's one task running at the place of at on its line, each run of a
// place the seed opens holding no entry.
func seedAcceptanceFirst(t *testing.T, at phase.Phase) *rig {
	t.Helper()
	r := newRig(t, phase.Admitted, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putAcceptanceFirstPlan(ctx, tx); err != nil {
			return err
		}
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		_, err = recordtest.SeedAt(ctx, tx, records, *issue, at)
		return err
	})
	return r
}

// owedStartOf is the start of the task default that effects, what's, owe: its owe_task, or the
// await_agent that holds it where its agent is busy. It fails t where effects refuse or owe none.
func owedStartOf(t *testing.T, what string, effects []workflow.Effect) workflow.Effect {
	t.Helper()
	var owe *workflow.Effect
	for i, f := range effects {
		if f.Kind == workflow.EffectRefuse {
			t.Fatalf("%s was refused %+v (effects %v): this case proves nothing", what, f.Refuse, kindsOf(effects))
		}
		if (f.Kind == workflow.EffectOweTask || f.Kind == workflow.EffectAwaitAgent) && f.Owe.Task == plan.DefaultTask {
			owe = &effects[i]
		}
	}
	if owe == nil {
		t.Fatalf("%s owes no start of task %s (effects %v): this case proves nothing", what, plan.DefaultTask, kindsOf(effects))
	}
	return *owe
}

// startReportOf is the report row and the phase the carrier's start of f carries, read on r's store
// as the carrier composes that start (StartReportOf).
func startReportOf(r *rig, f workflow.Effect) (record.PhaseRow, phase.Phase) {
	r.t.Helper()
	var row record.PhaseRow
	var from phase.Phase
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, from, err = r.adapter().StartReportOf(ctx, tx, issueKey, f)
		return err
	})
	return row, from
}

// operatorRetryReason is the reason the engine's retry of a step's worker always names
// (internal/workflow's operatorRetryReason, engine_retry.go), the one retry the daemon asks the core.
const operatorRetryReason = "the operator retried this phase's worker"

// acceptanceFirstForm is a form the start after the owner's sign-off of an acceptance-first task
// can carry to the engine: the report row and the phase the move left.
type acceptanceFirstForm int

const (
	// architectAtAccepting is the acceptance's empty row at accepting, the architect's: the report of
	// the owner's acceptance (carry.go's acceptanceHandoff), as the move out of any other acceptance
	// carries it. The owners refused this form for an acceptance-first task.
	architectAtAccepting acceptanceFirstForm = iota
	// noRowNoPhase is an empty row of no role and the phase "", the start of a step no step reported
	// (carry.go's unreported), as the engine wrote this start before the core took the sign-off
	// (engine_acceptance.go:311-313 at 57ca8770, record.PhaseRow{Issue: issue.Key}).
	noRowNoPhase
)

// decidedForm is the one form the start carries: the CoreDeletions lane's decision of 22:27Z on the
// merge of S6 into S4, recorded at INFRA-3570 plan v1592, which keeps S6's order in reportOf and so
// keeps the empty row of no phase, as the engine wrote it. It is the one place to flip should that
// decision change; every other form is a case the start must not carry.
const decidedForm = noRowNoPhase

// The owner's sign-off of a task whose first step is the owner's acceptance accepts no step's
// report, so the core's sign-off pass moves the task on with an empty report (core/workflow's
// acceptedReport) and owes the start of its next place, the implementer's step, with that report
// and no reason.
// The core's retry of that same place where no run of it was entered owes its start with an empty
// report too, and the retry's reason. The carrier tells both starts no row and no phase, a start no
// step reported (carry.go's reportOf reads unreported before it reads any report), which is what
// the engine told this start before the core took the sign-off.
//
// Both sides run on the same plan, whose one task has the owner's acceptance as its first step and
// the implementer's as its second, the line the loader gives it ending with the retro and the merge
// (putAcceptanceFirstPlan), each through the real runner and store. The sign-off's side: the issue
// seeded at accepting, the task running there, signed off (workflow.NewSignOff). The retry's side:
// the issue seeded at implementing, the task running there on a run the seed opened with no entry,
// retried by its worker with the engine's reason (workflow.NewRetry, operatorRetryReason). Each
// start's report is read through the store as the carrier composes it (StartReportOf). On the
// sign-off, each form is a named case: decidedForm must be the start's, and the other must not; on
// the retry, the start must carry no row and no phase.
//
// The faults it catches: a reportOf that reads the acceptance-first move before the start no step
// reported (the merge's provisional firstAcceptanceMove clause, or a literal reorder of
// acceptanceHandoff before unreported), under which the sign-off's start carries the architect's
// row at accepting, so the case noRowNoPhase fails on the row it reads and the case
// architectAtAccepting fails on carrying it; and a reportOf that reads every empty report as the
// acceptance's, which cannot tell the two starts apart and fails the retry's case.
func TestTheStartAfterTheSignOffOfAnAcceptanceFirstTaskCarriesNoRowAndNoPhase(t *testing.T) {
	t.Parallel()

	signer := seedAcceptanceFirst(t, phase.Accepting)
	before := signer.load(workflow.Event{})
	if len(before.Tasks) != 1 || len(before.Tasks[0].Line) < 2 {
		t.Fatalf("the issue loads the tasks %+v, want one task on a line of at least two places: this case proves nothing", before.Tasks)
	}
	task := before.Tasks[0]
	first, last := task.Line[0], task.Line[len(task.Line)-1]
	if first.Phase != workflow.Accepting || !first.Owner || first.Role != workflow.Architect || last.Phase != workflow.Merging ||
		task.At != 1 || task.State != workflow.TaskRunning || task.Wait != "" || before.Attests {
		t.Fatalf("the issue loads the task at %d (%s, wait %q) on the line %+v, attesting %t; want it running with no wait at its first step, the owner's acceptance, on a line that ends with the merge, on a plan that does not attest: this case proves nothing",
			task.At, task.State, task.Wait, task.Line, before.Attests)
	}
	signOff := owedStartOf(t, "the sign-off", workflowEffects(signer.apply("sign-off:acceptance-first", workflow.NewSignOff(0, plan.DefaultTask)).Effects))
	if o := signOff.Owe; o.Place != 2 || o.Report != (workflow.Handoff{}) || o.Failed.Input != "" || o.Accepted != 0 || o.MovedBack || o.Reason != "" {
		t.Fatalf("the sign-off owes the start %+v; want the start of place 2, after the acceptance, moved on with no reason, no failed input, no accepted place and an empty report, as an acceptance that is the task's first step hands on: this case proves nothing",
			o)
	}
	if after := signer.load(workflow.Event{}).Tasks[0]; after.At != 2 || after.State != workflow.TaskRunning {
		t.Fatalf("after the sign-off the task stands at %d (%s); want it running at place 2, past its acceptance: this case proves nothing",
			after.At, after.State)
	}

	retrier := seedAcceptanceFirst(t, phase.Implementing)
	stood := retrier.load(workflow.Event{})
	if len(stood.Tasks) != 1 || !reflect.DeepEqual(stood.Tasks[0].Line, task.Line) {
		t.Fatalf("the retry's issue loads the tasks %+v, want the one task on the sign-off's line %+v: this case proves nothing", stood.Tasks, task.Line)
	}
	retried := stood.Tasks[0]
	next := retried.Line[signOff.Owe.Place-1]
	entered := false
	for _, run := range stood.Runs {
		entered = entered || run.Task == plan.DefaultTask && run.Place == signOff.Owe.Place && run.Role == next.Role && run.Entry != 0
	}
	if retried.At != signOff.Owe.Place || retried.State != workflow.TaskRunning || retried.Wait != "" || entered {
		t.Fatalf("the retry's issue loads the task at %d (%s, wait %q) with the runs %+v; want it running with no wait at place %d, the sign-off's next place, on no run of %s that raised an entry: this case proves nothing",
			retried.At, retried.State, retried.Wait, stood.Runs, signOff.Owe.Place, next.Role)
	}
	retry := owedStartOf(t, "the retry", workflowEffects(retrier.apply("retry:after-acceptance",
		workflow.NewRetry(0, workflow.Retry{Task: plan.DefaultTask, Role: next.Role, Reason: operatorRetryReason})).Effects))
	if s, o := signOff.Owe, retry.Owe; o.Place != s.Place || o.Role != s.Role || o.Phase != s.Phase || o.Report != s.Report ||
		o.Failed.Input != "" || o.Accepted != s.Accepted || o.MovedBack || o.Reason != operatorRetryReason {
		t.Fatalf("the retry owes the start %+v; want the sign-off's start %+v but for the retry's reason %q: this case proves nothing", o, s, operatorRetryReason)
	}
	t.Logf("the sign-off owes %+v; the retry owes %+v", signOff.Owe, retry.Owe)

	row, from := startReportOf(signer, signOff)
	retryRow, retryFrom := startReportOf(retrier, retry)
	t.Logf("the sign-off's start carries the row %+v and the phase %q; the retry's, the row %+v and the phase %q", row, from, retryRow, retryFrom)

	forms := []struct {
		form acceptanceFirstForm
		name string
		row  record.PhaseRow
		from phase.Phase
	}{
		{form: architectAtAccepting, name: "the sign-off's start: the architect's row at accepting, the form the owners refused",
			row: record.PhaseRow{Issue: issueKey, Role: claim.RoleArchitect}, from: phase.Accepting},
		{form: noRowNoPhase, name: `the sign-off's start: an empty row of phase "", as the engine wrote it`,
			row: record.PhaseRow{Issue: issueKey}, from: ""},
	}
	for _, f := range forms {
		t.Run(f.name, func(t *testing.T) {
			carried := reflect.DeepEqual(row, f.row) && from == f.from
			switch want := f.form == decidedForm; {
			case want && !carried:
				t.Errorf("the start after the sign-off of an acceptance-first task carries the row %+v and the phase %q; want the row %+v and the phase %q",
					row, from, f.row, f.from)
			case !want && carried:
				t.Errorf("the start after the sign-off of an acceptance-first task carries the row %+v and the phase %q, the form %s, which the owners refused",
					row, from, f.name)
			}
		})
	}

	t.Run(`the retry's start: an empty row of phase "" (S6's unreported)`, func(t *testing.T) {
		if want := (record.PhaseRow{Issue: issueKey}); !reflect.DeepEqual(retryRow, want) || retryFrom != "" {
			t.Errorf("the start of the retry %+v carries the row %+v and the phase %q; want the row %+v and no phase, a start no step reported",
				retry.Owe, retryRow, retryFrom, want)
		}
	})
}
