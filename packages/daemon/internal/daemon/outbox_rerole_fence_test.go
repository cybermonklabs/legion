package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// movingRecords is the record store of a start a move back overtakes: once the start's fences
// have read the issue's phases rows, its next read of an issue first commits move, as a fact that
// lands between the fences and the claim's re-role would.
type movingRecords struct {
	record.Store
	phasesRead, moved bool
	move              func()
}

func (s *movingRecords) Phases(ctx context.Context, tx pgx.Tx, issue string) ([]record.PhaseRow, error) {
	s.phasesRead = true
	return s.Store.Phases(ctx, tx, issue)
}

func (s *movingRecords) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	if s.phasesRead && !s.moved && s.move != nil {
		s.moved = true
		s.move()
	}
	return s.Store.Issue(ctx, tx, key)
}

// Key a's agent works the implementer's step and then the tester's in one claim, which holds the
// implementer's role and runs nothing, and the start of the tester's entry, which names that claim,
// would give it the tester's role and resume it with the tester's task. A move back to implementing
// that commits after the start's fences read the record and before the re-role — the tester's fail,
// which raises the implementer's entry on the same agent — leaves the step the start was for: the
// claim keeps the implementer's role, nothing resumes it as the tester, and the row finishes
// without acting, since the move back's own start gives the claim its role. The re-role judges the
// step again under the machine's lock (supervise.Machine.Rerole), on the start's own fence
// (startFenceOf). The control is the same start with no move: the claim takes the tester's role and
// is resumed on its session.
func TestAStartsReroleForAStepTheIssueLeftIsNotMade(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		move bool
	}{
		{name: "control: nothing moves the issue while the start runs"},
		{name: "a move back commits between the start's fences and its re-role", move: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			runner, sup, rt, pool := reroleRunner(t, phase.Testing, "testing")
			const issueKey = "LEGION-208"
			keyed := mustClaimToken(t, issueKey, claim.RoleImplementer)
			putPhaseRow(t, pool, runner.records, record.PhaseRow{Issue: issueKey, Role: claim.RoleImplementer, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: 1})
			putPhaseRow(t, pool, runner.records, record.PhaseRow{Issue: issueKey, Role: claim.RoleTester, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 2})
			machine := suspendedKeyedClaim(t, sup, keyed, claim.RoleImplementer, "ses-a", "/tmp/a.jsonl", supervise.SuspendedByDaemon, "its implementer's step ended")
			if got := machine.Claim().State; got != supervise.StateSuspended {
				t.Fatalf("key a's claim is %s, want suspended: the case's premise", got)
			}
			records := runner.records
			moving := &movingRecords{Store: records}
			if tc.move {
				moving.move = func() {
					putOutboxIssue(t, pool, records, record.Issue{Key: issueKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
						Tree: issueKey, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
					putPhaseRow(t, pool, records, record.PhaseRow{Issue: issueKey, Role: claim.RoleImplementer, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: 3})
				}
			}
			runner.records = moving
			resumes := len(rt.CallsOf("Resume"))

			start := mustOutboxRow(t, issueKey, record.SuperviseRequest{Op: "start", Tree: issueKey, Role: claim.RoleTester, Claim: keyed,
				Phase: phase.Testing, Entry: 2, Task: "Test it.", Generation: 1}, time.Now())
			start.ID = 71
			if err := runner.execute(ctx, start); err != nil {
				t.Fatalf("the tester's start: %v", err)
			}
			if tc.move && !moving.moved {
				t.Fatal("the move never landed inside the start: the case saw no window")
			}
			calls := rt.CallsOf("Resume")[resumes:]
			if !tc.move {
				if got := machine.Claim().Role; got != claim.RoleTester || len(calls) != 1 || calls[0].Spec.Role != claim.RoleTester {
					t.Fatalf("with no move the claim holds %s and was relaunched as %+v, want the tester, resumed once", got, calls)
				}
				return
			}
			if got := machine.Claim().Role; got != claim.RoleImplementer {
				t.Errorf("after a move overtook the tester's start the claim holds the role %s, want the implementer it held", got)
			}
			if len(calls) != 0 {
				t.Errorf("after a move overtook the tester's start the claim was relaunched as %+v, want no relaunch for a step the issue left", calls)
			}
			if got := machine.Claim().State; got != supervise.StateSuspended {
				t.Errorf("after a move overtook the tester's start the claim is %s, want it suspended, running nothing", got)
			}
		})
	}
}

// The start of the tester's entry finds key a's claim in a turn as the implementer, so the
// suspension it asks is judged on the step then and held for the turn's end (reroleForStep). A
// move back to implementing that commits before the turn ends raises the implementer's entry on
// the same claim, and the held suspension lands at the turn's end on the judgment it passed when it
// was asked. What that costs is one suspension and one resume of the claim on its own session, and
// nothing else: the tester's start finishes without acting on its next attempt (the issue left
// testing), the claim keeps the implementer's role, and the move back's own start resumes it as the
// implementer on the session it recorded and hands it the implementer's task.
func TestAHeldSuspensionAMoveBackOvertakesCostsOneSuspendAndResume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, sup, rt, pool := reroleRunner(t, phase.Testing, "testing")
	const issueKey = "LEGION-208"
	keyed := mustClaimToken(t, issueKey, claim.RoleImplementer)
	putPhaseRow(t, pool, runner.records, record.PhaseRow{Issue: issueKey, Role: claim.RoleImplementer, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: 1})
	putPhaseRow(t, pool, runner.records, record.PhaseRow{Issue: issueKey, Role: claim.RoleTester, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 2})
	machine := readyKeyedClaim(t, sup, keyed, claim.RoleImplementer, "ses-a", "/tmp/a.jsonl")
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: keyed}); err != nil {
		t.Fatalf("key a's agent's turn: %v", err)
	}
	suspends, resumes := len(rt.CallsOf("Suspend")), len(rt.CallsOf("Resume"))

	tester := mustOutboxRow(t, issueKey, record.SuperviseRequest{Op: "start", Tree: issueKey, Role: claim.RoleTester, Claim: keyed,
		Phase: phase.Testing, Entry: 2, Task: "Test it.", Generation: 1}, time.Now())
	tester.ID = 71
	if err := runner.execute(ctx, tester); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the tester's start during the implementer's turn = %v, want a wait", err)
	}
	if view := machine.View(); !view.SuspensionHeld || view.State != supervise.StateWorking {
		t.Fatalf("key a's claim is %s with a suspension held = %t, want working with the suspension held: the case's premise", view.State, view.SuspensionHeld)
	}
	// The tester's fail: the issue moves back to implementing, and the implementer's entry rises
	// on the same claim.
	putOutboxIssue(t, pool, runner.records, record.Issue{Key: issueKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: issueKey, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	putPhaseRow(t, pool, runner.records, record.PhaseRow{Issue: issueKey, Role: claim.RoleImplementer, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: 3})

	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: keyed}); err != nil {
		t.Fatalf("end key a's agent's turn: %v", err)
	}
	if err := runner.execute(ctx, tester); err != nil {
		t.Fatalf("the tester's start after the move back: %v", err)
	}
	implementer := mustOutboxRow(t, issueKey, record.SuperviseRequest{Op: "start", Tree: issueKey, Role: claim.RoleImplementer, Phase: phase.Implementing,
		Entry: 3, Task: "Implement it again.", Generation: 1}, time.Now())
	implementer.ID = 72
	if err := runner.execute(ctx, implementer); err != nil {
		t.Fatalf("the move back's start of the implementer: %v", err)
	}

	if got := len(rt.CallsOf("Suspend")) - suspends; got != 1 {
		t.Fatalf("the claim's process was stopped %d times, want the one held suspension", got)
	}
	calls := rt.CallsOf("Resume")[resumes:]
	if len(calls) != 1 || calls[0].Spec.Role != claim.RoleImplementer || calls[0].Spec.ResumeSessionFile != "/tmp/a.jsonl" {
		t.Fatalf("the claim was relaunched as %+v, want once, as the implementer, on its own session /tmp/a.jsonl", calls)
	}
	if got := machine.Claim(); got.Role != claim.RoleImplementer || got.Pending == nil || got.Pending.ID != "outbox:72" {
		t.Fatalf("the claim holds the role %s and the task %+v, want the implementer holding the move back's task outbox:72", got.Role, got.Pending)
	}
}
