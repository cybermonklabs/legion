package workflowcore_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestSaveKeepsTheExactLegacyReviewOrder(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	// PostgreSQL stores microseconds, but the workflow clock has millisecond precision.
	seen := record.ReviewOrder{ID: 91, SubmittedAt: epoch.Add(234 * time.Microsecond)}
	r.seedPullRequest(record.PullRequest{HeadSHA: "h1", Base: "main", State: record.PullRequestOpen, ReviewSeen: seen})
	was := r.load(workflow.Event{Kind: workflow.EventPullRequest, PullRequest: workflow.PullRequestEvent{Task: "default"}})
	if was.PullRequest.Number != 42 {
		t.Fatalf("loaded pull request = %+v, want #42", was.PullRequest)
	}
	next := was
	next.PullRequest.Approval = workflow.Approval{Yes: true, Head: "h1"}
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		return r.adapter().Save(ctx, tx, issueKey, was, next)
	})

	r.write(func(ctx context.Context, tx pgx.Tx) error {
		pr, err := record.NewStore().PullRequestByNumber(ctx, tx, "sjawhar/legion", 42)
		if err != nil {
			return err
		}
		if pr == nil || pr.Approval == nil || !pr.Approval.Yes || pr.Approval.Head != "h1" {
			t.Fatalf("pull request after save = %+v, want approval at h1", pr)
		}
		if got := pr.ReviewSeen; got.ID != seen.ID || !got.SubmittedAt.Equal(seen.SubmittedAt) {
			t.Fatalf("legacy review order after save = %+v, want %+v", got, seen)
		}
		return nil
	})
}

// A move whose step waits for its task's join is Save's to write, before the join's wait: a task
// waiting for its needs that the step starts at its next place with its join pending stands running
// there, waiting for the join, and the join is queued.
func TestAMoveIntoAStepThatWaitsForItsJoinIsSavesToWrite(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_tasks set state = 'waiting' where issue = $1`, issueKey)
		return err
	})
	r.carry("join", func(s *workflow.State) {
		s.Tasks[0].At, s.Tasks[0].State, s.Tasks[0].Wait, s.Tasks[0].JoinAttempt = 2, workflow.TaskRunning, workflow.WaitJoin, s.Tasks[0].JoinAttempt+1
	}, workflow.Effect{Kind: workflow.EffectJoin, Join: workflow.Join{Task: "default", Attempt: 1, Role: "implementer", Place: 2,
		Phase: workflow.Implementing, From: workflow.Planning}})
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and state = 'running' and step_wait = 'join'`, issueKey); n != 1 {
		t.Fatalf("tasks running and waiting for their join = %d, want 1", n)
	}
}

// A report whose row names no commit and no handoff record, as the pass of a step of the type
// implementation before the implementer is, is a completed row all the same: the step it owes
// starts on it.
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

func TestAReviewStartNeedsACompletedReport(t *testing.T) {
	t.Parallel()
	moveOn := func(t *testing.T, state string, completed bool) (*rig, int64, error) {
		t.Helper()
		r := newRig(t, phase.Reviewing, nil)
		r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "review", Given: "review"})
		row := record.PhaseRow{Issue: issueKey, StepTask: "default", Role: claim.RoleReviewer,
			Claim: "legion-legion-legion-208-reviewer", StepPlace: 4,
			Decision: &record.ReviewDecision{State: state, Head: "h4"}}
		report := workflow.Handoff{Word: "review", Role: "reviewer"}
		if completed {
			row.HandoffCommit, row.HandoffVersion, row.Summary = "h4", 1, "reviewed"
			report.Head, report.Version, report.Summary = row.HandoffCommit, 1, row.Summary
			r.completed(row)
		} else {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPhase(ctx, tx, row)
			})
		}
		task := r.load(workflow.Event{}).Tasks[0]
		// The step after the owner's acceptance, which follows the review on the default line: a
		// worker's step, whose start raises an entry, as the step after an attesting walk's review is.
		at := int64(slicesIndexPhase(task.Line, workflow.Accepting) + 2)
		next := task.Line[at-1]
		owe := workflow.Owe{Claim: next.Claim, Role: next.Role, Task: "default", Place: at, Phase: next.Phase, Entry: 1,
			Report: report}
		_, err := r.scripted(func(s *workflow.State) { s.Tasks[0].At = at },
			workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe)).
			Apply(t.Context(), issueKey, "review-report", workflowcore.Event(issueKey, workflow.Event{}))
		return r, at, err
	}

	t.Run("a completed review carries its report", func(t *testing.T) {
		r, at, err := moveOn(t, workflow.DecisionApproved, true)
		if err != nil {
			t.Fatalf("the move on a completed review: %v", err)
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

	for _, state := range []string{workflow.DecisionApproved, workflow.DecisionChangesRequested} {
		t.Run(state+" without completion", func(t *testing.T) {
			_, _, err := moveOn(t, state, false)
			if err == nil || !strings.Contains(err.Error(), "holds no completed row of that report") {
				t.Fatalf("the move on a review without completion answered %v, want the report refused", err)
			}
		})
	}
}

// A move out of a step's wait for its attestation into the hold for the task's children before its
// retro, as the core's settle of attestations makes it where the issue has a child in the workflow,
// is Save's to write: the move ends the wait (record.MoveTask), so the task stands held for its
// children at its retro and its step waits for nothing, with no write of the wait's end after the
// hold, which the record refuses on a task that is not running. The control is the same move with
// no wait before it.
//
// The fault it catches is a Save that writes the end of the wait after the hold (saveWait with no
// waitEnded), under which the first case fails on "the plan holds no such task that is running", as
// the whole daemon's parent whose review approved with a child beneath it did.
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

func TestAMoveIntoTheOwnersStepUsesTheLatestCompletedReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		completed bool
		trigger   string
	}{
		{name: "review completion", completed: true, trigger: "review_approved"},
		{name: "approval without a completion", trigger: "tester_passed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Reviewing, nil)
			var logged bytes.Buffer
			r.log = slog.New(slog.NewTextHandler(&logged, nil))
			r.completed(record.PhaseRow{Role: claim.RoleTester, Claim: "legion-legion-legion-208-tester", StepPlace: 3, HandoffCommit: "c3",
				Verdict: workflow.VerdictPass, Summary: "the tests pass", HandoffRecord: "rec-test", HandoffVersion: 1, HandoffSession: "ses-tester"})
			row := record.PhaseRow{Issue: issueKey, StepTask: "default", Role: claim.RoleReviewer,
				Claim: "legion-legion-legion-208-reviewer", StepPlace: 4,
				Decision: &record.ReviewDecision{State: workflow.DecisionApproved, Head: "c3"}}
			if tc.completed {
				row.CompletedAt, row.HandoffCommit, row.Verdict, row.Summary = epoch, "c3", "approve", "reviewed"
			}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPhase(ctx, tx, row)
			})
			moved := movesIntoAccepting(t, r, &logged)
			if len(moved) != 1 || !strings.Contains(moved[0], " trigger="+tc.trigger+" ") {
				t.Fatalf("the moves into accepting logged %q, want one naming trigger=%s", moved, tc.trigger)
			}
		})
	}
}

// movesIntoAccepting carries r's task from its review into accepting by a move no carrier enters (writeMove), and
// answers each line logged for a move into accepting.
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
