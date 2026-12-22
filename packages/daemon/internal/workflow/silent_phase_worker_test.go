package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// silentNow is the moment every row below is judged at, and the moment of the reading the rule
// was written from (dispatch://INFRA-3163). A table of values needs a clock of its own: the rule
// reads no store and no wall clock, so the only times in it are the two the caller passes.
var silentNow = time.Date(2026, 11, 12, 8, 18, 0, 0, time.UTC)

// silentRun is everything SilentPhaseWorker reads of one phase worker, held together so a row
// can change exactly one term of the true case and leave the rest as it stands.
type silentRun struct {
	issue record.Issue
	root  record.Issue
	gate  record.TreeGate
	role  claim.Role
	run   record.RoleRun
	bound time.Duration
	now   time.Time
}

// answer is the rule's answer for this run. The issue has no plan rows, so a run that names no
// running steps reads the one the store reads with such an issue (record.RunningOf), at the phase
// the run's change left it in.
func (s silentRun) answer() bool {
	if s.issue.Running == nil {
		s.issue.Running = record.RunningOf(record.PhaseCopy{Phase: s.issue.Phase, Hold: s.issue.Hold}, false, nil)
	}
	step, _ := readyStep(s.issue, s.role)
	return SilentPhaseWorker(s.issue, s.root, s.gate, s.role, step.Phase, s.run, s.bound, s.now)
}

// aSilentImplementer is the rule's true case: the implementer of an issue in implementing, of a
// tree that runs, whose process is up and between turns, which holds no task, is in no update
// round, has no supervise row of its own queued, has reported no background work and no
// reminder still ahead of it, and whose last recorded step is two hours old against a bound of
// thirty minutes.
func aSilentImplementer() silentRun {
	issue := record.Issue{Key: "LEGION-209", Tree: "LEGION-208", Project: "LEGION", Phase: phase.Implementing, Generation: 3}
	root := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Phase: phase.Admitted, Generation: 3}
	return silentRun{
		issue: issue,
		root:  root,
		role:  claim.RoleImplementer,
		run: record.RoleRun{Claim: &record.RoleClaim{State: supervise.StateReady, Tree: root.Key,
			Step: supervise.StepRecord{At: silentNow.Add(-2 * time.Hour)}}},
		bound: 30 * time.Minute,
		now:   silentNow,
	}
}

// steppedAt is the run with the moment of its agent's last step moved, which is the moment the
// rule reads from the claim's own record (record.RoleClaim.Step).
func steppedAt(s *silentRun, at time.Time) {
	s.run.Claim.Step = supervise.StepRecord{At: at}
}

// inState is the run with the claim's state moved, which is the state both this rule and
// StartFor read of it.
func inState(s *silentRun, state supervise.ClaimState) {
	s.run.Claim.State = state
}

// The rule names a phase worker nothing will prompt, and every term of it is load-bearing: the
// true case is a worker up and between turns with no task and a step older than the bound, and
// each row below flips one term of that case and is answered false. The rows are the terms in
// the order SilentPhaseWorker asks them.
func TestASilentPhaseWorkerIsAWorkerUpBetweenTurnsHoldingNoTaskWhoseLastStepPassedTheBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*silentRun)
		want   bool
	}{
		{
			name: "up, between turns, holding nothing, last seen two hours ago",
			want: true,
		},
		{
			name: "the role's step is held by its own task, though the issue's phase is one the role works",
			change: func(s *silentRun) {
				s.issue.Running = []record.RunningStep{
					{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Role: claim.RoleImplementer, Phase: phase.Implementing, Held: true},
				}
			},
		},
		{
			name:   "a bound of zero switches the rule off",
			change: func(s *silentRun) { s.bound = 0 },
		},
		{
			name:   "this daemon holds no claim of the role's run",
			change: func(s *silentRun) { s.run.Claim = nil },
		},
		{
			name: "the issue is held, so no worker of it is at work",
			change: func(s *silentRun) {
				s.issue.Phase = phase.Held
				s.issue.Hold = &record.Hold{From: phase.Implementing}
			},
		},
		{
			// Task a stands at the owner's acceptance, which ranks first in today's order, so the
			// issue reads accepting; task b's retro is the implementer's open step.
			name: "the issue stands in accepting, where no worker is at work, though the role's step is open",
			change: func(s *silentRun) {
				s.issue.Phase = phase.Accepting
				s.issue.Running = []record.RunningStep{
					{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 3}, Role: claim.RoleArchitect, Phase: phase.Accepting},
					{Task: "b", Place: record.TaskPlace{Kind: record.PlaceRetro}, Role: claim.RoleImplementer, Phase: phase.Retro},
				}
			},
		},
		{
			name: "the record names no phase for the issue, so no worker of it is at work, though the role's step is open",
			change: func(s *silentRun) {
				s.issue.Phase = ""
				s.issue.Running = []record.RunningStep{
					{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Role: claim.RoleImplementer, Phase: phase.Implementing},
				}
			},
		},
		{
			name:   "the run is the tester's, not the one the phase's work belongs to",
			change: func(s *silentRun) { s.role = claim.RoleTester },
		},
		{
			name:   "the tree lingers after its close, so nothing of it runs",
			change: func(s *silentRun) { s.root.LingerUntil = &silentNow },
		},
		{
			name:   "a turn is running",
			change: func(s *silentRun) { inState(s, supervise.StateWorking) },
		},
		{
			name:   "the claim is suspended",
			change: func(s *silentRun) { inState(s, supervise.StateQueued) },
		},
		{
			name:   "the claim failed",
			change: func(s *silentRun) { inState(s, supervise.StateFailed) },
		},
		{
			name:   "the claim is retired",
			change: func(s *silentRun) { inState(s, supervise.StateQueued) },
		},
		{
			name:   "the claim's process is still coming up",
			change: func(s *silentRun) { inState(s, supervise.StateLaunching) },
		},
		{
			name: "an update round is open on the claim",
			change: func(s *silentRun) {
				s.run.Claim.UpdateRound = supervise.PodRound("7f0c2f9a-6a4b-4f2e-9a1c-2f0d5a3b7e11")
			},
		},
		{
			name: "the claim holds a task of this run and phase it still works",
			change: func(s *silentRun) {
				s.run.Claim.Pending = &supervise.Delivery{
					ID: "delivery-1", Task: "implement the plan",
					Generation: s.issue.Generation, Phase: s.issue.Phase, QueuedAt: silentNow.Add(-3 * time.Hour),
				}
			},
		},
		{
			name: "its session reported background work of its own running",
			change: func(s *silentRun) {
				s.run.Claim.ActivityAt = silentNow.Add(-5 * time.Second)
				s.run.Claim.ActivityBackground = true
			},
		},
		{
			name: "its session's phase reminder is due later than now, so its own process starts that turn",
			change: func(s *silentRun) {
				s.run.Claim.ActivityAt = silentNow.Add(-5 * time.Second)
				s.run.Claim.ActivityNextReminderAt = silentNow.Add(time.Minute)
			},
		},
		{
			name: "its phase reminder came due and nothing happened, which is the timer this rule backs up",
			change: func(s *silentRun) {
				s.run.Claim.ActivityAt = silentNow.Add(-5 * time.Second)
				s.run.Claim.ActivityNextReminderAt = silentNow.Add(-time.Minute)
			},
			want: true,
		},
		{
			name: "a start for the phase is queued and the outbox has still to run it",
			change: func(s *silentRun) {
				s.run.Queued = []record.QueuedSupervise{{ID: 9, Request: record.SuperviseRequest{
					Op: "start", Tree: s.root.Key, Role: claim.RoleImplementer,
					Generation: s.issue.Generation, Phase: s.issue.Phase,
				}}}
			},
		},
		{
			name: "a suspend of the claim is queued and still acts",
			change: func(s *silentRun) {
				s.run.Queued = []record.QueuedSupervise{{ID: 9, Request: record.SuperviseRequest{
					Op: "end_session", Tree: s.root.Key, Role: claim.RoleImplementer, Generation: s.issue.Generation,
				}}}
			},
		},
		{
			name:   "the claim is recorded in another tree, where its turn is live",
			change: func(s *silentRun) { s.run.Claim.Tree = "LEGION-300" },
		},
		{
			name:   "the last step is inside the bound",
			change: func(s *silentRun) { steppedAt(s, silentNow.Add(-5*time.Minute)) },
		},
		{
			name:   "the last step is exactly the bound old, which has not passed it",
			change: func(s *silentRun) { steppedAt(s, silentNow.Add(-30*time.Minute)) },
		},
		{
			name:   "the record holds no step and no turn start, so there is nothing to judge from",
			change: func(s *silentRun) { s.run.Claim.Step = supervise.StepRecord{} },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := aSilentImplementer()
			if tc.change != nil {
				tc.change(&s)
			}
			if got := s.answer(); got != tc.want {
				t.Errorf("SilentPhaseWorker = %v, want %v, for %s", got, tc.want, tc.name)
			}
		})
	}
}
