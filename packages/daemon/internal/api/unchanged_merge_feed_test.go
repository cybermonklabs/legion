package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var (
	unchangedAt = strings.Repeat("c", 40)
	changedFrom = strings.Repeat("b", 40)
)

func newPlannedFeed(t *testing.T, tasks []record.PlanTask, steps []record.PlanStep) *pullFeed {
	t.Helper()
	return seedPlannedFeed(newPullFeedOn(t), tasks, steps)
}

func seedPlannedFeed(f *pullFeed, tasks []record.PlanTask, steps []record.PlanStep) *pullFeed {
	t := f.t
	t.Helper()
	f.h.recordIssue(record.Issue{Key: feedIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: feedIssue,
		Project: testProject, Title: feedIssue, Phase: phase.Merging, Generation: 1, Status: "in_progress"})
	seedPlan(t, f.h, feedIssue, tasks, steps)
	commitSeed(t, f.h, feedIssue, func(ctx context.Context, tx pgx.Tx) error {
		for _, task := range tasks {
			if task.PassedHead != "" {
				if err := record.NewStore().SetPassedHead(ctx, tx, feedIssue, 1, task.Task, task.PassedHead); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return f
}

func mergingTask(task string, needs ...string) record.PlanTask {
	return record.PlanTask{Task: task, BlockText: "Task " + task + ".", Needs: needs, Merges: true, State: record.TaskRunning,
		Place: record.TaskPlace{Kind: record.PlaceMerge}}
}

func doneInputTask(task string, needs ...string) record.PlanTask {
	return record.PlanTask{Task: task, BlockText: "Task " + task + ".", Needs: needs, DoesNotMerge: true, State: record.TaskDone,
		Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
}

func implementedAndTested(tasks ...string) []record.PlanStep {
	var steps []record.PlanStep
	for _, task := range tasks {
		steps = append(steps, record.PlanStep{Task: task, Position: 1, Role: "implementer", Type: "implementation", Agent: claim.Agent("implementer-" + task)},
			record.PlanStep{Task: task, Position: 2, Role: "tester", Type: "testing", Agent: claim.Agent("tester-" + task)})
	}
	return steps
}

func (f *pullFeed) ranStep(task string, position int, role claim.Role, observed, end string) {
	f.t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	commitSeed(f.t, f.h, feedIssue, func(ctx context.Context, tx pgx.Tx) error {
		if err := startStepRun(ctx, f.t, tx, feedIssue, task, position, roleClaim(f.t, feedIssue, role), 0, at, true); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update step_starts set observed_start_commit = $4 where issue = $1 and task = $2 and (attempt).place = $3 and run = 'open'`,
			feedIssue, task, position, observed); err != nil {
			return err
		}
		return endSeededRuns(ctx, tx, feedIssue)
	})
	if _, err := f.h.store.Pool().Exec(f.t.Context(), `update step_starts set end_commit = $4
		where issue = $1 and task = $2 and (attempt).place = $3
			and (attempt).starts = (select max((attempt).starts) from step_starts where issue = $1 and task = $2 and (attempt).place = $3)`,
		feedIssue, task, position, end); err != nil {
		f.t.Fatalf("end the run of %s at %d at %s: %v", task, position, end, err)
	}
}

func (f *pullFeed) namesPull(task string, number int) {
	f.t.Helper()
	if _, err := f.h.store.Pool().Exec(f.t.Context(), `update step_starts set given_pull_known = true, given_pull_repo = 'acme/widgets', given_pull_number = $3
		where issue = $1 and task = $2`, feedIssue, task, number); err != nil {
		f.t.Fatalf("name pull #%d on the runs of %s: %v", number, task, err)
	}
}

func (f *pullFeed) taskState(task string) record.TaskState {
	f.t.Helper()
	var state record.TaskState
	if err := store.TransactWith(f.t.Context(), f.h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(ctx, tx, feedIssue, 1)
		if err != nil || stored == nil {
			return err
		}
		if found, ok := stored.TaskOf(task); ok {
			state = found.State
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	return state
}

func TestAPlannedMergeOwedByAWholeUnchangedHistoryFinishesWithoutItsMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		seed     func(f *pullFeed)
		finishes bool
	}{
		{name: "every run started and ended at one commit", finishes: true, seed: func(f *pullFeed) {
			f.ranStep("m", 1, claim.RoleImplementer, unchangedAt, unchangedAt)
			f.ranStep("m", 2, claim.RoleTester, unchangedAt, unchangedAt)
		}},
		{name: "no run at all", seed: func(*pullFeed) {}},
		{name: "a changed run before an unchanged one", seed: func(f *pullFeed) {
			f.ranStep("m", 1, claim.RoleImplementer, changedFrom, unchangedAt)
			f.ranStep("m", 2, claim.RoleTester, unchangedAt, unchangedAt)
		}},
		{name: "a run with no observed start", seed: func(f *pullFeed) {
			f.ranStep("m", 1, claim.RoleImplementer, "", unchangedAt)
			f.ranStep("m", 2, claim.RoleTester, unchangedAt, unchangedAt)
		}},
		{name: "an open pull request at a run's commit", seed: func(f *pullFeed) {
			f.ranStep("m", 1, claim.RoleImplementer, unchangedAt, unchangedAt)
			f.ranStep("m", 2, claim.RoleTester, unchangedAt, unchangedAt)
			f.feed(dispatchPull(42, unchangedAt, record.PullRequestOpen, false))
		}},
		{name: "a named pull request Dispatch does not record", seed: func(f *pullFeed) {
			f.ranStep("m", 1, claim.RoleImplementer, unchangedAt, unchangedAt)
			f.ranStep("m", 2, claim.RoleTester, unchangedAt, unchangedAt)
			f.namesPull("m", 77)
		}},
		{name: "a named pull request Dispatch records merged, not protected", seed: func(f *pullFeed) {
			f.ranStep("m", 1, claim.RoleImplementer, unchangedAt, unchangedAt)
			f.ranStep("m", 2, claim.RoleTester, unchangedAt, unchangedAt)
			f.namesPull("m", 77)
			f.feed(dispatchPull(77, changedFrom, record.PullRequestMerged, false))
		}},
		{name: "a pull request merged, not protected, at a run's commit", seed: func(f *pullFeed) {
			f.ranStep("m", 1, claim.RoleImplementer, unchangedAt, unchangedAt)
			f.ranStep("m", 2, claim.RoleTester, unchangedAt, unchangedAt)
			f.feed(dispatchPull(42, unchangedAt, record.PullRequestMerged, false))
		}},
		{name: "a named pull request Dispatch records merged and protected", finishes: true, seed: func(f *pullFeed) {
			f.ranStep("m", 1, claim.RoleImplementer, unchangedAt, unchangedAt)
			f.ranStep("m", 2, claim.RoleTester, unchangedAt, unchangedAt)
			f.namesPull("m", 77)
			f.feed(dispatchPull(77, changedFrom, record.PullRequestMerged, true))
		}},
		{name: "a run at a place its line does not hold", finishes: true, seed: func(f *pullFeed) {
			f.ranStep("m", 1, claim.RoleImplementer, unchangedAt, unchangedAt)
			f.ranStep("m", 2, claim.RoleTester, unchangedAt, unchangedAt)
			f.ranStep("m", 3, claim.RoleTester, changedFrom, unchangedAt)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPlannedFeed(t, []record.PlanTask{mergingTask("m")}, implementedAndTested("m"))
			tc.seed(f)
			f.settle()
			want := record.TaskRunning
			if tc.finishes {
				want = record.TaskDone
			}
			if got := f.taskState("m"); got != want {
				t.Fatalf("task m, explicitly marked to merge, is %s after the settle, want %s", got, want)
			}
			if told := f.noticesOf("needs no merge"); tc.finishes != (told == 1) {
				t.Fatalf("the settle queued %d notices that task m needs no merge, want one exactly when it finishes", told)
			}
		})
	}
}

func TestAnUnchangedMergeWaitsForTheWorkOfEveryTaskItNeeds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		input    string
		finishes bool
	}{
		{name: "the needed task changed its tree and has no merge", input: changedFrom},
		{name: "the needed task changed nothing", input: unchangedAt, finishes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPlannedFeed(t, []record.PlanTask{doneInputTask("a"), mergingTask("m", "a")}, implementedAndTested("a", "m"))
			f.ranStep("a", 1, claim.RoleImplementer, tc.input, unchangedAt)
			f.ranStep("m", 1, claim.RoleImplementer, unchangedAt, unchangedAt)
			f.ranStep("m", 2, claim.RoleTester, unchangedAt, unchangedAt)
			f.settle()
			want := record.TaskRunning
			if tc.finishes {
				want = record.TaskDone
			}
			if got := f.taskState("m"); got != want {
				t.Fatalf("task m is %s after the settle, want %s", got, want)
			}
		})
	}
}

func TestAnUnplannedIssueAtItsMergeNeverFinishesWithoutItsMerge(t *testing.T) {
	t.Parallel()
	f := newPullFeedOn(t)
	f.h.recordIssue(record.Issue{Key: feedIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: feedIssue,
		Project: testProject, Title: feedIssue, Phase: phase.Merging, Generation: 1, Status: "in_progress"})
	f.ranStep("default", 1, claim.RoleImplementer, unchangedAt, unchangedAt)
	f.settle()
	if at := issuePhaseOf(t, f.h, feedIssue); at != phase.Merging {
		t.Fatalf("the unplanned issue with an unchanged run is in %s after the settle, want merging", at)
	}
	if notices := f.noticesOf("needs no merge"); notices != 0 {
		t.Fatalf("the settle told %d notices that the unplanned issue needs no merge, want none", notices)
	}
}

func (f *pullFeed) noticesOf(words string) int {
	f.t.Helper()
	var n int
	if err := f.h.store.Pool().QueryRow(f.t.Context(), `select count(*) from outbox where issue = $1 and kind = 'notice' and payload::text like '%' || $2 || '%'`,
		feedIssue, words).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *pullFeed) openRun(worker liveClaim, task string, place record.TaskPlace, role claim.Role) record.Run {
	f.t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
	var open record.Run
	commitSeed(f.t, f.h, feedIssue, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, err := records.StartRun(ctx, tx, storedTaskID(f.t, tx, records, feedIssue, 1, task), place, record.RunStart{Claim: worker.token, StartedAt: at,
			Entry: record.RunEntry{Entry: 1, Task: "Work " + task + "."}, Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{ID: "00000000-0000-4000-8000-000000000401", Task: task, Step: place.Position, Kind: place.Kind,
					Agent: string(worker.token), Generation: 1, StartedAt: &at}
			}}); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: feedIssue, Role: role, StepTask: task, StepPlace: place.Position, Claim: worker.token}); err != nil {
			return err
		}
		runs, err := records.OpenRuns(ctx, tx, []string{feedIssue})
		for _, run := range runs {
			if run.Ref.Task().String() == task && run.Ref.Kind() == place.Kind && run.Ref.Position() == place.Position {
				open = run
			}
		}
		return err
	})
	return open
}

func TestAnUnchangedTaskEnteringItsMergeFinishesWithoutStartingAMerger(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		start    string
		finishes bool
	}{
		{name: "every step run unchanged", start: unchangedAt, finishes: true},
		{name: "the implementation changed its tree", start: changedFrom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			retro := mergingTask("m")
			retro.Place = record.TaskPlace{Kind: record.PlaceRetro}
			f := newPlannedFeed(t, []record.PlanTask{retro}, implementedAndTested("m"))
			f.ranStep("m", 1, claim.RoleImplementer, tc.start, unchangedAt)
			f.ranStep("m", 2, claim.RoleTester, unchangedAt, unchangedAt)
			implementer := newLiveClaim(t, f.h, feedIssue, claim.RoleImplementer)
			run := f.openRun(implementer, "m", record.TaskPlace{Kind: record.PlaceRetro}, claim.RoleImplementer)
			rating, why := 4, "The plan fit the work."
			f.prepareAs(implementer, run, report.Facts{Summary: "retro", Commit: unchangedAt, Rating: &rating, RatingReason: &why}, 1)
			status, reason := f.report(implementer.token)
			want, starts := record.TaskDone, 0
			if !tc.finishes {
				want, starts = record.TaskRunning, 1
			}
			if status != report.Applied || f.taskState("m") != want || f.starts(claim.RoleMerger) != starts {
				t.Fatalf("the retro's report answered %q (%q) and left task m %s with %d merger starts, want applied, %s and %d",
					status, reason, f.taskState("m"), f.starts(claim.RoleMerger), want, starts)
			}
		})
	}
}

// settleEffects keeps the effects of each settle by its event key, so a retried transaction counts once.
type settleEffects struct {
	workflowcore.EventsRunner
	byKey map[string][]composed.WorkflowEffect
}

func (s *settleEffects) ApplyIn(ctx context.Context, tx pgx.Tx, subject, key string, e composed.WorkflowEvent) (corerun.Result[composed.WorkflowEffect], error) {
	result, err := s.EventsRunner.ApplyIn(ctx, tx, subject, key, e)
	s.byKey[key] = result.Effects
	return result, err
}

// entersVerifying counts the core's moves of the issue into verifying: those of settles, and those its
// spent events keep, such as a report's.
func (f *pullFeed) entersVerifying(settles *settleEffects) int {
	f.t.Helper()
	var n int
	if err := f.h.store.Pool().QueryRow(f.t.Context(), `select count(*) from core_events e, jsonb_array_elements(e.effects) f
		where e.core = $1 and e.subject = $2 and f->'Workflow'->>'Kind' = $3`, workflowcore.Name, feedIssue, string(coreworkflow.EffectEnterVerifying)).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	for _, effects := range settles.byKey {
		for _, effect := range effects {
			if effect.Workflow.Kind == coreworkflow.EffectEnterVerifying {
				n++
			}
		}
	}
	return n
}

func TestAnIssueWhoseOnlyPlannedMergeFinishesUnchangedEntersVerifyingOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		retro bool
	}{
		{name: "at a settle"},
		{name: "as the retro's report moves it into its merge", retro: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := mergingTask("m")
			if tc.retro {
				m.Place = record.TaskPlace{Kind: record.PlaceRetro}
			}
			f := newPlannedFeed(t, []record.PlanTask{m}, implementedAndTested("m"))
			adapter := workflowcore.New(record.NewStore(), f.engine)
			settles := &settleEffects{EventsRunner: workflowcore.Runner(nil, adapter).WithClock(f.engine), byKey: map[string][]composed.WorkflowEffect{}}
			f.events = workflowcore.NewEvents(settles, adapter)
			commitSeed(t, f.h, feedIssue, func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				if err := records.StopTask(ctx, tx, storedTaskID(t, tx, records, feedIssue, 1, plan.DefaultTask), "the plan replaced it"); err != nil {
					return err
				}
				return records.DeleteTasks(ctx, tx, feedIssue, 1, []string{plan.DefaultTask})
			})
			f.ranStep("m", 1, claim.RoleImplementer, unchangedAt, unchangedAt)
			f.ranStep("m", 2, claim.RoleTester, unchangedAt, unchangedAt)
			if tc.retro {
				implementer := newLiveClaim(t, f.h, feedIssue, claim.RoleImplementer)
				run := f.openRun(implementer, "m", record.TaskPlace{Kind: record.PlaceRetro}, claim.RoleImplementer)
				rating, why := 4, "The plan fit the work."
				f.prepareAs(implementer, run, report.Facts{Summary: "retro", Commit: unchangedAt, Rating: &rating, RatingReason: &why}, 1)
				if status, reason := f.report(implementer.token); status != report.Applied {
					t.Fatalf("the retro's report answered %q (%q), want applied", status, reason)
				}
			} else {
				f.settle()
			}
			stands := func(after string) {
				t.Helper()
				at, state, enters, starts := issuePhaseOf(t, f.h, feedIssue), f.taskState("m"), f.entersVerifying(settles), f.starts(claim.RoleMerger)
				if at != phase.Verifying || state != record.TaskDone || enters != 1 || starts != 0 {
					t.Fatalf("%s the issue is in %s with task m %s, %d moves into verifying and %d merger starts; want verifying, done, one move and no merger",
						after, at, state, enters, starts)
				}
			}
			stands("after task m finished without its merge")
			f.settle()
			stands("after another settle")
		})
	}
}
