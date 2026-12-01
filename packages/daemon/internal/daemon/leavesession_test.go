package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The tester's claim ran key k's agent, in session ses-k, and still runs it when a start of the
// tester arrives marked with the session to leave (record.SuperviseRequest.LeaveSession). The
// start suspends the claim first, keeping its session, and then brings it back in a session of its
// own: the runtime spawns a fresh agent, resumes none, and the claim records ses-k as abandoned. A
// claim in a turn holds the suspension for the turn's end, and the start waits until then.
//
// Things can come between the start's suspension of the claim and its bring-back, each on the
// start's first try alone, and leave the claim recording ses-k after the bring-back: the start then
// waits and gives the claim no task. An operator's resume between the switch's read of the claim's
// state and the bring-back's request runs ses-k again. An operator's resume before that read, with
// the daemon's suspension after it, leaves the switch no case for the claim it read running, and
// the claim suspended in ses-k: a task given to it there would resume ses-k at once (supervise's
// deliverResuming). The next try suspends a claim that runs again, or finds one the daemon
// suspended, and starts the fresh agent, which it gives the task.
//
// An operator's suspension between that read and the request states a rule of its own, which holds
// with or without the start's test after the bring-back: the rule's resume declines, and the
// delivery refuses a workflow task while the operator's suspension holds (deliverResuming,
// RuleHoldError), so the start waits with no task given; a try while that suspension stands waits
// too, and once the operator's resume runs ses-k again, the next try suspends the claim and
// starts the fresh agent, which it gives the task. The control is the same start naming a session
// the claim does not record: nothing stops the running claim, and nothing starts it again.
//
// The negative controls are the outbox's recordsLeftSession test after the bring-back deleted, and
// that test made before the switch reads the claim's state in its place, under which the start
// whose claim the operator resumed after that read gives its task to ses-k and finishes; and that
// test asking that the claim also run a process (not RunsNothing beside recordsLeftSession), under
// which the start whose claim the operator resumed before that read and the daemon suspended after
// it gives its task to the suspended claim, which resumes ses-k for it, and finishes.
func TestAStartThatLeavesAKeysSessionSuspendsItsRunningClaimAndStartsAFreshAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		leave  string
		inTurn bool
		// beforeRead and between are what comes on the start's first try alone: beforeRead between
		// suspendToLeave's answer and the switch's read of the claim's state, between after that
		// read and before the bring-back's request. "resume" is the operator's resume of the claim,
		// "operator" the operator's suspension of it and "daemon" the daemon's; "" is nothing.
		beforeRead, between string
		leaves              bool
	}{
		{"the claim is ready", "ses-k", false, "", "", true},
		{"the claim is in a turn", "ses-k", true, "", "", true},
		{"an operator resumes the claim after the switch reads its state", "ses-k", false, "", "resume", true},
		{"an operator resumes the claim before the switch reads its state and the daemon suspends it after", "ses-k", false, "resume", "daemon", true},
		{"an operator suspends the claim after the switch reads its state", "ses-k", false, "", "operator", true},
		{"the control: the start leaves another session", "ses-other", false, "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
			putOutboxIssue(t, pool, records, issue)
			tester := mustClaimToken(t, issue.Key, claim.RoleTester)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: tester, Entry: 2})
			}); err != nil {
				t.Fatalf("write the tester's phases row: %v", err)
			}
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			machine, _, err := sup.Create(ctx, supervise.Claim{Token: tester, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleTester, State: supervise.StateQueued}, "")
			if err != nil {
				t.Fatalf("create the tester's claim: %v", err)
			}
			runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, notices: &outboxPublisher{},
				trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				},
			}
			if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: tester, Exempt: true}); err != nil {
				t.Fatalf("spawn key k's agent: %v", err)
			}
			launch := machine.Claim().Generation
			if err := machine.Handle(ctx, supervise.RequestRegister{Claim: tester, Generation: launch, Session: "ses-k", SessionFile: "/tmp/k.jsonl"}); err != nil {
				t.Fatalf("register key k's agent: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestReady{Claim: tester, Generation: launch, Session: "ses-k"}); err != nil {
				t.Fatalf("ready key k's agent: %v", err)
			}
			if tc.inTurn {
				if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: tester}); err != nil {
					t.Fatalf("key k's agent's turn: %v", err)
				}
			}
			suspends, spawns, resumes := len(rt.CallsOf("Suspend")), len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume"))

			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Phase: phase.Testing,
				Entry: 2, Task: "Test the change.", Generation: 1, LeaveSession: tc.leave}, time.Now())
			start.ID = 81
			task := fmt.Sprintf("%s%d", outboxDeliveryPrefix, start.ID)
			// resumeKeyK is the operator's resume of the suspended claim: it resumes ses-k, whose
			// agent registers and is ready again.
			resumeKeyK := func() {
				t.Helper()
				if err := machine.Handle(ctx, supervise.RequestResume{Claim: tester, By: supervise.SuspendedByOperator}); err != nil {
					t.Fatalf("the operator's resume of the claim: %v", err)
				}
				again := machine.Claim().Generation
				if err := machine.Handle(ctx, supervise.RequestRegister{Claim: tester, Generation: again, Session: "ses-k", SessionFile: "/tmp/k.jsonl"}); err != nil {
					t.Fatalf("register key k's resumed agent: %v", err)
				}
				if err := machine.Handle(ctx, supervise.RequestReady{Claim: tester, Generation: again, Session: "ses-k"}); err != nil {
					t.Fatalf("ready key k's resumed agent: %v", err)
				}
			}
			// waits runs the start once more, which must wait with the claim in ses-k, running a
			// process where runs says so, and holding no task of the start.
			waits := func(when string, runs bool) {
				t.Helper()
				if err := runner.execute(ctx, start); !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("the start %s = %v, want a wait", when, err)
				}
				if got := machine.Claim(); got.RunsNothing() == runs || got.Session != "ses-k" || (got.Pending != nil && got.Pending.ID == task) {
					t.Fatalf("after the start %s the claim is %s in session %q holding task %+v; want it in ses-k, running a process %t, and given no task of the start",
						when, got.State, got.Session, got.Pending, runs)
				}
			}
			// act is what comes in one window: the operator's resume, the operator's suspension or
			// the daemon's suspension of the claim, or nothing.
			act := func(what string) {
				t.Helper()
				switch what {
				case "resume":
					resumeKeyK()
				case "operator", "daemon":
					by := supervise.SuspendedByOperator
					if what == "daemon" {
						by = supervise.SuspendedByDaemon
					}
					if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: tester, By: by, Reason: "the test stops it"}); err != nil {
						t.Fatalf("the %s's suspension of the claim: %v", what, err)
					}
				}
			}
			if tc.beforeRead != "" || tc.between != "" {
				read, brought := false, false
				runner.beforeStateRead = func(record.OutboxRow) {
					if !read {
						read = true
						act(tc.beforeRead)
					}
				}
				runner.beforeBringBack = func(record.OutboxRow) {
					if !brought {
						brought = true
						act(tc.between)
					}
				}
				switch tc.between {
				case "resume":
					waits("whose claim the operator resumed in ses-k after the switch read its state", true)
				case "daemon":
					waits("whose claim the operator resumed before the switch read its state and the daemon suspended after", false)
					if by := machine.Claim().SuspendedBy; by != supervise.SuspendedByDaemon {
						t.Fatalf("the claim is suspended by %s, want the daemon", by)
					}
				case "operator":
					waits("whose claim the operator suspended in ses-k after the switch read its state", false)
					if by := machine.Claim().SuspendedBy; by != supervise.SuspendedByOperator {
						t.Fatalf("the claim is suspended by %s, want the operator", by)
					}
					waits("while the operator's suspension stands", false)
					resumeKeyK()
					if got := machine.Claim(); got.RunsNothing() || got.Session != "ses-k" || (got.Pending != nil && got.Pending.ID == task) {
						t.Fatalf("after the operator's resume the claim is %s in session %q holding task %+v; want it running ses-k with no task of the start",
							got.State, got.Session, got.Pending)
					}
				}
				if !read || !brought {
					t.Fatalf("the start's first try passed the window before the switch's read %t and the window after it %t, want both", read, brought)
				}
			}
			if tc.inTurn {
				if err := runner.execute(ctx, start); !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("the start during key k's turn = %v, want a wait", err)
				}
				if view := machine.View(); !view.SuspensionHeld || view.State != supervise.StateWorking || machine.Claim().Session != "ses-k" {
					t.Fatalf("the claim is %s in session %q with a suspension held = %t, want working in ses-k with the suspension held",
						view.State, machine.Claim().Session, view.SuspensionHeld)
				}
				if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: tester}); err != nil {
					t.Fatalf("end key k's agent's turn: %v", err)
				}
			}
			if err := runner.execute(ctx, start); err != nil {
				t.Fatalf("the start: %v", err)
			}

			suspended, spawned, resumed := len(rt.CallsOf("Suspend"))-suspends, len(rt.CallsOf("Spawn"))-spawns, len(rt.CallsOf("Resume"))-resumes
			got := machine.Claim()
			if !tc.leaves {
				if suspended != 0 || spawned != 0 || resumed != 0 || got.Session != "ses-k" || got.Abandoned.Session != "" {
					t.Fatalf("the start stopped the claim %d times, spawned %d and resumed %d, and the claim records %q and abandoned %q; want the running claim left in ses-k",
						suspended, spawned, resumed, got.Session, got.Abandoned.Session)
				}
				return
			}
			wantSuspends, wantResumes := 1, 0
			if tc.between != "" {
				// The operator's one resume, and two suspensions that stop a process: the start's
				// two, or the start's and the daemon's (an operator's suspension of a claim already
				// suspended stops none).
				wantSuspends, wantResumes = 2, 1
			}
			if suspended != wantSuspends || spawned != 1 || resumed != wantResumes {
				t.Fatalf("the start stopped the claim %d times, spawned %d and resumed %d; want %d suspensions, one fresh agent and %d resumes, none of them the start's",
					suspended, spawned, resumed, wantSuspends, wantResumes)
			}
			if got.Session != "" || got.Abandoned.Session != "ses-k" || got.State != supervise.StateLaunching {
				t.Fatalf("the claim is %s, records %q and abandoned %q; want it launching with no session and ses-k abandoned", got.State, got.Session, got.Abandoned.Session)
			}
			if got.Pending == nil || got.Pending.ID != task {
				t.Fatalf("the claim holds task %+v, want the start's task %s, for its fresh agent", got.Pending, task)
			}
		})
	}
}

// The tester's claim failed recording key k's session, ses-k, with its launch budgets spent, when a
// start of the tester arrives marked with that session to leave, and the start's retry of the
// claim meets the window after a refused claim write's read: the store refused the retry's own
// admission (AdmitClaim) on the start's first try and read the claim's row back (supervise's
// reread). In the window the retry makes no admission and answers a wait until the window's end
// (supervise's leaveWaits), the claim as the retry found it: failed in ses-k, with its spent
// budgets and no task of the start, and with no launch left for the window's end to make; a second
// try while the window lasts waits the same way. The first try after the window's end brings the
// claim back leaving ses-k within its own decision: the retry's admission starts its budgets over,
// the claim records ses-k as abandoned, and a fresh agent is spawned that holds the start's task.
// It holds for the workflow's retry and for its retry in a new session, which clears the session
// its start leaves before revive reads it (supervise's retry).
//
// The negative controls are two code changes, each failing one case. The first deletes revive's
// leaveWaits call (supervise/lifecycle.go), so revive makes the workflow's retry's leaving
// bring-back at the window's end: the start reads the claim launching in ses-k and waits, its next
// try suspends that launch, the window's end then leaves the claim suspended with the retry's
// admission never made, and the try after it resumes the claim by rule in a fresh agent with the
// failed run's budgets. The second deletes retry's own leaveWaits call (supervise/table.go), under
// which the retry in a new session does the same.
func TestAStartThatLeavesTheSessionOfAFailedClaimWaitsOutTheWriteWindowBeforeItsRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fresh bool
	}{
		{"the workflow's retry", false},
		{"the workflow's retry in a new session", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
			putOutboxIssue(t, pool, records, issue)
			tester := mustClaimToken(t, issue.Key, claim.RoleTester)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: tester, Entry: 2})
			}); err != nil {
				t.Fatalf("write the tester's phases row: %v", err)
			}
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			// The clock is held, so the window, Timeouts.Probe long, opens and ends where the case
			// moves it, and every timer waits for the case to fire it.
			clock := &heldClock{}
			clock.advance(0)
			sup.deps.Clock = clock
			probe := sup.deps.Timeouts.Probe
			claims := sup.deps.Store.(*outboxClaimStore)
			spent := supervise.Budgets{LaunchFailures: 2, Deaths: 1}
			machine, _, err := sup.Create(ctx, supervise.Claim{Token: tester, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleTester, State: supervise.StateFailed, Generation: 1, Session: "ses-k", SessionFile: "/tmp/k.jsonl",
				Budgets: spent, Failure: "launch failures ran out", FailureCause: supervise.CauseNeverRegistered, FailedAt: clock.Now()}, "")
			if err != nil {
				t.Fatalf("create the tester's failed claim: %v", err)
			}
			runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, notices: &outboxPublisher{},
				trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				},
			}
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Phase: phase.Testing,
				Entry: 2, Task: "Test the change.", Generation: 1, LeaveSession: "ses-k", FreshSession: tc.fresh}, time.Now())
			start.ID = 81
			task := fmt.Sprintf("%s%d", outboxDeliveryPrefix, start.ID)
			suspends, spawns, resumes := len(rt.CallsOf("Suspend")), len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume"))

			// The store refuses the claim writes from the start's first bring-back on, which is the
			// retry's admission, and takes them again once that try has answered.
			refusal := &supervise.RowRefusedError{Rule: supervise.RuleJSONEncode, Err: errors.New("the test refuses the row")}
			refused := false
			runner.beforeBringBack = func(record.OutboxRow) {
				if !refused {
					refused = true
					claims.refuse(refusal)
				}
			}
			if err := runner.execute(ctx, start); err == nil || errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the try whose admission the store refused = %v, want the refusal", err)
			}
			claims.refuse(nil)
			if got := machine.Claim(); got.State != supervise.StateFailed || got.Session != "ses-k" || got.Budgets != spent {
				t.Fatalf("after the refused admission the claim is %s in %q with budgets %+v, want it failed in ses-k with %+v, as its row holds it",
					got.State, got.Session, got.Budgets, spent)
			}

			clock.advance(probe / 2)
			for _, try := range []string{"the try inside the window", "a second try inside the window"} {
				err := runner.execute(ctx, start)
				if !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("%s = %v, want a wait", try, err)
				}
				if got := machine.Claim(); got.Session != "ses-k" || (got.Pending != nil && got.Pending.ID == task) {
					t.Fatalf("after %s the claim is %s in %q holding task %+v, want it in ses-k given no task of the start",
						try, got.State, got.Session, got.Pending)
				}
				if got := machine.Claim(); got.State != supervise.StateFailed || got.Budgets != spent {
					t.Errorf("after %s the claim is %s with budgets %+v, want it failed with %+v, as the retry found it",
						try, got.State, got.Budgets, spent)
				}
			}

			// The window's end runs every launch the window held over the claim: one held at a try
			// inside it waits half a probe, to that end.
			clock.advance(probe)
			if fired := clock.fire(probe / 2); fired != 0 {
				t.Errorf("the window's end ran %d launches it held over the claim, want none: the retry left none in the window", fired)
			}
			if err := runner.execute(ctx, start); err != nil {
				t.Fatalf("the try after the window's end: %v", err)
			}

			suspended, spawned, resumed := len(rt.CallsOf("Suspend"))-suspends, len(rt.CallsOf("Spawn"))-spawns, len(rt.CallsOf("Resume"))-resumes
			got := machine.Claim()
			if suspended != 0 || spawned != 1 || resumed != 0 {
				t.Fatalf("the start stopped the claim %d times, spawned %d and resumed %d; want no stop, one fresh agent and no resume of ses-k",
					suspended, spawned, resumed)
			}
			if got.State != supervise.StateLaunching || got.Session != "" || got.Abandoned.Session != "ses-k" || got.Budgets != (supervise.Budgets{}) {
				t.Fatalf("the claim is %s, records %q and abandoned %q with budgets %+v; want it launching with no session and ses-k abandoned, its budgets started over by the retry",
					got.State, got.Session, got.Abandoned.Session, got.Budgets)
			}
			if got.Pending == nil || got.Pending.ID != task {
				t.Fatalf("the claim holds task %+v, want the start's task %s, for its fresh agent", got.Pending, task)
			}
		})
	}
}
