package supervise

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// stepStands is a request's standing (Standing) for a step its issue still asks for.
func stepStands(ctx context.Context) context.Context {
	return Standing(ctx, func(context.Context) (bool, error) { return true, nil })
}

// A claim whose agent's next step is of another role takes that role while it runs no process: the
// store holds the new role, and the next generation launches with it on the same claim and the same
// session, so the agent does that step with its role's prompt and App. A claim that kept its role
// would do the tester's step as the implementer.
func TestARerolePersistsTheRoleAndRelaunchesOnTheSameSession(t *testing.T) {
	h := newHarness(t)
	h.reach(StateIdle)
	h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator})

	if err := h.m.Rerole(stepStands(context.Background()), claim.RoleTester); err != nil {
		t.Fatalf("re-role the suspended claim: %v", err)
	}
	if stored := h.store.load(h.token); stored.Role != claim.RoleTester {
		t.Fatalf("the stored claim's role = %s, want tester", stored.Role)
	}

	h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
	resume := h.wantCalls("Resume", 1)[0]
	if resume.Spec.Role != claim.RoleTester || resume.Spec.Claim != testToken || resume.Spec.ResumeSessionFile != sessionFile {
		t.Fatalf("relaunched %+v, want the tester's role on %s resuming %s", resume.Spec, testToken, sessionFile)
	}
}

// A claim that still runs a process keeps its role: its process was started with the role's prompt
// and App, so the re-role is refused and the store is not written.
func TestAReroleOfAClaimThatRunsAProcessIsRefused(t *testing.T) {
	h := newHarness(t)
	h.reach(StateIdle)

	err := h.m.Rerole(stepStands(context.Background()), claim.RoleTester)
	if !errors.Is(err, ErrRunsAProcess) {
		t.Fatalf("the re-role of an idle claim = %v, want ErrRunsAProcess", err)
	}
	if got := h.claim().Role; got != claim.RoleImplementer {
		t.Fatalf("the claim's role = %s, want implementer", got)
	}
	if stored := h.store.load(h.token); stored.Role != claim.RoleImplementer {
		t.Fatalf("the stored claim's role = %s, want implementer", stored.Role)
	}
}

// The step a re-role is for is judged again under the machine's lock, on the record as it stands
// then (Standing): a step the issue has left since the start read it is ErrStepLeft, and a reading
// that fails is that failure. Either way the claim keeps its role and the store is not written.
// The control is the same re-role of a step that stands.
func TestAReroleForAStepTheIssueLeftIsRefused(t *testing.T) {
	failed := errors.New("the record did not answer")
	for _, tc := range []struct {
		name   string
		stands func(context.Context) (bool, error)
		want   error
	}{
		{name: "a step the issue still asks for", stands: func(context.Context) (bool, error) { return true, nil }},
		{name: "a step the issue has left", stands: func(context.Context) (bool, error) { return false, nil }, want: ErrStepLeft},
		{name: "a reading of the step that fails", stands: func(context.Context) (bool, error) { return false, failed }, want: failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			h.must(RequestSuspend{Claim: testToken, By: SuspendedByDaemon})

			err := h.m.Rerole(Standing(context.Background(), tc.stands), claim.RoleTester)
			if tc.want == nil {
				if err != nil || h.store.load(h.token).Role != claim.RoleTester {
					t.Fatalf("the re-role of a step that stands = %v, stored role %s; want the tester's", err, h.store.load(h.token).Role)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("the re-role = %v, want %v", err, tc.want)
			}
			if got, stored := h.claim().Role, h.store.load(h.token).Role; got != claim.RoleImplementer || stored != claim.RoleImplementer {
				t.Fatalf("the claim holds %s and the store %s, want the implementer in both", got, stored)
			}
		})
	}
}

// A claim that takes another role keeps its session, so the transcript its next generation resumes
// can hold a GitHub token of the earlier role's App that the agent printed, which GitHub accepts
// for up to an hour. The first prompt the agent takes in its new role says that every such token is
// no longer its to use, though GitHub may accept it until it expires, and that its gh and git now
// act as the new role's App; a later prompt says it no more. A daemon restart between the re-role
// and that prompt loses none of it. The control is the same claim suspended, restarted and resumed
// in the role it held: no prompt of its next generation carries that sentence (roleChangedTask).
func TestTheFirstPromptAfterARoleChangeSaysTheEarlierRolesTokensAreNoLongerItsOwn(t *testing.T) {
	for _, tc := range []struct {
		name string
		role claim.Role
		says bool
	}{
		{"a claim that took another role", claim.RoleTester, true},
		{"a claim that kept its role", claim.RoleImplementer, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			h.must(RequestSuspend{Claim: testToken, By: SuspendedByDaemon})
			if err := h.m.Rerole(stepStands(context.Background()), tc.role); err != nil {
				t.Fatalf("give the suspended claim the %s's role: %v", tc.role, err)
			}
			h.restart()
			before := len(h.prompts())
			h.must(RequestRuleResume{Claim: testToken, Reason: "its agent's next step is the " + string(tc.role) + "'s"})
			h.relaunched()
			// The suspension's record of what it ended can reach the agent first, in a delivery of
			// the daemon's own; a claim that holds none is given the step's task.
			if h.claim().Pending == nil {
				h.must(RequestDeliver{Claim: testToken, Task: "test the change"})
			}
			sent := h.prompts()[before:]
			if len(sent) == 0 {
				t.Fatal("the resumed generation was sent no prompt")
			}
			first := sent[0].Message
			told := strings.TrimSuffix(roleChangedTask(h.claim()), "\n\n")
			if got := strings.Contains(first, told); got != tc.says {
				t.Fatalf("the resumed generation's first prompt says the earlier role's tokens are void = %v, want %v: %q",
					got, tc.says, first)
			}

			h.must(StreamTurnStart{Claim: testToken})
			h.must(StreamTurnEnd{Claim: testToken})
			before = len(h.prompts())
			h.must(RequestDeliver{Claim: testToken, Task: "test it again"})
			later := h.prompts()[before:]
			if len(later) == 0 {
				t.Fatal("the second task was sent as no prompt, so nothing here reads whether it repeats the sentence")
			}
			for _, prompt := range later {
				if strings.Contains(prompt.Message, told) {
					t.Fatalf("a prompt after the one a turn took says the earlier role's tokens are void again: %q", prompt.Message)
				}
			}
		})
	}
}

// A re-roled generation can come back holding no task and no untold record of what its let-go
// ended: the suspension's record was told already, and nothing else gives the claim a delivery. It
// is still told at its ready, in a delivery of the daemon's own that carries the sentence alone, so
// no turn another input starts runs in the new role before a prompt says the earlier role's tokens
// are no longer the agent's to use. The control is the same claim in the role it kept, which is
// sent nothing.
func TestARoleChangeIsToldToAGenerationThatHoldsNoTask(t *testing.T) {
	for _, tc := range []struct {
		name string
		role claim.Role
		told bool
	}{
		{"a claim that took another role", claim.RoleTester, true},
		{"a claim that kept its role", claim.RoleImplementer, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			h.must(RequestSuspend{Claim: testToken, By: SuspendedByDaemon})
			if err := h.m.Rerole(stepStands(context.Background()), tc.role); err != nil {
				t.Fatalf("give the suspended claim the %s's role: %v", tc.role, err)
			}
			stored := h.store.load(h.token)
			stored.EndedWork.Told = true
			if err := h.store.PutClaim(h.ctx, stored); err != nil {
				t.Fatalf("mark the suspension's record told: %v", err)
			}
			h.restart()
			if h.claim().Pending != nil || h.claim().EndedWork.Tells() {
				t.Fatalf("the claim holds %+v and a record that tells = %v, want neither", h.claim().Pending, h.claim().EndedWork.Tells())
			}

			before := len(h.prompts())
			h.must(RequestRuleResume{Claim: testToken, Reason: "its agent's next step is the " + string(tc.role) + "'s"})
			h.relaunched()
			sent := h.prompts()[before:]
			if !tc.told {
				if len(sent) != 0 {
					t.Fatalf("the generation of a claim that kept its role was sent %+v, want nothing", sent)
				}
				return
			}
			told := strings.TrimSuffix(roleChangedTask(h.claim()), "\n\n")
			if len(sent) != 1 || !strings.Contains(sent[0].Message, told) {
				t.Fatalf("the re-roled generation was sent %+v, want one prompt that says the earlier role's tokens are no longer its to use", sent)
			}
		})
	}
}

// A phase row's entry is its role's own (record.PhaseRowOf), so the tester's first entry on a key
// is 1 whatever entry the implementer's step reached. A key's claim given the implementer's entry 1,
// whose worker served it, takes the tester's role for the tester's step at the tester's entry 1:
// the re-role starts over the numbers the claim keeps of the entries it was handed (Claim.GivenEntry,
// ServedEntry and Handshake) in the write that stores the role, so the claim the store holds reads
// as given nothing until the tester's start queues its task, which is what the record reads as a
// role owed its entry (workflow.OwedEntry). The tester's start then queues its task, the claim is
// recorded as given the tester's entry 1 with a handshake of that task, and the relaunched agent is
// sent the task at its ready. A claim that kept the implementer's numbers declines the tester's
// task as work it was given already (queue's given), and reads as level with that entry.
func TestAReroledClaimIsGivenTheNewRolesEntryThoughTheEarlierRoleReachedIt(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:40", Row: 40,
		Phase: phase.Implementing, Generation: 7, Entry: 1})
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 1 || c.Handshake.Entry != 1 || c.Handshake.ConfirmedAt.IsZero() {
		t.Fatalf("the implementer's claim was given entry %d and served entry %d with the handshake %+v, want entry 1 given, served and confirmed: the case's premise",
			c.GivenEntry, c.ServedEntry, c.Handshake)
	}
	h.must(RequestSuspend{Claim: testToken, Reason: "its agent's next work on LEGION-208 is the tester's", By: SuspendedByDaemon})

	if err := h.m.Rerole(stepStands(context.Background()), claim.RoleTester); err != nil {
		t.Fatalf("give the suspended claim the tester's role: %v", err)
	}
	for where, c := range map[string]Claim{"in memory": h.claim(), "in the store": h.store.load(testToken)} {
		if c.Role != claim.RoleTester || c.GivenEntry != 0 || c.ServedEntry != 0 || !sameHandshake(c.Handshake, EntryHandshake{}) {
			t.Fatalf("%s the re-roled claim holds the role %s, given entry %d and served entry %d with the handshake %+v; want the tester's, given and served no entry, with no handshake: the tester's entry 1 is owed to it",
				where, c.Role, c.GivenEntry, c.ServedEntry, c.Handshake)
		}
	}

	// The tester's start brings the claim back and then hands it the step's task, as the outbox's
	// start does.
	before := len(h.prompts())
	h.must(RequestRuleResume{Claim: testToken, Reason: "its agent's next step is the tester's"})
	h.must(RequestDeliver{Claim: testToken, Task: "test the change", ID: "outbox:41", Row: 41,
		Phase: phase.Testing, Generation: 7, Entry: 1})
	queued := h.claim().Pending
	if queued == nil || queued.ID != "outbox:41" || queued.Entry != 1 {
		t.Fatalf("the tester's start of its entry 1 left %+v pending, want its task queued: the claim was given none of the tester's entries", queued)
	}
	h.relaunched()
	sent := h.prompts()[before:]
	if len(sent) == 0 || !strings.Contains(sent[0].Message, "test the change") {
		t.Fatalf("the relaunched tester was sent %+v, want the tester's task in its first prompt", sent)
	}
	want := EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued.QueuedAt}
	if c := h.claim(); c.GivenEntry != 1 {
		t.Fatalf("after the tester's task the claim was given entry %d, want the tester's 1", c.GivenEntry)
	}
	h.wantHandshake("once the tester's task is queued,", want)
}

// A re-role retires the task the claim holds of the earlier role's work, whichever work it is: a
// phase entry's task, a look's of the issue's production check and the retro's after the close
// each name the work of the role whose start gave them (Delivery.Phase, CheckLook, RetroRun), and
// kept, each would reach the agent in its new role, as the new role's App. The claim then holds no
// task of the earlier role, in memory or in the store, but the daemon's own delivery of the role
// change. A task of no role's work — an operator's own, the daemon's delivery of a relaunch's
// record, a wake's — is left where it is.
//
// The control is Rerole retiring a task of a phase alone: the re-roled claim still holds the look's
// task and the retro's.
func TestAReroleRetiresEveryTaskOfTheEarlierRolesWorkAndKeepsATaskOfNoRole(t *testing.T) {
	opened := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		task    Delivery
		retired bool
	}{
		{name: "a phase entry's task", retired: true,
			task: Delivery{ID: "outbox:40", Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1}},
		{name: "a look's task", retired: true,
			task: Delivery{ID: "outbox:41", Task: "Production check of LEGION-209.", Generation: 7, CheckLook: CheckLook{Look: 1, OpenedAt: opened}, LookID: "look-1"}},
		{name: "the retro's task", retired: true,
			task: Delivery{ID: "outbox:42", Task: "The retro of LEGION-209.", Generation: 7, RetroRun: 7}},
		{name: "an operator's own task", task: Delivery{ID: "operator-task", Task: "look at the logs"}},
		{name: "the daemon's delivery of a relaunch's record", task: Delivery{ID: relaunchTaskID()}},
		{name: "a wake's task", task: Delivery{ID: "outbox:43", Task: "Your pod came back: a message waits for you.", Generation: 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			h.must(RequestSuspend{Claim: testToken, By: SuspendedByDaemon})
			tc.task.QueuedAt = h.clock.Now()
			if err := h.store.PutDelivery(h.ctx, h.token, tc.task); err != nil {
				t.Fatalf("store the suspended claim's task: %v", err)
			}
			h.restart()
			if p := h.claim().Pending; p == nil || p.ID != tc.task.ID {
				t.Fatalf("the suspended claim holds %+v, want the task %s: the case's premise", p, tc.task.ID)
			}

			if err := h.m.Rerole(stepStands(context.Background()), claim.RoleTester); err != nil {
				t.Fatalf("give the suspended claim the tester's role: %v", err)
			}
			for where, c := range map[string]Claim{"in memory": h.claim(), "in the store": h.store.load(testToken)} {
				if kept := c.Pending != nil && c.Pending.ID == tc.task.ID; kept == tc.retired {
					t.Fatalf("%s the re-roled claim holds %+v; want the task %s kept: %t", where, c.Pending, tc.task.ID, !tc.retired)
				}
				if tc.retired && HoldsTask(c.Pending) {
					t.Fatalf("%s the re-roled claim holds the task %+v, want no task: the earlier role's is retired", where, c.Pending)
				}
			}
		})
	}
}

// A start that gives the claim another role waits, with nothing of the claim changed, while the
// claim holds the task untakenRoleWorkStands names (ReroleWaits): a phase entry's task whose entry
// still holds, a look's task of the check's current look and the retro's task while the retro is
// open, each queued on a claim whose agent is still coming up, and the retro's task a claim
// suspended since kept. That task's turn runs first, in the role the claim holds. The controls do
// not wait: each of those tasks once its work has ended, a task a turn has taken, a task of no
// role's work, the retro's task a failed claim kept, which it sends only at a start's retry, and a
// start of the role the claim holds already.
func TestAReroleWaitsForAnUntakenTaskOfTheRolesWorkThatStands(t *testing.T) {
	opened := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	phaseTask := RequestDeliver{Claim: testToken, ID: "outbox:40", Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1}
	lookTask := RequestDeliver{Claim: testToken, ID: "outbox:41", Task: "Production check of LEGION-209.", Generation: 7,
		CheckLook: CheckLook{Look: 1, OpenedAt: opened}, LookID: "look-1"}
	retroTask := RequestDeliver{Claim: testToken, ID: "outbox:42", Task: "The retro of LEGION-209.", Generation: 7, RetroRun: 7}
	// launching queues task on the claim while its agent is still coming up.
	launching := func(task RequestDeliver) func(h *harness) {
		return func(h *harness) {
			h.reach(StateRegistered)
			h.must(task)
		}
	}
	// kept leaves the claim in state holding the retro's task, as the store keeps a claim that runs
	// nothing and kept its task through its let-go.
	kept := func(state ClaimState) func(h *harness) {
		return func(h *harness) {
			h.reach(StateIdle)
			h.must(RequestSuspend{Claim: testToken, By: SuspendedByDaemon})
			c := h.store.load(testToken)
			c.State = state
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				h.t.Fatalf("store the claim %s: %v", state, err)
			}
			d := Delivery{ID: retroTask.ID, Task: retroTask.Task, Generation: retroTask.Generation, RetroRun: retroTask.RetroRun, QueuedAt: h.clock.Now()}
			if err := h.store.PutDelivery(h.ctx, h.token, d); err != nil {
				h.t.Fatalf("store the %s claim's task: %v", state, err)
			}
			h.restart()
		}
	}
	for _, tc := range []struct {
		name  string
		holds func(h *harness)
		task  string
		ended bool
		role  claim.Role
		waits bool
	}{
		{name: "a phase entry's task whose entry still holds", holds: launching(phaseTask), task: phaseTask.ID, waits: true},
		{name: "a look's task of the check's current look", holds: launching(lookTask), task: lookTask.ID, waits: true},
		{name: "the retro's task while the retro is open", holds: launching(retroTask), task: retroTask.ID, waits: true},
		{name: "the retro's task a suspended claim kept", holds: kept(StateSuspended), task: retroTask.ID, waits: true},
		{name: "control: a phase entry's task whose entry has ended", holds: launching(phaseTask), task: phaseTask.ID, ended: true},
		{name: "control: a look's task whose look has ended", holds: launching(lookTask), task: lookTask.ID, ended: true},
		{name: "control: the retro's task once the retro has ended", holds: launching(retroTask), task: retroTask.ID, ended: true},
		{name: "control: a task a turn has taken", task: retroTask.ID, holds: func(h *harness) {
			h.reach(StateReady)
			h.must(retroTask)
			h.must(StreamTurnStart{Claim: testToken})
		}},
		{name: "control: a task of no role's work", holds: launching(RequestDeliver{Claim: testToken, ID: "operator-task", Task: "look at the logs"}), task: "operator-task"},
		{name: "control: the retro's task a failed claim kept", holds: kept(StateFailed), task: retroTask.ID},
		{name: "control: a start of the role the claim holds", holds: launching(retroTask), task: retroTask.ID, role: claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return !tc.ended, nil }
			h.deps.LookHolds = func(context.Context, string, CheckLook, string) (bool, error) { return !tc.ended, nil }
			h.deps.RetroAfterCloseHolds = func(context.Context, string, RetroRun) (bool, error) { return !tc.ended, nil }
			c := queuedClaim()
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			tc.holds(h)
			before := h.claim()
			if before.Pending == nil || before.Pending.ID != tc.task {
				t.Fatalf("the claim holds %+v, want the task %s: the case's premise", before.Pending, tc.task)
			}
			role := tc.role
			if role == "" {
				role = claim.RoleTester
			}

			err := h.m.ReroleWaits(context.Background(), role)
			if !tc.waits {
				if err != nil {
					t.Fatalf("the re-role into the %s = %v, want it let through", role, err)
				}
				return
			}
			if !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the re-role into the %s = %v, want a wait for the task's turn", role, err)
			}
			after := h.claim()
			if after.State != before.State || after.Role != before.Role || after.SuspensionHeld || after.Pending == nil || after.Pending.ID != tc.task {
				t.Fatalf("after the wait the claim is %s as the %s, a suspension held: %t, holding %+v; want it %s as the %s holding the task %s, nothing of it changed",
					after.State, after.Role, after.SuspensionHeld, after.Pending, before.State, before.Role, tc.task)
			}
		})
	}
}

// A suspension a re-role asked (RequestSuspend.Rerole) and the claim holds gives way, wherever it
// would land, to the task untakenRoleWorkStands names (giveWayToRoleWork), and the claim goes on
// running and sends that task:
//
//   - the retro's task queued while the claim launches is sent at the agent's ready (ready), and
//     one queued during a turn at that turn's end (turnEnded);
//   - one queued after the runtime refused the hold's stop at the agent's ready is sent when the
//     hold's timer tries the stop again (suspendAtTimeout), or at the agent's next ready
//     (reready), each readying the claim as that ready would (finishReady); one queued after a
//     refused stop at the turn's end is sent at that timer, and one queued before a turn the agent
//     then started on its own at that turn's end, neither readying it;
//   - one queued during a compaction is sent at the compaction's end (compactEnded);
//   - one a death, or a stale address, took back from its turn is sent again to the process
//     relaunched after it (died, replaceNow), and so is one a death took back whose relaunch then
//     waits for its paced turn, at that turn (wakeNow);
//   - one a launch whose write failed kept is sent to the process its retry starts
//     (relaunchAgain), and one whose last prompt met the prompt-failure limit to the process the
//     retirement relaunches (chargePrompt), the hold put on the machine there as no request can.
//
// The controls land the hold and leave the claim suspended, holding the task unsent: a suspension
// of the daemon's that no re-role asked, at each of those places, and a re-role's whose retro has
// ended. So does a hold another suspension also reached (reroleMark): an operator's suspension
// that reached the re-role's, before it or after it, during a turn or while the claim launches,
// which lands as the operator's, and the re-role's that reached, while the claim launches, a
// suspension of the daemon's that no re-role asked.
func TestAReroleHeldSuspensionGivesWayToAnUntakenTaskOfTheRolesWork(t *testing.T) {
	retroTask := RequestDeliver{Claim: testToken, ID: "outbox:42", Task: "The retro of LEGION-209.", Generation: 7, RetroRun: 7}
	reroles := RequestSuspend{Claim: testToken, By: SuspendedByDaemon, Reason: "its agent's next work on LEGION-209 is the tester's", Rerole: true}
	daemons := RequestSuspend{Claim: testToken, By: SuspendedByDaemon, Reason: "the tree LEGION-209 lingers"}
	operators := RequestSuspend{Claim: testToken, By: SuspendedByOperator, Reason: "the operator drains the daemon"}
	// opened is the record's read of the retro after the close, open as open says.
	opened := func(open bool) func(context.Context, string, RetroRun) (bool, error) {
		return func(context.Context, string, RetroRun) (bool, error) { return open, nil }
	}
	// claimed is a machine over the queued claim, whose retro is open as open says.
	claimed := func(t *testing.T, open bool) *harness {
		t.Helper()
		h := newBareHarness(t)
		h.deps.RetroAfterCloseHolds = opened(open)
		c := queuedClaim()
		if err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatal(err)
		}
		h.start(c)
		return h
	}
	// held asks each of asked of the claim, and each is held.
	held := func(h *harness, asked []RequestSuspend) {
		h.t.Helper()
		for _, suspend := range asked {
			if err := h.handle(suspend); !errors.Is(err, ErrSuspendHeld) {
				h.t.Fatalf("the suspension %q by %s = %v, want it held: the case's premise", suspend.Reason, suspend.By, err)
			}
		}
	}
	// refusedStop is the runtime refusing the stop of the held suspension that reach lands.
	refusedStop := func(h *harness, reach func() error) {
		h.t.Helper()
		h.rt.FailSuspend(errBoom)
		if err := reach(); !errors.Is(err, errBoom) {
			h.t.Fatalf("the held suspension's stop = %v, want the runtime's refusal: the case's premise", err)
		}
		h.rt.FailSuspend(nil)
	}
	// A place is where a held suspension stands over the retro's task: reach brings a claim there
	// under the suspensions asked, holding that task, and answers the event at which the hold lands
	// or gives way; goesOn, where it is not nil, is what a claim whose hold gave way meets before
	// the task's send. readies is whether the claim whose hold gave way is readied at that event
	// (finishReady), which writes its ready and reports it (Machine.OnDurableState): no other branch
	// does either, so a wrong branch there fails the case however the task goes on.
	type place struct {
		reach   func(t *testing.T, open bool, asked []RequestSuspend) (*harness, func())
		goesOn  func(h *harness)
		readies bool
	}
	launching := place{
		reach: func(t *testing.T, open bool, asked []RequestSuspend) (*harness, func()) {
			h := claimed(t, open)
			h.reach(StateLaunching)
			held(h, asked)
			h.must(retroTask)
			return h, func() {
				h.connect()
				h.register()
				h.ready()
			}
		},
		readies: true,
	}
	inATurn := place{reach: func(t *testing.T, open bool, asked []RequestSuspend) (*harness, func()) {
		h := claimed(t, open)
		h.reach(StateWorking)
		held(h, asked)
		h.must(retroTask)
		return h, func() { h.must(StreamTurnEnd{Claim: testToken}) }
	}}
	// refusedAtReady is a claim whose hold's stop the runtime refused at the agent's ready, with the
	// retro's task queued after it.
	refusedAtReady := func(t *testing.T, open bool, asked []RequestSuspend) *harness {
		h := claimed(t, open)
		h.reach(StateLaunching)
		held(h, asked)
		h.connect()
		h.register()
		refusedStop(h, func() error {
			return h.handle(RequestReady{Claim: testToken, Generation: h.generation(), Session: session})
		})
		h.must(retroTask)
		return h
	}
	timerAfterTheReady := place{
		reach: func(t *testing.T, open bool, asked []RequestSuspend) (*harness, func()) {
			h := refusedAtReady(t, open, asked)
			return h, func() { h.advance(testProbe) }
		},
		readies: true,
	}
	readyAgain := place{
		reach: func(t *testing.T, open bool, asked []RequestSuspend) (*harness, func()) {
			h := refusedAtReady(t, open, asked)
			return h, func() { h.ready() }
		},
		readies: true,
	}
	// refusedAtTurnsEnd is a claim whose hold's stop the runtime refused at the turn's end, with the
	// retro's task queued after it.
	refusedAtTurnsEnd := func(t *testing.T, open bool, asked []RequestSuspend) *harness {
		h := claimed(t, open)
		h.reach(StateWorking)
		held(h, asked)
		refusedStop(h, func() error { return h.handle(StreamTurnEnd{Claim: testToken}) })
		h.must(retroTask)
		return h
	}
	timerAfterTheTurnsEnd := place{reach: func(t *testing.T, open bool, asked []RequestSuspend) (*harness, func()) {
		h := refusedAtTurnsEnd(t, open, asked)
		return h, func() { h.advance(testProbe) }
	}}
	inItsOwnTurn := place{
		reach: func(t *testing.T, open bool, asked []RequestSuspend) (*harness, func()) {
			h := refusedAtTurnsEnd(t, open, asked)
			h.must(StreamTurnStart{Claim: testToken})
			return h, func() { h.advance(testProbe) }
		},
		goesOn: func(h *harness) { h.mustQuiet(StreamTurnEnd{Claim: testToken}) },
	}
	inACompaction := place{reach: func(t *testing.T, open bool, asked []RequestSuspend) (*harness, func()) {
		h := claimed(t, open)
		h.reach(StateIdle)
		release, compacted := h.compactHeld()
		held(h, asked)
		h.must(retroTask)
		return h, func() {
			release()
			if err := <-compacted; err != nil && !errors.Is(err, ErrCompactSuspended) {
				h.t.Fatalf("the compaction answered %v, want the claim given back or the hold landed", err)
			}
			h.m.Wait()
		}
	}}
	// inItsTurn is a claim working in the turn that took the retro's task, under the suspensions
	// asked.
	inItsTurn := func(t *testing.T, open bool, asked []RequestSuspend) *harness {
		h := claimed(t, open)
		h.reach(StateReady)
		h.must(retroTask)
		h.must(StreamTurnStart{Claim: testToken})
		held(h, asked)
		return h
	}
	diesInItsTurn := place{
		reach: func(t *testing.T, open bool, asked []RequestSuspend) (*harness, func()) {
			h := inItsTurn(t, open, asked)
			return h, func() { h.observe(runtime.Gone) }
		},
		goesOn: func(h *harness) { h.relaunched() },
	}
	repointedInItsTurn := place{
		reach: func(t *testing.T, open bool, asked []RequestSuspend) (*harness, func()) {
			h := inItsTurn(t, open, asked)
			return h, func() { h.observe(runtime.StaleAddress) }
		},
		goesOn: func(h *harness) { h.relaunched() },
	}
	atAPacedRelaunchsTurn := place{
		reach: func(t *testing.T, open bool, asked []RequestSuspend) (*harness, func()) {
			h := pacedHarness(t, wakeRate, func(d *Deps) { d.RetroAfterCloseHolds = opened(open) })
			h.reach(StateReady)
			h.must(retroTask)
			h.must(StreamTurnStart{Claim: testToken})
			h.observe(runtime.Gone)
			waiting := h.wantWaitingWake(WakeLaunch)
			held(h, asked)
			return h, func() { h.advance(waiting.At.Sub(h.clock.Now())) }
		},
		goesOn: func(h *harness) { h.relaunched() },
	}
	atARelaunchsRetry := place{
		reach: func(t *testing.T, open bool, asked []RequestSuspend) (*harness, func()) {
			h := claimed(t, open)
			h.reach(StateRegistered)
			h.must(retroTask)
			h.m.deps.Runtime = &failingWritesSuspend{Runtime: h.rt, store: h.store}
			h.advance(deadline)
			h.m.deps.Runtime = h.rt
			h.store.fail("PutClaim", nil)
			held(h, asked)
			return h, func() { h.advance(testProbe) }
		},
		goesOn: func(h *harness) { h.relaunched() },
	}
	// atAPromptRetirement is a ready claim whose prompt of the retro's task meets the prompt-failure
	// limit (chargePrompt) under the suspensions asked. No request leaves a hold over that task
	// untaken there: a held suspension holds the task's send back (sendPending), one asked of a ready
	// claim lands at once, and in a turn the agent's refusal is its busy answer, charged nothing
	// (agentRefusalOutcome), and the retro's task adopts no working copy, whose refusal is charged.
	// So the hold is put on the machine as those suspensions would leave it (reroleMark), over the
	// task's last prompt, whose wait for its turn then runs out.
	atAPromptRetirement := place{
		reach: func(t *testing.T, open bool, asked []RequestSuspend) (*harness, func()) {
			h := claimed(t, open)
			h.reach(StateReady)
			h.must(retroTask)
			for range testLimits().PromptFailures - 1 {
				h.advance(testRPC)
				h.observe(runtime.Alive)
			}
			h.m.mu.Lock()
			for _, suspend := range asked {
				h.m.held = &RequestSuspend{Claim: suspend.Claim, Reason: suspend.Reason, By: suspend.By, Rerole: reroleMark(h.m.held, suspend)}
			}
			h.m.mu.Unlock()
			return h, func() { h.advance(testRPC) }
		},
		goesOn: func(h *harness) { h.relaunched() },
	}
	type giveWayCase struct {
		name  string
		at    place
		asked []RequestSuspend
		open  bool
		lands SuspendSource
	}
	var cases []giveWayCase
	for _, p := range []struct {
		name string
		at   place
	}{
		{"queued while the claim launches", launching},
		{"queued during a turn", inATurn},
		{"queued after the runtime refused the stop at the agent's ready, at the hold's timer", timerAfterTheReady},
		{"queued after the runtime refused the stop at the agent's ready, at the next ready", readyAgain},
		{"queued after the runtime refused the stop at the turn's end", timerAfterTheTurnsEnd},
		{"queued before a turn of the agent's own, after the runtime refused the stop at the turn's end", inItsOwnTurn},
		{"queued during a compaction", inACompaction},
		{"taken back by a death in its turn", diesInItsTurn},
		{"taken back by a stale address in its turn", repointedInItsTurn},
		{"taken back by a death whose relaunch waits for its paced turn", atAPacedRelaunchsTurn},
		{"kept by a launch whose write failed, at its retry", atARelaunchsRetry},
		{"sent before the hold, at the prompt retirement its last prompt's wait makes", atAPromptRetirement},
	} {
		cases = append(cases,
			giveWayCase{name: p.name, at: p.at, asked: []RequestSuspend{reroles}, open: true},
			giveWayCase{name: "control: a suspension no re-role asked, " + p.name, at: p.at, asked: []RequestSuspend{daemons}, open: true, lands: SuspendedByDaemon})
	}
	cases = append(cases,
		giveWayCase{name: "control: the retro has ended", at: launching, asked: []RequestSuspend{reroles}, lands: SuspendedByDaemon},
		giveWayCase{name: "control: an operator's suspension after the re-role's, during a turn", at: inATurn, asked: []RequestSuspend{reroles, operators}, open: true, lands: SuspendedByOperator},
		giveWayCase{name: "control: an operator's suspension before the re-role's, during a turn", at: inATurn, asked: []RequestSuspend{operators, reroles}, open: true, lands: SuspendedByOperator},
		giveWayCase{name: "control: an operator's suspension after the re-role's, while the claim launches", at: launching, asked: []RequestSuspend{reroles, operators}, open: true, lands: SuspendedByOperator},
		giveWayCase{name: "control: an operator's suspension before the re-role's, while the claim launches", at: launching, asked: []RequestSuspend{operators, reroles}, open: true, lands: SuspendedByOperator},
		giveWayCase{name: "control: the re-role's suspension after one no re-role asked, while the claim launches", at: launching, asked: []RequestSuspend{daemons, reroles}, open: true, lands: SuspendedByDaemon},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, land := tc.at.reach(t, tc.open, tc.asked)
			if held := h.claim(); !held.SuspensionHeld || held.Pending == nil || held.Pending.RetroRun != retroTask.RetroRun {
				t.Fatalf("the claim is %s holding %+v, a suspension held: %t; want the retro's task under a held suspension: the case's premise",
					held.State, held.Pending, held.SuspensionHeld)
			}
			var readied atomic.Bool
			h.m.OnDurableState(func(_ Claim, state ClaimState) {
				if state == StateReady {
					readied.Store(true)
				}
			})
			before := len(h.prompts())
			land()

			after := h.claim()
			if tc.lands != "" {
				if after.State != StateSuspended || after.SuspendedBy != tc.lands || after.Pending == nil || after.Pending.RetroRun != retroTask.RetroRun ||
					!after.Pending.ConfirmedAt.IsZero() || len(h.prompts()) != before {
					t.Fatalf("the claim is %s by %q holding %+v, sent %d prompts since; want the hold landed as the %s's, the retro's task kept unsent",
						after.State, after.SuspendedBy, after.Pending, len(h.prompts())-before, tc.lands)
				}
				return
			}
			if after.State == StateSuspended || after.SuspensionHeld || after.Pending == nil || after.Pending.RetroRun != retroTask.RetroRun {
				t.Fatalf("the claim is %s holding %+v, a suspension held: %t; want it running with the re-role's suspension dropped and the retro's task kept",
					after.State, after.Pending, after.SuspensionHeld)
			}
			if readied.Load() != tc.at.readies {
				t.Fatalf("the claim's ready was reported: %t, want %t: readied (finishReady) where the hold gave way", readied.Load(), tc.at.readies)
			}
			if tc.at.goesOn != nil {
				tc.at.goesOn(h)
			}
			sent := h.prompts()[before:]
			if len(sent) == 0 || !strings.Contains(sent[len(sent)-1].Message, retroTask.Task) {
				t.Fatalf("the claim's process was sent %+v, want the retro's task", sent)
			}
		})
	}
}
