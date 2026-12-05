package supervise

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
// in the role it held: no prompt of its next generation says anything of an earlier role.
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
			if !tc.says && strings.Contains(first, "earlier role") {
				t.Fatalf("the first prompt of a claim that kept its role names an earlier role: %q", first)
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
				if strings.Contains(prompt.Message, "earlier role") {
					t.Fatalf("a prompt after the one a turn took names an earlier role again: %q", prompt.Message)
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
// The control (the pull request records the run) is Rerole retiring a task of a phase alone, as
// before this test: the re-roled claim still holds the look's task and the retro's.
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
