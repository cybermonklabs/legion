package record

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// seededAt is the moment the default plan seedAt writes is given at, and the moment its first run
// starts; each later run starts a minute after the one before.
var seededAt = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// seededStop is the reason seedAt stops a task for, where it seeds a stop's hold.
const seededStop = "the owner stopped the task"

// seedAt writes issue into the record standing at at, in a state the daemon can reach, and answers
// issue as written: its Phase at, its Hold issue's own where at is held and none otherwise, and its
// OwnState as seedAt wrote it. The daemon computes where an issue stands from its runs and plan
// rows, its own state (Issue.OwnState), its wait on a person, its wait on its children and its
// holds, never from issues.phase, so a working phase with no plan rows cannot be written
// (dispatch://INFRA-4113/comment/4ae45e78-e0f6-410e-97ea-fed77754e35b): every test that needs an
// issue at a phase seeds it here.
//
//   - admitted and done stand with no plan rows, on the issue's own state (admitted or done, where
//     issue names none), and awaiting_person on its wait on a person (issue.Awaiting, which it
//     requires), over the admitted of a run with no plan rows: seedAt writes no plan for them.
//   - Every other phase stands on plan rows. Where issue's generation has none, seedAt writes the
//     default plan of today's line: version 0 of the source default, with the one task default and
//     the default steps (TodaysSteps), each step's agent named as the workflow names it
//     (NameAgents).
//   - Where the plan's one task is the task default and walks today's line (phase.Order), seedAt
//     puts it where at stands: waiting at no act for admitted and awaiting_person; running at at's
//     place for a phase of the line, and at the place of the start its wait holds for
//     awaiting_children (issue.ChildrenWait, which it requires); held at the place of the hold's
//     phase for held, for the hold's reason (issue.Hold, which it requires), or stopped there for a
//     stop (HoldTaskStopped); and done at its merge for verifying, with the issue's own state
//     verifying, and for done. A task it puts at a place takes its branch as its first start gives
//     it (AssignTaskBranch: the issue's own), so a pull request on that branch is the task's. Its
//     runs stand as its walk left them, each by the claim the start of its place names (the role
//     that works the place, PlaceRole, in issue's project) and with no entry: an ended run of each
//     place before the task's, of every place for a done task, and of the task's own place for a
//     stop; and, at a working phase and under a hold of the task, the open run of the task's own
//     place, which the entry into the phase opens (workflow's enter, startStep) and a hold keeps
//     open, where no open run of that place stands. At awaiting_children the task's place has no
//     run: the wait holds the start that opens it. Each other open run of the task at the
//     generation is ended, as the next start settles it (workflow's settleStart). A plan of the
//     test's own, which holds another task, is left as the test wrote it: the test writes where its
//     tasks stand and their runs.
//   - It writes the issue with the copy of where it stands through PutStanding, the one write of
//     that copy: at, with issue's hold where at is held.
//
// It writes in tx, the caller's transaction, so a test seeds and reads in one transaction.
func seedAt(t *testing.T, tx pgx.Tx, issue Issue, at phase.Phase) Issue {
	t.Helper()
	ctx := context.Background()
	switch at {
	case phase.Admitted, phase.Done:
		if issue.OwnState == IssueStateNone {
			issue.OwnState = IssueState(at)
		}
	case phase.AwaitingPerson:
		if issue.Awaiting == nil {
			t.Fatalf("seed %s at %s: it names no wait on a person, and only that wait stands an issue there", issue.Key, at)
		}
	case phase.Verifying:
		if issue.OwnState == IssueStateNone {
			issue.OwnState = IssueVerifying
		}
	}
	seedTodaysTask(t, ctx, tx, issue, at)
	var hold *Hold
	if at == phase.Held {
		hold = issue.Hold
	}
	if err := NewStore().PutStanding(ctx, tx, issue, PhaseCopy{Phase: at, Hold: hold}); err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, at, err)
	}
	issue.Phase, issue.Hold = at, hold
	return issue
}

// standsWithNoPlanRows says whether an issue stands at p with no plan rows, on its own state or
// its wait on a person alone (seedAt): admitted, awaiting_person and done.
func standsWithNoPlanRows(p phase.Phase) bool {
	return p == phase.Admitted || p == phase.AwaitingPerson || p == phase.Done
}

// seedTodaysTask is seedAt's write of the plan rows and the runs of issue standing at at: the
// default plan of today's line where issue's generation has none and at is a phase that stands on
// plan rows, and the task default of today's line, where the plan holds it alone, put where at
// stands, with an ended run of each place before its own.
func seedTodaysTask(t *testing.T, ctx context.Context, tx pgx.Tx, issue Issue, at phase.Phase) {
	t.Helper()
	records := NewStore()
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, at, err)
	}
	if stored == nil {
		if standsWithNoPlanRows(at) {
			return
		}
		steps := slices.Clone(TodaysSteps)
		for i := range steps {
			steps[i].Issue, steps[i].Generation = issue.Key, issue.Generation
		}
		version := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: PlanSourceDefault, GivenAt: seededAt}
		task := PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: plan.DefaultTask, BlockText: "The project's default steps.",
			StepsByDefault: true, State: TaskWaiting}
		if err := records.PutPlan(ctx, tx, version, []PlanTask{task}, NameAgents(nil, steps, nil)); err != nil {
			t.Fatalf("seed %s at %s: %v", issue.Key, at, err)
		}
		if stored, err = records.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			t.Fatalf("seed %s at %s: %v", issue.Key, at, err)
		}
	}
	steps := stored.Steps[plan.DefaultTask]
	if len(stored.Tasks) != 1 || stored.Tasks[0].Task != plan.DefaultTask || !slices.Equal(Line(steps, true), phase.Order) {
		return
	}
	if at == phase.Admitted || at == phase.AwaitingPerson {
		must(t, records.MoveTask(ctx, tx, issue.Key, issue.Generation, plan.DefaultTask, TaskPlace{}, TaskWaiting))
		return
	}
	from, state := at, TaskRunning
	switch at {
	case phase.Held:
		if issue.Hold == nil {
			t.Fatalf("seed %s at %s: it names no hold", issue.Key, at)
		}
		from = issue.Hold.From
	case phase.AwaitingChildren:
		if issue.ChildrenWait == nil {
			t.Fatalf("seed %s at %s: it names no wait on its children", issue.Key, at)
		}
		from = issue.ChildrenWait.Start
	case phase.Verifying, phase.Done:
		from, state = phase.Merging, TaskDone
	}
	place, ok := PlaceOn(phase.Order, from)
	if !ok {
		t.Fatalf("seed %s at %s: no task of today's line stands at %s", issue.Key, at, from)
	}
	must(t, records.MoveTask(ctx, tx, issue.Key, issue.Generation, plan.DefaultTask, place, state))
	if _, err := records.AssignTaskBranch(ctx, tx, issue.Key, issue.Generation, plan.DefaultTask); err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, at, err)
	}
	if at == phase.Held {
		if issue.Hold.Reason == HoldTaskStopped {
			must(t, records.StopTask(ctx, tx, issue.Key, issue.Generation, plan.DefaultTask, seededStop))
		} else {
			must(t, records.HoldTask(ctx, tx, issue.Key, issue.Generation, plan.DefaultTask, issue.Hold.Reason))
		}
	}
	places := make([]TaskPlace, 0, len(steps)+2)
	for _, step := range steps {
		places = append(places, TaskPlace{Kind: PlaceStep, Position: step.Position})
	}
	places = append(places, TaskPlace{Kind: PlaceRetro}, TaskPlace{Kind: PlaceMerge})
	project := issue.Project
	if project == "" {
		project = claim.ProjectOfKey(issue.Key)
	}
	tokens, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, at, err)
	}
	// The run of the task's own place stays open where the issue entered its phase and the run
	// goes on: at a working phase, whose entry opened it (workflow's enter, startStep), and under a
	// hold of the task, which keeps it open. A stop ended it, a wait on the children holds the
	// start that would open it, a hold for the children starts no retro (workflow's
	// StartHeldRetro starts it once nothing holds it), and a done task ended every run.
	stopped := at == phase.Held && issue.Hold.Reason == HoldTaskStopped
	forChildren := at == phase.Held && issue.Hold.Reason == HoldForChildren
	open := state == TaskRunning && at != phase.AwaitingChildren && !stopped && !forChildren
	runs, err := records.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, at, err)
	}
	for _, run := range runs {
		if run.Ref.Generation() == issue.Generation && run.Ref.Task().String() == plan.DefaultTask && (!open || run.Ref.Place() != place.StepPlace(plan.DefaultTask)) {
			if _, ended, err := records.EndRun(ctx, tx, run.Ref); err != nil || !ended {
				t.Fatalf("end the run %s left open before the seed of %s at %s = %t, %v", run.Ref.describe(), issue.Key, at, ended, err)
			}
		}
	}
	for i, ran := range places {
		mark := seededAt.Add(time.Duration(i) * time.Minute)
		switch {
		case ran.Rank() < place.Rank() || state == TaskDone:
			seedRun(t, ctx, tx, issue, tokens, ran, steps, mark, false)
		case ran == place && open:
			seedRun(t, ctx, tx, issue, tokens, ran, steps, mark, true)
		case ran == place && stopped:
			seedRun(t, ctx, tx, issue, tokens, ran, steps, mark, false)
		}
	}
}

// seedRun writes a run of place of the task default of issue at its generation, at at, by the claim
// of the role that works the place (PlaceRole over steps) in project, as the start of that place
// names it (workflow's stepClaim), with no entry. An open run (open) is started where the place
// has no open run at that generation, as the entry into the place's phase opens it; an ended run is
// started and ended where the place has no run at that generation at all.
func seedRun(t *testing.T, ctx context.Context, tx pgx.Tx, issue Issue, project string, place TaskPlace, steps []PlanStep, at time.Time, open bool) {
	t.Helper()
	var ran bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from step_starts where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5
		and (not $6::boolean or run = 'open'))`,
		issue.Key, int64(issue.Generation), plan.DefaultTask, place.Kind, place.Position, open).Scan(&ran); err != nil {
		t.Fatalf("seed the runs of %s: %v", issue.Key, err)
	}
	if ran {
		return
	}
	step, _ := StepAt(steps, place)
	role := PlaceRole(place.Kind, step)
	token, err := claim.NewToken(project, issue.Key, role)
	if err != nil {
		t.Fatalf("seed the run of %s at %s %d: %v", issue.Key, place.Kind, place.Position, err)
	}
	records := NewStore()
	run, err := records.StartRun(ctx, tx, issue.Key, place.StepPlace(plan.DefaultTask), RunStart{Claim: token, Generation: issue.Generation, StartedAt: at,
		Record: func(ref StepRef) StepRecord {
			return StepRecord{ID: fmt.Sprintf("seeded %s %s %d %d", issue.Key, place.Kind, place.Position, ref.Starts()), Task: plan.DefaultTask,
				Step: place.Position, Kind: place.Kind, Role: string(role), Type: string(step.Type), Agent: string(token), Generation: issue.Generation, StartedAt: &at}
		}})
	if err != nil {
		t.Fatalf("seed the run of %s at %s %d: %v", issue.Key, place.Kind, place.Position, err)
	}
	if open {
		return
	}
	if _, ended, err := records.EndRun(ctx, tx, run.Ref); err != nil || !ended {
		t.Fatalf("end the seeded run of %s at %s %d = %t, %v; want it ended", issue.Key, place.Kind, place.Position, ended, err)
	}
}
