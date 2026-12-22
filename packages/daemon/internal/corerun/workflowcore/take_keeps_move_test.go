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
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
)

// A move into the merge over a pull request GitHub already merged as the issue's own takes that
// merge through the engine's move also where the step emits, before the take, a carrier that runs
// the apply's queued starts: here the ancestry read the core asks of a passed task (finishAttested,
// at the head of the merge's gate), whose carrier is not early and so runs the queued starts first
// (Core.Carry). Save leaves the move into the merge to the take (save.go's deferMove); the take
// finds that move still left to it, so no merger starts, the merge step's record is written whole
// once, and the task stands at its merge.
//
// The fault it catches is the queued starts writing every move Save left (runStarts), the take's
// move among them, before the take's carrier claims it: the take then finds no move left and the
// apply fails ("the step moved the task into its merge place in no move Save left", Core.takeMerge).
// TestAMergeAlreadyMadeIsTakenAtTheMoveIntoMerging is the same step with the take alone.
func TestAMergeAlreadyMadeIsTakenBehindACarrierThatRunsTheQueuedStarts(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting, nil)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestMerged, HeadSHA: "m1"})
	s := r.load(workflow.Event{})
	merger := s.Tasks[0].Line[6].Claim
	r.carry("take-behind-a-read", func(s *workflow.State) { s.Tasks[0].At, s.Tasks[0].State = 7, workflow.TaskVerifying },
		workflow.Effect{Kind: workflow.EffectReadInputs, Inputs: workflow.ReadInputs{Task: "default", Attempt: 1, Position: 5, Entry: 1}},
		workflow.Effect{Kind: workflow.EffectTakeMerge, Step: workflow.StepRecord{Task: "default", Place: 7, Role: "merger", Claim: merger},
			Merge: workflow.PullRequestKey{Repo: "sjawhar/legion", Number: 42}})
	for _, start := range r.starts() {
		if start.Role == claim.RoleMerger {
			t.Fatalf("the outbox holds the merger's start %+v, want none: nobody runs a merge already made", start)
		}
	}
	var merged int
	for _, write := range payloads[record.StepRecord](r, record.StepRecord{}.OutboxKind()) {
		if write.Kind == string(record.PlaceMerge) && write.Result != nil {
			merged++
		}
	}
	if merged != 1 {
		t.Errorf("the merge step's ended records = %d, want its record written whole once", merged)
	}
	if task := r.load(workflow.Event{}).Tasks[0]; task.At != 7 || task.State != workflow.TaskVerifying && task.State != workflow.TaskDone {
		t.Errorf("the task stands at place %d, %s; want its merge, place 7, verifying or done", task.At, task.State)
	}
}

// heldAtItsMerge is the rig of an issue whose one task, default, is held for its children at its
// merge on the line of the retro beside the merge (an attesting run), in a tree the workflow runs,
// with nothing beneath it and its own pull request #42 merged to main, so a settle releases the task
// into its merge, which takes that merge (the core's releaseHeldRetro). Where overRun, a run of the
// reviewer at its step stands open, over since the task stands in no step, so the same settle ends
// it (endOverRuns).
func heldAtItsMerge(t *testing.T, overRun bool) *rig {
	t.Helper()
	r := newRig(t, phase.Admitted, nil)
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.facts, func(ctx context.Context, tx pgx.Tx) error {
		_, err := treelifecycle.Open(ctx, tx, project, issueKey, treelifecycle.AuthorityWorkflow)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.MarkRunStarted(ctx, tx, issueKey, 7, issueKey, epoch.Add(-time.Hour), true); err != nil {
			return err
		}
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		issue.Hold = &record.Hold{From: phase.Merging, Reason: record.HoldForChildren}
		_, err = recordtest.SeedAt(ctx, tx, records, *issue, phase.Held)
		return err
	})
	r.seedPullRequest(record.PullRequest{State: record.PullRequestMerged, HeadSHA: "m1"})
	if !overRun {
		return r
	}
	line := r.load(workflow.Event{}).Tasks[0].Line
	at := slices.IndexFunc(line, func(step workflow.LineStep) bool { return step.Role == string(claim.RoleReviewer) })
	if at < 0 {
		t.Fatalf("the task's line %+v holds no reviewer's step", line)
	}
	reviewer, position := claim.Token(line[at].Claim), at+1
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		task, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "default")
		if err != nil {
			return err
		}
		started := epoch.Add(-30 * time.Minute)
		_, err = records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.RunStart{Claim: reviewer,
			StartedAt: started, Entry: record.RunEntry{Entry: 1, Task: "Review default."}, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: engine.StepID(issueKey, 7, ref.Place(), ref.Starts()), Task: "default", Step: position,
					Kind: record.PlaceStep, Role: string(claim.RoleReviewer), Agent: string(reviewer), Generation: 7, StartedAt: &started}
			}})
		return err
	})
	return r
}

// A task held for its children at its merge, on the line of the retro beside the merge, whose own
// pull request merged to main, is released by the settle once nothing holds it, and the release
// takes that merge: no merger starts and the task stands at its merge, verifying or done. Save
// leaves the release, a move into verifying, to the take (deferRelease), which claims it.
//
// The fault it catches is the queued starts making that release before the take's carrier claims
// it: the settle ends an over run first (endOverRuns), whose carrier runs the queued starts
// (Core.endOverRun), and a release kept as a move into running is made there, so the take finds no
// move left and the apply fails ("the step moved the task into its merge place in no move Save
// left", Core.takeMerge). The control settles the same task with no over run, where nothing runs the
// queued starts ahead of the take.
func TestAHeldTasksReleaseTakesItsMergeBehindTheEndOfAnOverRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		overRun bool
	}{
		{name: "an over run ends in the same settle", overRun: true},
		{name: "control: no over run", overRun: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := heldAtItsMerge(t, tc.overRun)
			s := r.load(workflow.NewSettle(ms(epoch)))
			task := s.Tasks[0]
			merge := int64(len(task.Line))
			open := 0
			if tc.overRun {
				open = 1
			}
			if task.State != workflow.TaskHeldForChildren || task.At != merge || task.Line[merge-1].Phase != workflow.Merging ||
				slices.ContainsFunc(task.Line, func(step workflow.LineStep) bool { return step.Phase == workflow.Retro }) ||
				task.PullState != workflow.PullRequestMerged || s.CloseHeld || s.OutOfWorkflow || s.Lingers || s.TreeWaits ||
				len(s.OpenRuns) != open {
				t.Fatalf("the settle loads task %+v, close held %t, out of the workflow %t, lingers %t, tree waits %t, open runs %+v; want it held for its children at its merge on the line of the retro beside the merge, its own pull request merged, the close free, its tree running and %d open run: this case proves nothing",
					task, s.CloseHeld, s.OutOfWorkflow, s.Lingers, s.TreeWaits, s.OpenRuns, open)
			}
			r.apply("settle", workflow.NewSettle(ms(epoch)))
			for _, start := range r.starts() {
				if start.Role == claim.RoleMerger {
					t.Fatalf("the outbox holds the merger's start %+v, want none: nobody runs a merge already made", start)
				}
			}
			if after := r.load(workflow.Event{}).Tasks[0]; after.At != merge || after.State != workflow.TaskVerifying && after.State != workflow.TaskDone {
				t.Errorf("the task stands at place %d, %s; want its merge, place %d, verifying or done", after.At, after.State, merge)
			}
			if n := r.count(`select count(*) from step_starts where issue = $1 and role = 'reviewer' and run = 'open'`, issueKey); n != 0 {
				t.Errorf("the reviewer's open runs = %d, want none: the settle ends the over run", n)
			}
		})
	}
}

// The release of the task held at its merge takes the merge also behind a carrier that is not early:
// here an ancestry read (read_inputs) the step emits ahead of the take, whose carrier runs the
// queued starts first (Core.Carry). The release Save left to the take is still there for it, so no
// merger starts and the task stands at its merge. Without deferRelease's state the queued starts
// make the release first and the take fails, as behind the end of an over run.
func TestAHeldTasksReleaseTakesItsMergeBehindARead(t *testing.T) {
	t.Parallel()
	r := heldAtItsMerge(t, false)
	line := r.load(workflow.Event{}).Tasks[0].Line
	merge := int64(len(line))
	r.carry("release-behind-a-read", func(s *workflow.State) { s.Tasks[0].State = workflow.TaskVerifying },
		workflow.Effect{Kind: workflow.EffectReadInputs, Inputs: workflow.ReadInputs{Task: "default", Attempt: 1, Position: 4, Entry: 1}},
		workflow.Effect{Kind: workflow.EffectTakeMerge, Step: workflow.StepRecord{Task: "default", Place: merge, Role: "merger", Claim: line[merge-1].Claim},
			Merge: workflow.PullRequestKey{Repo: "sjawhar/legion", Number: 42}})
	for _, start := range r.starts() {
		if start.Role == claim.RoleMerger {
			t.Fatalf("the outbox holds the merger's start %+v, want none: nobody runs a merge already made", start)
		}
	}
	if task := r.load(workflow.Event{}).Tasks[0]; task.At != merge || task.State != workflow.TaskVerifying && task.State != workflow.TaskDone {
		t.Errorf("the task stands at place %d, %s; want its merge, place %d, verifying or done", task.At, task.State, merge)
	}
}

// A move into verifying that no take of a merge claims fails the apply, naming the task and its
// place: runStarts leaves such a move for the take's claim, so where no take claims it the move is
// written by no one, and the apply must not commit as though it were. The step here moves the task
// from the owner's acceptance into its merge, verifying, and emits no take_merge.
func TestAMoveIntoVerifyingNoTakeClaimsFailsTheApply(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting, nil)
	before := r.load(workflow.Event{}).Tasks[0]
	_, err := r.scripted(func(s *workflow.State) { s.Tasks[0].At, s.Tasks[0].State = 7, workflow.TaskVerifying }).
		Apply(r.t.Context(), issueKey, "unclaimed-verifying", workflowcore.Event(issueKey, workflow.Event{}))
	if err == nil || !strings.Contains(err.Error(), "task default") || !strings.Contains(err.Error(), "place 7") {
		t.Fatalf("the apply answered %v, want it failed naming task default and place 7", err)
	}
	if task := r.load(workflow.Event{}).Tasks[0]; task.At != before.At || task.State != before.State {
		t.Errorf("the task stands at place %d, %s after the failed apply; want place %d, %s, as before it", task.At, task.State, before.At, before.State)
	}
}

func TestALoadedRetroRunNeverStandsAtANumberedStepPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		besideMerge bool
		wantRetro   int64
	}{
		{name: "retro appended to the line", wantRetro: 4},
		{name: "retro of no phase beside the merge", besideMerge: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted, nil)
			const implementer = claim.Token("legion-legion-legion-208-implementer")
			const tester = claim.Token("legion-legion-legion-208-tester")
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				if err := putContractPlan(ctx, tx, false,
					contractTask{id: "default", roles: []string{"implementer", "tester", "reviewer"}}); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `update plan_steps set together = true where issue = $1
					and generation = 7 and task = 'default' and position = 3`, issueKey); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "default", contractStep(2), record.TaskRunning); err != nil {
					return err
				}
				if err := records.MarkRunStarted(ctx, tx, issueKey, 7, issueKey, epoch.Add(-time.Hour), tc.besideMerge); err != nil {
					return err
				}
				if err := records.MarkRetroStarted(ctx, tx, issueKey, 7, epoch); err != nil {
					return err
				}
				if err := records.OpenRetroAfterClose(ctx, tx, issueKey, 7, issueKey, epoch, epoch.Add(time.Hour), implementer, 2); err != nil {
					return err
				}
				id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "default")
				if err != nil {
					return err
				}
				for _, seed := range []struct {
					place record.TaskPlace
					role  claim.Role
					token claim.Token
					entry int64
				}{
					{contractStep(2), claim.RoleTester, tester, 1},
					{record.TaskPlace{Kind: record.PlaceRetro}, claim.RoleImplementer, implementer, 2},
				} {
					if _, err := records.StartRun(ctx, tx, id, seed.place, record.RunStart{
						Claim: seed.token, StartedAt: epoch, Entry: record.RunEntry{Entry: seed.entry, Task: "Work"},
						Record: func(ref record.StepRef) record.StepRecord {
							return record.StepRecord{ID: engine.StepID(issueKey, 7, ref.Place(), ref.Starts()), Task: "default",
								Step: seed.place.Position, Kind: seed.place.Kind, Role: string(seed.role)}
						},
					}); err != nil {
						return err
					}
				}
				return nil
			})
			s := r.load(workflow.NewSettle(ms(epoch)))
			if len(s.Tasks) != 1 || len(s.Tasks[0].Line) < 3 || !s.Tasks[0].Line[2].Together {
				t.Fatalf("the fixture did not load its numbered tester/reviewer join: %+v", s.Tasks)
			}
			wantRetro := workflow.OpenRun{Task: "default", Place: tc.wantRetro, Generation: 7,
				Claim: string(implementer), Role: workflow.Implementer, Entry: 2, RetroOpen: true}
			wantStep := workflow.OpenRun{Task: "default", Place: 2, Generation: 7,
				Claim: string(tester), Role: workflow.Tester, Entry: 1}
			if len(s.OpenRuns) != 2 || !slices.Contains(s.OpenRuns, wantStep) || !slices.Contains(s.OpenRuns, wantRetro) {
				t.Fatalf("loaded runs = %+v, want one numbered step %+v and one open retro %+v", s.OpenRuns, wantStep, wantRetro)
			}
		})
	}
}
