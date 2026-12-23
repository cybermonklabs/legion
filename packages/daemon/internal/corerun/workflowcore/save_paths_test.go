package workflowcore_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestSaveRecordsTheAttesterAttemptAndInputsBeforeStartingTheStep(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, true,
			contractTask{id: "a", roles: []string{"implementer"}},
			contractTask{id: "b", needs: []string{"a"}, roles: []string{"tester"}},
		); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "a", contractStep(1), record.TaskPassed); err != nil {
			return err
		}
		records := record.NewStore()
		if err := records.SetPassedHead(ctx, tx, issueKey, 7, "a", "head-a"); err != nil {
			return err
		}
		read := record.ReadAnswered(map[string]string{record.HeadReadKey("a"): "head-a"}, "a", nil)
		return records.SetJoinedHeads(ctx, tx, issueKey, 7, "a", "head-a", read)
	})
	r.carry("attester-attempt", func(s *workflow.State) {
		if len(s.Tasks) != 2 {
			t.Fatalf("loaded tasks = %+v, want a and b", loadedTasks(*s))
		}
		b := &s.Tasks[1]
		if b.ID != "b" || b.At != 0 || len(b.Line) == 0 || b.Line[0].Role != workflow.Tester {
			t.Fatalf("loaded task b = %+v, want it waiting to start at its tester", *b)
		}
		b.At, b.State, b.JoinAttempt = 1, workflow.TaskRunning, 1
		b.JoinedInputs = []workflow.Input{{Key: "a", Head: "head-a"}}
	})
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and task = 'b' and state = 'running'
		and position = 1 and step_wait = '' and join_attempt = 1 and joined_head = '' and joined_inputs->>'a' = 'head-a'`, issueKey); n != 1 {
		t.Fatalf("tasks with the new attestation attempt and saved input = %d, want 1", n)
	}
	if n := r.count(`select count(*) from outbox where issue = $1 and kind = 'task_branch'`, issueKey); n != 0 {
		t.Errorf("queued task branches = %d, want none", n)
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
				if err := standTask(ctx, tx, "a", contractStep(2), record.TaskPassed); err != nil {
					return err
				}
				if err := records.SetPassedHead(ctx, tx, issueKey, 7, "a", "head-a"); err != nil {
					return err
				}
				read := record.ReadAnswered(map[string]string{record.HeadReadKey("a"): "head-a"}, "a", nil)
				if err := records.SetJoinedHeads(ctx, tx, issueKey, 7, "a", "head-a", read); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "b", contractStep(2), record.TaskRunning); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "merge", contractMerge, record.TaskDone); err != nil {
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
