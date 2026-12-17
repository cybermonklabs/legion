package supervise

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A phase task first hands the agent's working copy its role's App identity for the claim's
// issue, so a commit the task makes is authored by the bot rather than by whoever the workspace
// last named. A send the adoption stops never reaches the agent, and what the claim is charged
// for it is the split refused makes (table.go): the shim's own refusal of the working copy is the
// far side's answer about this workspace and spends the prompt budget, while a transport failure
// under the frame and a failure to mint the role's App identity — which never leaves the daemon,
// and is an outage of the App rather than a fault of this workspace — spend nothing and are
// retried for ever (INFRA-1480).
func TestAPhaseTaskAdoptsTheRoleIdentityBeforeThePrompt(t *testing.T) {
	t.Parallel()
	bot := runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}
	for _, tc := range []struct {
		name string
		// mint is what the role's App identity is answered with, and fail what the runtime
		// answers the adoption itself with.
		mint      error
		fail      error
		prompts   int
		adoptions int
		budgets   Budgets
	}{
		{name: "an adopted working copy gets the task", prompts: 1, adoptions: 1},
		{name: "a working copy the shim refuses to adopt does not, and is charged",
			fail:      adoptRefusal("jj metaedit exited 1: the git lock /w/.git/index.lock was last written 31m ago"),
			adoptions: 1, budgets: Budgets{PromptFailures: 1}},
		{name: "an adoption the transport loses is charged nothing", fail: errBoom, adoptions: 1},
		{name: "an App identity that cannot be minted is charged nothing",
			mint: errors.New("mint the implementer's installation token: the GitHub App is unreachable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			var asked []string
			h.deps.Identity = func(_ context.Context, role claim.Role, issue string) (runtime.GitIdentity, error) {
				asked = append(asked, string(role)+" "+issue)
				return bot, tc.mint
			}
			h.restart()
			if tc.fail != nil {
				h.rt.FailAdoptWorkingCopy(tc.fail)
			}
			h.launch()
			h.connect()
			h.register()
			h.ready()
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 5})
			h.wantPrompts(tc.prompts)

			adoptions := h.rt.CallsOf("AdoptWorkingCopy")
			if len(adoptions) != tc.adoptions || tc.adoptions == 1 && adoptions[0].Identity != bot {
				t.Fatalf("adoptions = %+v, want %d for %v", adoptions, tc.adoptions, bot)
			}
			if want := string(h.claim().Role) + " " + h.claim().Issue; len(asked) != 1 || asked[0] != want {
				t.Fatalf("identity asked for %v, want once for %q, the claim's role and issue", asked, want)
			}
			h.wantBudgets(tc.budgets)
			if p := h.pending(); p.Task != "implement the plan" || !p.ConfirmedAt.IsZero() {
				t.Fatalf("pending %+v, want the task still queued for the next send", p)
			}
		})
	}
}

// adoptedLine and adoptRefusedLine are the two ends an adoption the shim answers comes to, as a
// production check reads them: whole, and not as anything the code carries, so a reword turns this
// test red rather than leaving the check counting nothing.
const (
	adoptedLine      = "supervise: the working copy was adopted for the phase task"
	adoptRefusedLine = "supervise: the shim refused to adopt the working copy; the prompt was never sent"
)

// An adoption the shim answers ok writes one Info line, because it was the one end of an adoption
// the log kept no word of: a refusal is logged (table.go's refused) and an ok was not, so nothing
// told which tasks adopted the working copy — which is what the production check reads to see that
// only phase tasks adopt (dispatch://INFRA-2695). The line names the task, its phase and the App
// by its git name, never a token, and the machine's own logger adds the claim. A task of no phase
// adopts nothing and so writes no such line, and an adoption the shim refuses writes its refusal
// in this line's place.
func TestAnAdoptionTheShimAnswersOkIsLogged(t *testing.T) {
	t.Parallel()
	bot := runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}
	for _, tc := range []struct {
		name    string
		deliver RequestDeliver
		// fail is what the runtime answers the adoption with.
		fail    error
		prompts int
		// adopted and refused are how many times the adoption's line and the refusal's are written.
		adopted int
		refused int
	}{
		{name: "a phase task the shim adopts the working copy for",
			deliver: RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 5},
			prompts: 1, adopted: 1},
		{name: "a task of no phase, which adopts nothing",
			deliver: RequestDeliver{Claim: testToken, Task: "the tester asks how the branch builds"},
			prompts: 1},
		{name: "a phase task whose adoption the shim refuses",
			deliver: RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 5},
			fail:    adoptRefusal(staleLockRefusal), refused: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return bot, nil }
			h.restart()
			h.reach(StateReady)
			if tc.fail != nil {
				h.rt.FailAdoptWorkingCopy(tc.fail)
			}

			h.must(tc.deliver)
			h.wantPrompts(tc.prompts)

			if refusals := h.records.of(adoptRefusedLine); len(refusals) != tc.refused {
				t.Fatalf("%q was written %d times, want %d", adoptRefusedLine, len(refusals), tc.refused)
			}
			adopted := h.records.of(adoptedLine)
			if len(adopted) != tc.adopted {
				t.Fatalf("%q was written %d times, want %d", adoptedLine, len(adopted), tc.adopted)
			}
			if tc.adopted == 0 {
				return
			}
			r := adopted[0]
			if r.level != slog.LevelInfo {
				t.Fatalf("%q is %s, want INFO", adoptedLine, r.level)
			}
			for _, want := range []struct{ key, value string }{
				{"claim", string(h.token)},
				{"delivery", h.pending().ID},
				{"phase", string(tc.deliver.Phase)},
				{"identity", bot.Name},
			} {
				if got, ok := r.attr(want.key); !ok || got.String() != want.value {
					t.Fatalf("%q carries %s %v (present %v), want %s", adoptedLine, want.key, got, ok, want.value)
				}
			}
			if took, ok := r.attr("took"); !ok || took.Kind() != slog.KindDuration {
				t.Fatalf("%q carries took %v (present %v), want the time the adoption took", adoptedLine, took, ok)
			}
		})
	}
}

// controllerClaim is the project controller's claim, queued: the controller role, its token, and no
// issue and no tree.
func controllerClaim() Claim {
	return Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: StateQueued}
}

// The project's controller works no checkout and commits nothing, so a task it is handed — the
// start message each of its launches gets — reaches it with no working copy adopted and no App
// identity asked for, where a workflow role's adoption would ask for an App the controller has none
// of and keep the task from it.
func TestTheControllersTaskReachesItWithNoWorkingCopyAdopted(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, controllerClaim())
	var asked []claim.Role
	h.deps.Identity = func(_ context.Context, role claim.Role, _ string) (runtime.GitIdentity, error) {
		asked = append(asked, role)
		return runtime.GitIdentity{}, errors.New("no App for the controller role")
	}
	h.restart()
	h.launch()
	h.connect()
	h.register()
	h.ready()
	h.must(RequestDeliver{Claim: h.token, Task: "Legion controller start"})
	h.wantPrompts(1)
	if adoptions := h.rt.CallsOf("AdoptWorkingCopy"); len(adoptions) != 0 {
		t.Fatalf("adoptions = %+v, want none for the controller", adoptions)
	}
	if len(asked) != 0 {
		t.Fatalf("identity asked for roles %v, want none for the controller", asked)
	}
}

// testerToken and testerClaim name the tester of the implementer's issue (queuedClaim).
const testerToken claim.Token = "legion-LEGION-209-tester"

func testerClaim() Claim {
	return Claim{
		Token:   testerToken,
		Project: "legion",
		Tree:    "LEGION-208",
		Issue:   "LEGION-209",
		Role:    claim.RoleTester,
		State:   StateQueued,
	}
}

// An agent can be in a turn the daemon has not seen start: one an Envoy message started, whose
// agent_start the daemon has not read. The adoption runs before the prompt, so a phase task sent
// then would move that turn's edits off the commit they were written on before the agent's busy
// answer came back. The agent is asked first: one that says it is in a turn records the claim
// working, and nothing is adopted or sent. The end of that turn adopts and sends the task, once.
func TestAPhaseTaskWaitsForATurnOfItsAgentTheDaemonHasNotSeenStart(t *testing.T) {
	t.Parallel()
	bot := runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}
	h := newHarness(t)
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return bot, nil }
	h.restart()
	h.reach(StateReady)
	h.conn.SetStreaming(true)

	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 5})

	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)
	h.wantState(StateWorking)
	if p := h.pending(); p.Prompted || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the task held, unprompted, while the agent's own turn runs", p)
	}
	if lines := h.logs.lines("its phase task waits for that turn's end rather than adopt the working copy under it"); len(lines) != 1 {
		t.Fatalf("own-turn hold lines = %v, want one", lines)
	}
	h.conn.SetStreaming(false)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})

	if sent := h.wantPrompts(1)[0]; sent.Message != "implement the plan" {
		t.Fatalf("sent %+v, want the task once the agent's turn ended", sent)
	}
	if adoptions := h.wantCalls("AdoptWorkingCopy", 1); adoptions[0].Identity != bot {
		t.Fatalf("adoptions = %+v, want one for %v", adoptions, bot)
	}
}

// The agent's own turn holds a phase task even when the task names another working copy than the
// one the agent took its last task in.
func TestAReceivingAgentsTurnHoldsAPhaseTaskOfAnotherCopy(t *testing.T) {
	h := adoptingHarness(t)
	h.must(RequestDeliver{Claim: testToken, Task: "task a", Phase: phase.Implementing})
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	h.conn.SetStreaming(true)
	h.must(RequestDeliver{Claim: testToken, Task: "task b", Phase: phase.Implementing, Branch: "legion/LEGION-209.b"})
	h.wantState(StateWorking)
	h.wantPrompts(1)
	h.wantCalls("AdoptWorkingCopy", 1)
	h.conn.SetStreaming(false)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.wantPrompts(2)
	h.wantCalls("AdoptWorkingCopy", 2)
}

// When the agent says it is streaming while an earlier prompt of this same phase task is still
// outstanding (noTurn rotated the pending id because the first prompt's turn had not started), that
// turn is the earlier prompt's own rather than a foreign turn whose end sends the task again.
// The check before the adoption (sendPending) records the claim working with the earlier-prompt
// line, adopts and prompts nothing more, and the late agent_start confirms the task under the
// agent-reported turn line.
func TestAPhaseTaskWithAnOutstandingPromptLogsItsOwnTurnWhenStreaming(t *testing.T) {
	t.Parallel()
	bot := runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}
	h := newHarness(t)
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return bot, nil }
	h.restart()
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 5})
	first := h.wantPrompts(1)[0].DeliveryID
	h.wantCalls("AdoptWorkingCopy", 1)

	// The wait for the first prompt's turn runs out, keeping first outstanding while rotating the
	// pending id. At the next sweep the agent is streaming in first's pre-turn work.
	h.advance(testRPC)
	h.conn.SetStreaming(true)
	h.observe(runtime.Alive)

	h.wantState(StateWorking)
	h.wantCalls("AdoptWorkingCopy", 1)
	h.wantPrompts(1)
	if lines := h.logs.lines("for an earlier prompt of this phase task"); len(lines) != 1 {
		t.Fatalf("earlier-prompt turn lines = %v, want one", lines)
	}
	if lines := h.logs.lines("its phase task waits for that turn's end"); len(lines) != 0 {
		t.Fatalf("foreign-turn hold lines = %v, want none while an earlier prompt is outstanding", lines)
	}
	if got := h.outstanding(); !slices.Equal(got, []string{first}) {
		t.Fatalf("outstanding = %v, want %s kept", got, first)
	}

	task := h.pending().ID
	h.must(StreamTurnStart{Claim: testToken})
	if p := h.pending(); p.ID != task || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after start = %+v, want %s confirmed by the outstanding prompt's turn", p, task)
	}
	if run := h.claim().ServingRun(); run != 5 {
		t.Fatalf("serving run = %d, want 5", run)
	}
	begun := h.records.of(busyTurnBegunLine)
	if len(begun) != 1 {
		t.Fatalf("agent-reported turn start lines = %d, want one", len(begun))
	}
	if delivery, named := begun[0].attr("delivery"); !named || delivery.String() != task {
		t.Fatalf("begun line delivery = %v (named %v), want %s", delivery, named, task)
	}

	h.conn.SetStreaming(false)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: true})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 5 {
		t.Fatalf("after result: pending %+v serving %d, want retired and serving 5", c.Pending, c.ServingGeneration)
	}
	h.wantCalls("AdoptWorkingCopy", 1)
	h.wantPrompts(1)
}

// Re-registering on the daemon's current plugin contract ends a legacy plugin round and releases
// the phase task that round held back (reregister, endCurrentPluginRound, leaveRound, sendPending).
// When the agent says it is streaming at that send, the check before the adoption (sendPending)
// records the claim working, so the reregister row must allow StateWorking rather than reporting a
// move outside its destinations.
func TestReregisterReleasingAPluginRoundRecordsAStreamingAgentWorking(t *testing.T) {
	t.Parallel()
	bot := runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}
	h := newHarness(t)
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return bot, nil }
	h.restart()
	h.reach(StateReady)

	round := PluginRoundPrefix + "24"
	h.openUpdate(round, "plugin drift")
	h.signalUpdate("c0ffee")
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 5})
	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)

	h.conn.SetStreaming(true)
	h.must(RequestRegister{
		Claim: testToken, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract,
	})

	h.wantState(StateWorking)
	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)

	h.conn.SetStreaming(false)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	if sent := h.wantPrompts(1)[0]; sent.Message != "implement the plan" {
		t.Fatalf("sent %+v, want the phase task once the agent's turn ended", sent)
	}
	if adoptions := h.wantCalls("AdoptWorkingCopy", 1); adoptions[0].Identity != bot {
		t.Fatalf("adoptions = %+v, want one for %v", adoptions, bot)
	}
}

// A delivery that is no phase task adopts nothing: a message another role sent, a notice, a
// reminder, an operator's own task. The role is not about to commit for a phase, and the working
// copy is the issue's rather than this claim's, so nothing is asked of the App and nothing is
// taken from the role working in that copy.
func TestADeliveryThatIsNoPhaseTaskAdoptsNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var asked []claim.Role
	h.deps.Identity = func(_ context.Context, role claim.Role, _ string) (runtime.GitIdentity, error) {
		asked = append(asked, role)
		return runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}, nil
	}
	h.restart()
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: testToken, Task: "the tester asks how the branch builds"})

	if sent := h.wantPrompts(1)[0]; sent.Message != "the tester asks how the branch builds" {
		t.Fatalf("sent %+v, want the message", sent)
	}
	h.wantCalls("AdoptWorkingCopy", 0)
	if len(asked) != 0 {
		t.Fatalf("identity asked for roles %v, want none for a delivery that is no phase task", asked)
	}
}
