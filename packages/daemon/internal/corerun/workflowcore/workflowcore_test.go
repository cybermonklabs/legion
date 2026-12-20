package workflowcore_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const planBody = `{"plan":"one task, four steps"}`

// planned is the issue at planning with the planner's entry 1 raised, and the planner's report of
// it: the plan handoff record the route wrote, version 1, under the planner's session.
func planned(t *testing.T) (*rig, workflow.Report) {
	t.Helper()
	r := newRig(t, phase.Planning, nil)
	r.seedEntry(claim.RolePlanner, record.RunEntry{Entry: 1, Task: "plan the work", Given: "plan the work"})
	planner := runOf(t, r.load(workflow.NewRestart(0)), string(claim.RolePlanner))
	return r, workflow.Report{Key: "handoff:LEGION-208:7:7:7:planner:planning:default:0:1:c1:", Claim: planner.Claim,
		Role: string(claim.RolePlanner), Task: "default", Generation: 7, Serving: 7, Entry: 1, Commit: "c1", Summary: "planned",
		Body: planBody, Write: workflow.WriteWritten, Record: "rec-plan", Version: 1, Session: "ses-planner"}
}

// A taken report owes the next step's task to its worker, carrying the report: the start the
// outbox holds tells the record's word and version, its author and session, the report verbatim
// and the head, and the run of the next place holds the same task at the entry raised. The move
// tells the owner the planner's phase finished and ends the planner's run passed at its commit
// with its handoff record, and that end reaches the outbox before the implementer's start. What
// the step left loads back as the step left it, the report and session of the row it completed
// among it, but for what the runner keeps itself (Applied).
func TestATakenReportOwesTheNextTaskCarryingTheReport(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	got := r.apply(report.Key, workflow.NewReport(0, report))
	effects := workflowEffects(got.Effects)
	carried := workflow.Handoff{Word: "plan", Version: 1, Role: "planner", Session: "ses-planner", Head: "c1", Summary: "planned", Body: planBody}
	if len(effects) != 3 || effects[0].Kind != workflow.EffectOweTask || effects[0].Owe.Role != "implementer" ||
		effects[0].Owe.Place != 2 || effects[0].Owe.Entry != 1 || effects[0].Owe.Report != carried ||
		effects[1].Kind != workflow.EffectNotice || effects[1].Notice.Kind != workflow.NoticePhaseFinished ||
		effects[2].Kind != workflow.EffectEndStep || effects[2].Step.Result != workflow.ResultPassed {
		t.Fatalf("the apply emitted %+v, want the implementer's task, the phase-finished notice and the planner's end", got.Effects)
	}
	ref := composed.ID{Kind: workflow.ObligationStep, Subject: "LEGION-208/default/2/implementer/1", Episode: int64(effects[0].ID)}
	r.requireTableEntry(ref, true)
	r.requireNotice(record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning, Summary: "planned"})
	if n := r.count(`select count(*) from step_starts where issue = $1 and role = 'planner' and run = 'ended' and end_commit = 'c1'`, issueKey); n != 1 {
		t.Errorf("planner's runs ended at c1 = %d, want 1", n)
	}
	ended := r.count(`select coalesce(min(id), 0) from outbox where issue = $1 and kind = 'step_record' and payload->>'role' = 'planner'
		and payload->>'result' = 'passed' and payload->>'report' = 'rec-plan' and payload->>'endCommit' = 'c1'`, issueKey)
	started := r.count(`select coalesce(min(id), 0) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, issueKey)
	if ended == 0 || started == 0 || ended > started {
		t.Errorf("the planner's end is outbox row %d and the implementer's start row %d, want the end, passed at c1 with rec-plan, before the start", ended, started)
	}
	starts := r.starts()
	if len(starts) != 1 {
		t.Fatalf("the outbox holds the starts %+v, want the implementer's one", starts)
	}
	start := starts[0]
	if !strings.HasPrefix(start.Task, "Working copy: branch ") {
		t.Errorf("the implementer's task %q does not open with the working copy line the engine's start composes", start.Task)
	}
	for _, said := range []string{planBody, "Handoff: plan version 1", "written for the planner's session ses-planner", "Handoff commit: c1."} {
		if !strings.Contains(start.Task, said) {
			t.Errorf("the implementer's task %q does not say %q", start.Task, said)
		}
	}
	if start.Role != claim.RoleImplementer || start.Entry != 1 || start.Phase != phase.Implementing || start.PlanTask != "default" ||
		start.OwedEffect != int64(effects[0].ID) {
		t.Errorf("the start is %+v, want the implementer's of task default at implementing, entry 1, naming the owe effect %d", start, effects[0].ID)
	}
	wantObligation := record.ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1}
	if start.Obligation == nil || *start.Obligation != wantObligation || start.ObligationGeneration != 7 {
		t.Errorf("the start carries obligation %+v at generation %d, want %+v at original generation 7",
			start.Obligation, start.ObligationGeneration, wantObligation)
	}
	if n := r.count(`select count(*) from step_starts where issue = $1 and kind = 'step' and place = 2 and run = 'open' and entry = 1 and entry_task = $2 and claim = $3`,
		issueKey, start.Task, effects[0].Owe.Claim); n != 1 {
		t.Errorf("open runs of step 2 at entry 1 holding the start's task under the owed claim = %d, want 1", n)
	}
	after := r.load(workflow.NewReport(0, report))
	if len(after.Tasks) != 1 || after.Tasks[0].At != 2 || after.Tasks[0].State != workflow.TaskRunning {
		t.Fatalf("the loaded task stands at %+v, want the implementer's running step", after.Tasks)
	}
	if row, ok := rowOf(after, "planner"); !ok || row.Record != "rec-plan" || row.Report != planBody || row.Session != "ses-planner" {
		t.Fatalf("the loaded planner row is %+v (found %v), want its completed report", row, ok)
	}
	if kept := r.keptIDs(); !reflect.DeepEqual(kept, []core.EffectID{1}) {
		t.Fatalf("kept effects = %v, want the owed-task detail alone", kept)
	}
}

// The core numbers an entry as the engine raises it, above an entry a phases row of an earlier
// release holds (State.Entries): the planner's report owes the implementer entry 4 over that row's
// 3, and the engine's start raises the same.
func TestAnEntryGoesOnFromAnEarlierReleasesRow(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleImplementer, StepTask: "default", StepPlace: 2}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update phases set entry = 3 where issue = $1 and role = 'implementer'`, issueKey)
		return err
	})
	got := r.apply(report.Key, workflow.NewReport(0, report))
	effects := workflowEffects(got.Effects)
	if len(effects) == 0 || effects[0].Kind != workflow.EffectOweTask || effects[0].Owe.Entry != 4 {
		t.Fatalf("the planner's report emitted %+v, want the implementer owed entry 4", got.Effects)
	}
	if starts := r.starts(); len(starts) != 1 || starts[0].Entry != 4 {
		t.Fatalf("the outbox holds the starts %+v, want the implementer's at entry 4", starts)
	}
}

// Each start of a role raises its entry one above every entry the record holds for that role on
// the issue (workflow's enter, record.RoleEntryRun), and the core owes the same number, so no two
// runs of one role share an entry. The planner's report starts the implementer at entry 1, the
// implementer's report starts the tester, and the tester's fail starts the implementer again: at
// entry 2, on a run of its own, never at entry 1 a second time.
func TestTwoStartsOfOneRoleInAnIssueRaiseTwoEntries(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	// implementerStart is the entry of the implementer's start the outbox holds, 0 for none. A start
	// takes out the start the issue still owed (record.Store.EnqueueStart), so it is read after each
	// apply that starts the implementer.
	implementerStart := func() int64 {
		t.Helper()
		var entry int64
		for _, start := range r.starts() {
			if start.Role == claim.RoleImplementer {
				entry = start.Entry
			}
		}
		return entry
	}
	first := workflowEffects(r.apply(report.Key, workflow.NewReport(0, report)).Effects)
	if len(first) == 0 || first[0].Kind != workflow.EffectOweTask || first[0].Owe.Role != string(claim.RoleImplementer) {
		t.Fatalf("the planner's report emitted %+v, want the implementer's owed start first", first)
	}
	firstStart := implementerStart()
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c2"})
	implemented := workflow.Report{Key: "handoff:LEGION-208:7:7:7:implementer:implementing:default:0:1:c2:", Claim: first[0].Owe.Claim,
		Role: string(claim.RoleImplementer), Task: "default", Generation: 7, Serving: 7, Entry: first[0].Owe.Entry, Commit: "c2",
		Body: `{"head":"c2"}`, Record: "rec-implement", Version: 1, Session: "ses-implementer"}
	tested := workflowEffects(r.apply(implemented.Key, workflow.NewReport(0, implemented)).Effects)
	if len(tested) == 0 || tested[0].Kind != workflow.EffectOweTask || tested[0].Owe.Role != string(claim.RoleTester) {
		t.Fatalf("the implementer's report emitted %+v, want the tester's owed start first", tested)
	}
	failed := workflow.Report{Key: "handoff:LEGION-208:7:7:7:tester:testing:default:0:1:c2:fail", Claim: tested[0].Owe.Claim,
		Role: string(claim.RoleTester), Task: "default", Generation: 7, Serving: 7, Entry: tested[0].Owe.Entry, Commit: "c2",
		Verdict: workflow.VerdictFail, Summary: "two tests fail", Body: `{"head":"c2"}`, Record: "rec-test", Version: 1, Session: "ses-tester"}
	back := workflowEffects(r.apply(failed.Key, workflow.NewReport(0, failed)).Effects)
	if len(back) == 0 || back[0].Kind != workflow.EffectOweTask || back[0].Owe.Role != string(claim.RoleImplementer) {
		t.Fatalf("the tester's fail emitted %+v, want the implementer's owed start again first", back)
	}
	secondStart := implementerStart()
	if first[0].Owe.Entry != 1 || firstStart != 1 || back[0].Owe.Entry != 2 || secondStart != 2 {
		t.Fatalf("the implementer's two starts were owed entries %d and %d and carry %d and %d, want entry 1, then 2",
			first[0].Owe.Entry, back[0].Owe.Entry, firstStart, secondStart)
	}
	rows, err := r.pool.Query(t.Context(), `select entry from step_starts where issue = $1 and role = 'implementer' order by place, starts`, issueKey)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(runs, []int64{1, 2}) {
		t.Fatalf("the implementer's runs hold entries %v, want one run at entry 1 and the next at entry 2", runs)
	}
	if n := r.count(`select count(*) from (select role, entry from step_starts where issue = $1 and entry > 0
		group by role, entry having count(*) > 1) shared`, issueKey); n != 0 {
		t.Fatalf("entries that two runs of one role share = %d, want none", n)
	}
}

// Where the engine's start raises another entry than the one the core owes, the apply fails and
// leaves nothing: no start, no run, no kept effect and the key unspent, so no wait names a run the
// record does not hold.
func TestAStartAtAnotherEntryThanTheCoreOwesLeavesNothing(t *testing.T) {
	t.Parallel()
	r, planned := plannedRig(t)
	implementer := r.load(workflow.NewRestart(0)).Tasks[0].Line[1].Claim
	owe := workflow.Owe{Claim: implementer, Role: "implementer", Task: "default", Place: 2, Phase: workflow.Implementing, Entry: 9, Report: planned}
	_, err := r.scripted(func(s *workflow.State) { s.Tasks[0].At = 2 },
		workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe),
		workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: 1, Role: "planner", Entry: 1,
			Result: workflow.ResultPassed, Record: "rec-plan", Commit: "c1"}}).Apply(r.t.Context(), issueKey, "move",
		workflowcore.Event(issueKey, workflow.NewRestart(0)))
	if err == nil || !strings.Contains(err.Error(), "the core owes entry 9, and the engine's start left that place's run at entry 1") {
		t.Fatalf("the apply answered %v, want its failure naming entry 9 owed and entry 1 raised", err)
	}
	if starts := r.starts(); len(starts) != 0 {
		t.Fatalf("the outbox holds the starts %+v, want none", starts)
	}
	if n := r.count(`select count(*) from step_starts where issue = $1 and kind = 'step' and place = 2`, issueKey); n != 0 {
		t.Fatalf("runs of step 2 = %d, want none", n)
	}
	if kept, spent := r.keptIDs(), r.count(`select count(*) from core_events where core = $1 and subject = $2`, workflowcore.Name, issueKey); len(kept) != 0 || spent != 0 {
		t.Fatalf("kept effects = %v and spent keys = %d, want none of either", kept, spent)
	}
}

// The same report sent again is answered already recorded, and owes, starts and keeps nothing more.
func TestTheSameReportAgainIsAnsweredAlreadyRecorded(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	first := r.apply(report.Key, workflow.NewReport(0, report))
	again := r.apply(report.Key, workflow.NewReport(0, report))
	if answer := workflowcore.AnswerOf(first); answer != (workflowcore.Answer{}) {
		t.Fatalf("the first report was answered %+v, want it taken", answer)
	}
	if answer := workflowcore.AnswerOf(again); answer != (workflowcore.Answer{Recorded: true}) {
		t.Fatalf("the report sent again was answered %+v, want already recorded", answer)
	}
	if starts := r.starts(); len(starts) != 1 {
		t.Fatalf("the outbox holds the starts %+v, want the first report's one", starts)
	}
	if n := r.count(`select count(*) from step_starts where issue = $1 and kind = 'step' and place = 2`, issueKey); n != 1 {
		t.Fatalf("runs of step 2 = %d, want the first report's one", n)
	}
	// Each effect is read from the one store that holds it: the owed task's detail is kept by the
	// runner (core_effects), and its open is the project obligation table's entry, whose episode is
	// the owed task's id, with its three points. The workflow open itself has no row of its own.
	if kept := r.keptIDs(); !reflect.DeepEqual(kept, []core.EffectID{1}) {
		t.Fatalf("kept effects = %v, want the first report's owed task alone", kept)
	}
	r.requireTableEntry(composed.ID{Kind: workflow.ObligationStep, Subject: "LEGION-208/default/2/implementer/1", Episode: 1}, true)
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and issue = $1 and payload->>'core' = 'workflow'
		and payload->'obligation'->>'kind' = 'step' and payload->'obligation'->>'episode' = '1'`, issueKey); n != 3 {
		t.Fatalf("points of the first report's open = %d, want its work, controller and outage points", n)
	}
	if n := r.count(`select count(*) from core_live_obligations where core = 'workflow' and issue = $1`, issueKey); n != 1 {
		t.Fatalf("open obligations of the issue = %d, want the first report's one", n)
	}
}

// A report of an entry behind the one its role stands on, at no head that answers for the entry
// that stands, is refused HANDOFF_STALE_ENTRY and leaves its key unspent, and the claim is sent the
// task of the entry that stands through the engine's send of an owed entry. Sent again, it is
// refused again and owes nothing more, since the task it owed is still owed.
func TestAStaleEntryOwesTheCurrentEntrysTaskAndAnswersTheRefusal(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing, nil)
	r.seedEntry(claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "implement round 1", Given: "implement round 1"})
	r.seedEntry(claim.RoleImplementer, record.RunEntry{Entry: 2, Task: "implement round 2", Given: "implement round 2", MovedBack: true})
	implementer := runOf(t, r.load(workflow.NewRestart(0)), string(claim.RoleImplementer))
	stale := workflow.Report{Key: "handoff:LEGION-208:7:7:7:implementer:implementing:default:0:1:c-old:", Claim: implementer.Claim,
		Role: string(claim.RoleImplementer), Task: "default", Generation: 7, Serving: 7, Entry: 1, Commit: "c-old",
		Body: `{"head":"c-old"}`, Write: workflow.WriteWritten, Record: "rec-old", Version: 1, Session: "ses-implementer"}
	result := r.apply(stale.Key, workflow.NewReport(0, stale))
	answer := workflowcore.AnswerOf(result)
	if answer.Recorded || answer.Refusal == nil || answer.Refusal.Status != 409 || answer.Refusal.Code != "HANDOFF_STALE_ENTRY" {
		t.Fatalf("the stale report was answered %+v, want 409 HANDOFF_STALE_ENTRY", answer)
	}
	owed := workflow.Owe{Claim: implementer.Claim, Role: "implementer", Task: "default", Place: 2, Phase: workflow.Implementing, Entry: 2, MovedBack: true}
	effects := workflowEffects(result.Effects)
	if len(effects) != 2 || effects[0].Kind != workflow.EffectOweEntry || effects[0].Owe != owed || effects[1].Kind != workflow.EffectRefuse {
		t.Fatalf("the stale report emitted %+v, want the owed entry %+v and the refusal", result.Effects, owed)
	}
	ref := composed.ID{Kind: workflow.ObligationStep, Subject: "LEGION-208/default/2/implementer/2", Episode: int64(effects[0].ID)}
	r.requireTableEntry(ref, true)
	starts := r.starts()
	if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].Entry != 2 || !strings.Contains(starts[0].Task, "implement round 2") {
		t.Fatalf("the outbox holds the starts %+v, want one of the implementer at entry 2 telling that entry's task", starts)
	}
	if n := r.count(`select count(*) from core_events where core = $1 and subject = $2`, workflowcore.Name, issueKey); n != 0 {
		t.Fatalf("spent keys = %d, want the refusal's key unspent", n)
	}
	// The engine re-sent the owed entry at every stale-entry refusal, so the core does: the report
	// sent again sends the entry's task again (Owe.Resent, which opens no wait and the runner keeps
	// not) and is refused again, keeping nothing more. The engine's send keeps the one start of that
	// entry still queued.
	again := r.apply(stale.Key, workflow.NewReport(0, stale))
	resent := owed
	resent.Resent = true
	againEffects := workflowEffects(again.Effects)
	if len(againEffects) != 2 || againEffects[0].Kind != workflow.EffectOweEntry || againEffects[0].Owe != resent ||
		againEffects[1].Kind != workflow.EffectRefuse || againEffects[1].Refuse.Code != "HANDOFF_STALE_ENTRY" {
		t.Fatalf("the stale report sent again emitted %+v, want the owed entry sent again and the refusal", again.Effects)
	}
	if starts := r.starts(); len(starts) != 1 || starts[0].Entry != 2 {
		t.Fatalf("the outbox holds the starts %+v after the report sent again, want the entry's one start", starts)
	}
	start := r.starts()[0]
	wantRef := record.ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/2", Episode: 1}
	if start.Obligation == nil || *start.Obligation != wantRef || start.ObligationGeneration != 7 || start.OwedEffect != 1 {
		t.Fatalf("the resent entry carries obligation %+v at generation %d and owed effect %d, want original %+v at generation 7",
			start.Obligation, start.ObligationGeneration, start.OwedEffect, wantRef)
	}
	if kept := r.keptIDs(); !reflect.DeepEqual(kept, []core.EffectID{1}) {
		t.Fatalf("kept effects = %v, want the owed-entry detail alone", kept)
	}
}

// A restart between events keeps every owed task: a runner and an adapter built again load the
// task the report owed, and its delivery, applied after the restart, closes its wait as delivered
// and settles it.
func TestARestartBetweenEventsKeepsEveryOwedTask(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	owe := workflowEffects(r.apply(report.Key, workflow.NewReport(0, report)).Effects)[0]
	if restarted := r.apply("restart:boot-2", workflow.NewRestart(0)); len(restarted.Effects) != 0 {
		t.Fatalf("the restart emitted %+v, want nothing", restarted.Effects)
	}
	want := []workflow.Owed{{Effect: owe.ID, Claim: owe.Owe.Claim, Task: "default", Place: 2, Role: "implementer", Entry: 1}}
	if owed := r.load(workflow.NewRestart(0)).Owed; !reflect.DeepEqual(owed, want) {
		t.Fatalf("after the restart the issue owes %+v, want %+v", owed, want)
	}
	delivered := r.apply(workflowcore.DeliveredKey(owe.ID), workflow.NewDelivered(0, owe.ID))
	if effects := workflowEffects(delivered.Effects); len(effects) != 0 {
		t.Fatalf("the delivery emitted workflow effects %+v, want its close consumed into the table", effects)
	}
	r.requireTableEntry(composed.ID{Kind: workflow.ObligationStep, Subject: "LEGION-208/default/2/implementer/1", Episode: int64(owe.ID)}, false)
	if owed := r.load(workflow.NewRestart(0)).Owed; owed != nil {
		t.Fatalf("after the delivery the issue owes %+v, want nothing", owed)
	}
	if kept := r.keptIDs(); len(kept) != 0 {
		t.Fatalf("kept effects = %v, want none after delivery", kept)
	}
}

// A report of the owed step taken before its task's delivery closes the task's wait as advanced,
// and the close settles the owed task the runner kept. The task's pull request stands open at the
// report's commit, since an implementer's completion that no pull request lets move is refused
// (HANDOFF_NO_PULL_REQUEST), so the task moves on and its tester's start is the one owed after it.
func TestAReportTakenBeforeItsTasksDeliverySettlesTheOwedTask(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	owe := workflowEffects(r.apply(report.Key, workflow.NewReport(0, report)).Effects)[0]
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c2"})
	implemented := workflow.Report{Key: "handoff:LEGION-208:7:7:7:implementer:implementing:default:0:1:c2:", Claim: owe.Owe.Claim,
		Role: string(claim.RoleImplementer), Task: "default", Generation: 7, Serving: 7, Entry: 1, Commit: "c2",
		Body: `{"head":"c2"}`, Write: workflow.WriteWritten, Record: "rec-implement", Version: 1, Session: "ses-implementer"}
	got := r.apply(implemented.Key, workflow.NewReport(0, implemented))
	effects := workflowEffects(got.Effects)
	kinds := make([]workflow.EffectKind, len(effects))
	for i, effect := range effects {
		kinds[i] = effect.Kind
	}
	if !slices.Equal(kinds, []workflow.EffectKind{workflow.EffectOweTask, workflow.EffectNotice, workflow.EffectEndStep}) ||
		effects[0].Owe.Role != string(claim.RoleTester) {
		t.Fatalf("the implementer's report emitted workflow effects %+v, want its close consumed into the table and the move on: the tester's owed start, the phase notice and the step's end", effects)
	}
	r.requireTableEntry(composed.ID{Kind: workflow.ObligationStep, Subject: "LEGION-208/default/2/implementer/1", Episode: int64(owe.ID)}, false)
	for _, owed := range r.load(workflow.NewRestart(0)).Owed {
		if owed.Effect == owe.ID {
			t.Fatalf("after the report the issue still owes the implementer's start: %+v", owed)
		}
	}
	if kept := r.keptIDs(); len(kept) != 1 || kept[0] != effects[0].ID {
		t.Fatalf("kept effects = %v, want only the tester's owed start %d after the report", kept, effects[0].ID)
	}
}

// A notice reaches the notice rows of the issue's owner in the kind the core tells it in, with the
// role, the phase, the summary and the topic the core names, else those of the place it is of; a
// report of the step of a task the record holds stopped, which the core reads as held, is refused
// as of no current phase and tells no one.
func TestANoticeReachesTheOwnersNoticeRowsAndAStoppedTasksReportTellsNoOne(t *testing.T) {
	t.Parallel()
	t.Run("a review with no decision is stuck", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Reviewing, nil)
		r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "review", Given: "review"})
		r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c3"})
		reviewer := runOf(t, r.load(workflow.NewRestart(0)), string(claim.RoleReviewer))
		reviewed := workflow.Report{Key: "handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:1:c3:", Claim: reviewer.Claim,
			Role: string(claim.RoleReviewer), Task: "default", Generation: 7, Serving: 7, Entry: 1, Commit: "c3",
			Body: `{"head":"c3"}`, Write: workflow.WriteWritten, Record: "rec-review", Version: 1, Session: "ses-reviewer"}
		got := r.apply(reviewed.Key, workflow.NewReport(0, reviewed))
		effects := workflowEffects(got.Effects)
		// The round answers nothing, so the review-stuck notice is followed by the round's ask (site
		// (ii)), which the runner sends nothing for at once (TestARoundIsNotSentAtOnce).
		if len(effects) != 2 || effects[0].Kind != workflow.EffectNotice || effects[0].Notice.Kind != workflow.NoticeReviewStuck ||
			effects[0].Notice.Topic == "" || effects[0].Notice.Summary == "" || effects[1].Kind != workflow.EffectRound {
			t.Fatalf("the reviewer's report emitted %+v, want the review-stuck notice naming the reviewer's topic and the completion, then the round", got.Effects)
		}
		n := effects[0].Notice
		r.requireNotice(record.Notice{Kind: "review-stuck", Role: claim.RoleReviewer, Phase: phase.Reviewing, Summary: n.Summary, Reason: n.Why, Topic: n.Topic})
	})
	t.Run("a report of the step of a task the record holds stopped is of no current phase", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Held, &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped})
		r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
		tester := runOf(t, r.load(workflow.NewRestart(0)), string(claim.RoleTester))
		late := workflow.Report{Key: "handoff:LEGION-208:7:7:7:tester:testing:default:0:1:c4:pass", Claim: tester.Claim,
			Role: string(claim.RoleTester), Task: "default", Generation: 7, Serving: 7, Entry: 1, Commit: "c4", Verdict: workflow.VerdictPass,
			Body: `{"head":"c4"}`, Write: workflow.WriteWritten, Record: "rec-test", Version: 1, Session: "ses-tester"}
		got := r.apply(late.Key, workflow.NewReport(0, late))
		answer := workflowcore.AnswerOf(got)
		if answer.Refusal == nil || answer.Refusal.Code != "HANDOFF_NOT_CURRENT_PHASE" {
			t.Fatalf("the late report was answered %+v, want 409 HANDOFF_NOT_CURRENT_PHASE: the core reads a task the record holds stopped as held", answer)
		}
		if len(got.Effects) != 1 {
			t.Fatalf("the late report emitted %+v, want the refusal alone", got.Effects)
		}
		if notices := payloads[record.Notice](r, "notice"); len(notices) != 0 {
			t.Fatalf("the late report queued the notices %+v, want none", notices)
		}
	})
}
