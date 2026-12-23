package workflowcore_test

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAMoveIntoAStepThatWaitsForItsJoinIsSavesToWrite(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, false,
			contractTask{id: "input", roles: []string{"implementer"}},
			contractTask{id: "default", needs: []string{"input"}, roles: []string{"planner", "implementer"}}); err != nil {
			return err
		}
		return putContractTasks(ctx, tx, record.PlanTask{Task: "input", Place: contractStep(1), State: record.TaskDone})
	})
	r.carry("join", func(s *workflow.State) {
		for i, task := range s.Tasks {
			if task.ID == "default" {
				s.Tasks[i].At, s.Tasks[i].State, s.Tasks[i].Wait, s.Tasks[i].JoinAttempt = 2, workflow.TaskRunning, workflow.WaitJoin, 1
			}
		}
	}, workflow.Effect{Kind: workflow.EffectJoin, Join: workflow.Join{Task: "default", Attempt: 1, Role: "implementer", Place: 2,
		Phase: workflow.Implementing, From: workflow.Planning}})
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and generation = 7 and task = 'default'
		and state = 'running' and running_kind = 'step' and position = 2 and step_wait = 'join' and join_attempt = 1`, issueKey); n != 1 {
		t.Fatalf("dependent tasks running at step 2 and waiting for their first join = %d, want 1", n)
	}
	if n := r.count(`select count(*) from outbox where issue = $1 and kind = 'task_branch'
		and payload->>'task' = 'default' and payload->>'attempt' = '1'`, issueKey); n != 1 {
		t.Fatalf("queued first joins of the dependent task = %d, want 1", n)
	}
}

func TestADeferredReturnKeepsAMixedSettleFromTellingTheArchitectWorkFinished(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		returns     bool
		wantA       workflow.TaskState
		wantPlace   int64
		wantNotices int
	}{
		{name: "with a deferred return", returns: true, wantA: workflow.TaskRunning, wantPlace: 1, wantNotices: 0},
		{name: "without a return", wantA: workflow.TaskPassed, wantPlace: 2, wantNotices: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Testing, nil)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				if err := records.DeletePlan(ctx, tx, issueKey, 7); err != nil {
					return err
				}
				if err := putContractPlan(ctx, tx, true,
					contractTask{id: "a", roles: []string{"implementer", "tester"}},
					contractTask{id: "b", roles: []string{"implementer", "tester"}},
					contractTask{id: "merge", needs: []string{"a", "b"}, roles: []string{"implementer"}},
				); err != nil {
					return err
				}
				if err := putContractTasks(ctx, tx,
					record.PlanTask{Task: "a", Place: contractStep(2), State: record.TaskPassed, PassedHead: "head-a"},
					record.PlanTask{Task: "b", Place: contractStep(2), State: record.TaskPassed, PassedHead: "head-b"},
					record.PlanTask{Task: "merge", Place: contractMerge, State: record.TaskDone, PassedHead: "head-merge"},
				); err != nil {
					return err
				}
				read := record.ReadAnswered(map[string]string{record.HeadReadKey("a"): "head-a"}, "a", nil)
				if err := records.SetJoinedHeads(ctx, tx, issueKey, 7, "a", "head-a", read); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "b", contractStep(2), record.TaskRunning); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `update issues set next_change = generation where key = $1`, issueKey)
				return err
			})

			runner := r.scripted(func(s *workflow.State) {
				if !s.Attests || len(s.Tasks) != 3 || s.Tasks[0].ID != "a" || s.Tasks[0].State != workflow.TaskPassed ||
					s.Tasks[1].ID != "b" || s.Tasks[1].State != workflow.TaskRunning || s.Tasks[2].State != workflow.TaskDone {
					t.Fatalf("loaded attestation mode %t and tasks %+v, want passed a, running b and a done merge", s.Attests, loadedTasks(*s))
				}
				if tc.returns {
					s.Tasks[0].At, s.Tasks[0].State = 1, workflow.TaskRunning
				}
				s.Tasks[1].State = workflow.TaskDone
			})
			if _, err := runner.Apply(t.Context(), issueKey, "mixed-settle", workflowcore.Event(issueKey, workflow.NewSettle(0))); err != nil {
				t.Fatal(err)
			}

			if got := loadedTasks(r.load(workflow.Event{})); len(got) != 3 ||
				got[0].id != "a" || got[0].state != tc.wantA || got[0].at != tc.wantPlace ||
				got[1].id != "b" || got[1].state != workflow.TaskDone {
				t.Fatalf("tasks after the settle = %+v, want a %s at step %d and b done", got, tc.wantA, tc.wantPlace)
			}
			notices, finished := 0, 0
			for _, notice := range payloads[record.Notice](r, record.OutboxKindNotice) {
				if notice.Kind != "next-change" {
					continue
				}
				notices++
				if notice.Role == claim.RoleArchitect && strings.Contains(notice.Reason, "finished without opening a pull request") {
					finished++
				}
			}
			if notices != tc.wantNotices || finished != tc.wantNotices {
				t.Errorf("next-change notices after the settle = %d, finished-work notices to the architect = %d, want %d of each",
					notices, finished, tc.wantNotices)
			}
		})
	}
}

func TestAReportOfNoCommitAndNoRecordStartsTheNextStep(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	r.seedEntry(claim.RolePlanner, record.RunEntry{Entry: 1, Task: "plan", Given: "plan"})
	r.completed(record.PhaseRow{Role: claim.RolePlanner, Claim: "legion-legion-legion-208-planner", StepPlace: 1, Summary: "planned",
		HandoffVersion: 1, Verdict: workflow.VerdictPass})
	implementer := r.load(workflow.Event{}).Tasks[0].Line[1].Claim
	owe := workflow.Owe{Claim: implementer, Role: "implementer", Task: "default", Place: 2, Phase: workflow.Implementing, Entry: 1,
		Report: workflow.Handoff{Version: 1, Role: "planner", Verdict: workflow.VerdictPass, Summary: "planned"}}
	r.carry("move", func(s *workflow.State) { s.Tasks[0].At = 2 },
		workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe),
		workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: 1, Role: "planner", Entry: 1,
			Result: workflow.ResultPassed}})
	if starts := r.starts(); len(starts) != 1 || starts[0].Role != claim.RoleImplementer {
		t.Fatalf("the outbox holds the starts %+v, want the implementer's", starts)
	}
}

func TestAStartOnTheReviewersOwnApprovalStartsOnItsRow(t *testing.T) {
	t.Parallel()
	moveOn := func(t *testing.T, person bool) (*rig, int64, error) {
		t.Helper()
		r := newRig(t, phase.Reviewing, nil)
		r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "review", Given: "review"})
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, StepTask: "default", Role: claim.RoleReviewer,
				Claim: "legion-legion-legion-208-reviewer", StepPlace: 4,
				Decision: &record.ReviewDecision{State: workflow.DecisionApproved, Head: "h4", Person: person}})
		})
		task := r.load(workflow.Event{}).Tasks[0]
		at := int64(slicesIndexPhase(task.Line, workflow.Accepting) + 2)
		next := task.Line[at-1]
		owe := workflow.Owe{Claim: next.Claim, Role: next.Role, Task: "default", Place: at, Phase: next.Phase, Entry: 1,
			Report: workflow.Handoff{Word: "review", Role: "reviewer"}}
		_, err := r.scripted(func(s *workflow.State) { s.Tasks[0].At = at },
			workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe)).
			Apply(t.Context(), issueKey, "own-approval", workflowcore.Event(issueKey, workflow.Event{}))
		return r, at, err
	}

	t.Run("the reviewer's own approval", func(t *testing.T) {
		r, at, err := moveOn(t, false)
		if err != nil {
			t.Fatalf("the move on the reviewer's own approval: %v", err)
		}
		task := r.load(workflow.Event{}).Tasks[0]
		if task.At != at || task.State != workflow.TaskRunning {
			t.Errorf("the task stands at place %d, %s; want place %d, running", task.At, task.State, at)
		}
		role := task.Line[at-1].Role
		var started bool
		for _, start := range r.starts() {
			started = started || start.Op == "start" && string(start.Role) == role
		}
		if !started {
			t.Errorf("the outbox holds the starts %+v, want the %s's start at place %d", r.starts(), role, at)
		}
	})

	t.Run("control: a person's approval", func(t *testing.T) {
		_, _, err := moveOn(t, true)
		if err == nil || !strings.Contains(err.Error(), "holds no completed row of that report") {
			t.Fatalf("the move on a person's approval answered %v, want the report refused: it stands for no work", err)
		}
	})
}

func TestAHoldForChildrenOutOfAnAttestationWaitIsSavesToWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		waited bool
	}{
		{"out of the wait for its attestation", true},
		{"control: with no wait before it", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Reviewing, nil)
			if tc.waited {
				r.carry("attestation", func(s *workflow.State) { s.Tasks[0].Wait = workflow.WaitAttestation })
				if n := r.count(`select count(*) from plan_tasks where issue = $1 and state = 'running' and step_wait = 'attestation'`, issueKey); n != 1 {
					t.Fatalf("tasks running and waiting for their attestation = %d, want 1: this case proves nothing", n)
				}
			}
			r.carry("hold", func(s *workflow.State) {
				s.Tasks[0].At, s.Tasks[0].State, s.Tasks[0].Wait = 6, workflow.TaskHeldForChildren, ""
			})
			if task := r.load(workflow.Event{}).Tasks[0]; task.At != 6 || task.State != workflow.TaskHeldForChildren || task.Wait != "" {
				t.Errorf("the task loads back as %+v, want held for its children at its retro, place 6, its step waiting for nothing", task)
			}
			if n := r.count(`select count(*) from plan_tasks where issue = $1 and state = 'held' and hold_reason = 'children' and step_wait = ''`, issueKey); n != 1 {
				t.Errorf("tasks held for their children with no wait = %d, want 1", n)
			}
		})
	}
}

func TestAMoveIntoTheOwnersStepOnTheReviewersOwnApprovalReportsTheReviewersRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		person  bool
		trigger string
	}{
		{"the reviewer's own approval", false, "review_approved"},
		{"control: a person's approval", true, "tester_passed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Reviewing, nil)
			var logged bytes.Buffer
			r.log = slog.New(slog.NewTextHandler(&logged, nil))
			r.completed(record.PhaseRow{Role: claim.RoleTester, Claim: "legion-legion-legion-208-tester", StepPlace: 3, HandoffCommit: "c3",
				Verdict: workflow.VerdictPass, Summary: "the tests pass", HandoffRecord: "rec-test", HandoffVersion: 1, HandoffSession: "ses-tester"})
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, StepTask: "default", Role: claim.RoleReviewer,
					Claim: "legion-legion-legion-208-reviewer", StepPlace: 4,
					Decision: &record.ReviewDecision{State: workflow.DecisionApproved, Head: "c3", Person: tc.person}})
			})
			moved := movesIntoAccepting(t, r, &logged)
			if len(moved) != 1 || !strings.Contains(moved[0], " trigger="+tc.trigger+" ") {
				t.Fatalf("the moves into accepting logged %q, want one naming trigger=%s", moved, tc.trigger)
			}
		})
	}
}

func movesIntoAccepting(t *testing.T, r *rig, logged *bytes.Buffer) []string {
	t.Helper()
	task := r.load(workflow.Event{}).Tasks[0]
	accepting := int64(slicesIndexPhase(task.Line, workflow.Accepting) + 1)
	if accepting != task.At+1 {
		t.Fatalf("the default line %+v holds accepting at place %d, want it right after the review at %d", task.Line, accepting, task.At)
	}
	r.carry("into-accepting", func(s *workflow.State) { s.Tasks[0].At = accepting })
	var moved []string
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, `msg="workflow: phase changed"`) && strings.Contains(line, " to=accepting ") {
			moved = append(moved, line)
		}
	}
	return moved
}

func TestTheCoreAndFixtureLeaveTheSameTaskAfterAnImplementationPass(t *testing.T) {
	t.Parallel()
	r, report := implementationWithJoinedInput(t, "implemented")
	result := r.apply(report.Key, workflow.NewReport(0, report))
	if !result.Spent || !slices.ContainsFunc(workflowEffects(result.Effects), func(effect workflow.Effect) bool {
		return effect.Kind == workflow.EffectEndStep && effect.Step.Task == "default" &&
			effect.Step.Place == 1 && effect.Step.Result == workflow.ResultPassed
	}) {
		t.Fatalf("implementation did not pass: %+v", result)
	}
	if n := r.count(`select count(*) from joined_input_writes where task = 'default'`); n != 0 {
		t.Fatalf("the implementation pass rewrote its joined inputs %d times, want 0", n)
	}

	fixture := newRig(t, phase.Admitted, nil)
	fixture.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putJoinedInputPlan(ctx, tx); err != nil {
			return err
		}
		return putContractTasks(ctx, tx,
			record.PlanTask{Task: "default", Place: contractStep(2), State: record.TaskRunning,
				PassedHead: "implemented", JoinedHead: "implemented", JoinedInputs: map[string]string{"input": "head-input"}})
	})
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and generation = 7 and task = 'default'
		and passed_head = 'implemented' and joined_head = 'implemented' and joined_inputs = '{"input":"head-input"}'::jsonb`, issueKey); n != 1 {
		t.Fatalf("tasks with the passed head and original nonempty joined inputs = %d, want 1", n)
	}
	if got, want := completedTaskRow(t, r), completedTaskRow(t, fixture); got != want {
		t.Fatalf("the core left task 'default' as\n%s\nand the fixture left it as\n%s", got, want)
	}
}

func TestACoreReportThatOnlyUpdatesJoinedCoverageUsesTheGenericWrite(t *testing.T) {
	t.Parallel()
	r, report := implementationWithJoinedInput(t, "pull-moved")
	report.GitHubUnread = true
	result := r.apply(report.Key, workflow.NewReport(0, report))
	if !result.Spent || slices.ContainsFunc(workflowEffects(result.Effects), func(effect workflow.Effect) bool {
		return effect.Kind == workflow.EffectEndStep && effect.Step.Task == "default"
	}) {
		t.Fatalf("the report at an unread pull request head should be kept without ending the step: %+v", result)
	}
	if n := r.count(`select count(*) from joined_input_writes where task = 'default'`); n != 1 {
		t.Fatalf("the coverage write updated the joined inputs %d times, want 1", n)
	}
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and generation = 7 and task = 'default'
		and position = 1 and passed_head = '' and joined_head = 'implemented'
		and joined_inputs = '{"input":"head-input"}'::jsonb`, issueKey); n != 1 {
		t.Fatalf("tasks with updated coverage but no pass = %d, want 1", n)
	}
}

func TestCoreHeadDeltasOutsideAnAlignedPassKeepTheGenericWrites(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, joined, input string
		endedPlace          int64
	}{
		{"passed and joined heads differ", "reported", "head-input", 1},
		{"the joined inputs change", "implemented", "input-at-another-head", 1},
		{"the end is for another place", "implemented", "head-input", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, report := implementationWithJoinedInput(t, "implemented")
			r.carry("independent-heads", func(s *workflow.State) {
				s.Tasks[0].PassedHead = "implemented"
				s.Tasks[0].JoinedHead = tc.joined
				s.Tasks[0].JoinedInputs = []workflow.Input{{Key: "input", Head: tc.input}}
			}, workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: tc.endedPlace,
				Role: report.Role, Claim: report.Claim, Entry: report.Entry, Result: workflow.ResultPassed}})
			if n := r.count(`select count(*) from joined_input_writes where task = 'default'`); n != 1 {
				t.Fatalf("the generic joined heads write updated the joined inputs %d times, want 1", n)
			}
			if n := r.count(`select count(*) from plan_tasks where issue = $1 and generation = 7 and task = 'default'
				and passed_head = 'implemented' and joined_head = $2 and joined_inputs = jsonb_build_object('input', $3::text)`,
				issueKey, tc.joined, tc.input); n != 1 {
				t.Fatalf("tasks with independently written heads and joined inputs = %d, want 1", n)
			}
		})
	}
}

func putJoinedInputPlan(ctx context.Context, tx pgx.Tx) error {
	if err := putContractPlan(ctx, tx, true,
		contractTask{id: "input", roles: []string{"implementer"}},
		contractTask{id: "default", needs: []string{"input"}, roles: []string{"implementer", "tester"}}); err != nil {
		return err
	}
	return putContractTasks(ctx, tx,
		record.PlanTask{Task: "input", Place: contractStep(1), State: record.TaskPassed,
			PassedHead: "head-input", JoinedHead: "head-input"},
		record.PlanTask{Task: "default", Place: contractStep(1), State: record.TaskRunning,
			JoinedHead: "head-default", JoinedInputs: map[string]string{"input": "head-input"}})
}

func implementationWithJoinedInput(t *testing.T, pullHead string) (*rig, workflow.Report) {
	t.Helper()
	r := newRig(t, phase.Admitted, nil)
	var branch string
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putJoinedInputPlan(ctx, tx); err != nil {
			return err
		}
		stored, err := record.NewStore().Plan(ctx, tx, issueKey, 7)
		if err != nil {
			return err
		}
		row, ok := stored.TaskOf("default")
		if !ok || !stored.TaskAttestations || row.PassedHead != "" || row.JoinedHead != "head-default" ||
			row.JoinedInputs["input"] != "head-input" || row.JoinAttempt != 1 {
			t.Fatalf("the task did not join its passed input before completion: %+v", row)
		}
		branch = row.BranchOf(issueKey)
		_, err = tx.Exec(ctx, `create table joined_input_writes (task text not null);
			create function note_joined_input_write() returns trigger language plpgsql as $$
			begin insert into joined_input_writes values (new.task); return new; end; $$;
			create trigger note_joined_input_write after update of joined_inputs on plan_tasks
			for each row execute function note_joined_input_write()`)
		return err
	})
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: pullHead, Branch: branch, Base: "main"})
	r.seedEntry(claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "implement", Given: "implement"})
	run := runOf(t, r.load(workflow.Event{}), workflow.Implementer)
	if run.Task != "default" || run.Place != 1 || run.Entry != 1 {
		t.Fatalf("the implementer's report needs the run of task 'default' at place 1: %+v", run)
	}
	report := workflow.Report{Key: "implement-with-input", Claim: run.Claim, Role: run.Role, Task: run.Task,
		Generation: 7, Serving: 7, Entry: run.Entry, Commit: "implemented",
		Body: `{"head":"implemented"}`, Record: "rec-implement", Version: 1, Session: "ses-implementer",
		Read: workflow.AttestationRead{Task: "default", Position: 1, Entry: 1, Attempt: 1, Head: "implemented",
			Inputs: []workflow.Input{{Key: "input", Head: "head-input"}}}}
	if pr := r.load(workflow.NewReport(0, report)).PullRequest; pr.State != workflow.PullRequestOpen || pr.Head != pullHead {
		t.Fatalf("implementer run must name its open pull request at %q, got %+v", pullHead, pr)
	}
	return r, report
}

func completedTaskRow(t *testing.T, r *rig) string {
	t.Helper()
	var row string
	if err := r.pool.QueryRow(t.Context(), `select to_jsonb(p)::text from plan_tasks p
		where issue = $1 and generation = 7 and task = 'default'`, issueKey).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}
