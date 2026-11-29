package supervise

import (
	"context"
	"errors"
	"log/slog"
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

// testerToken and testerClaim are the tester of the implementer's own issue (queuedClaim): two
// roles of one issue, and so of the one jj workspace its roles share.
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

// The roles of an issue work one jj workspace, so the adoption a phase task makes of its working
// copy is not the adopting claim's own act: run while another role is in a turn, it moves that
// role's worker onto a fresh commit mid-write, and the work it goes on to do lands authored by
// this role (dispatch://INFRA-714). The tester's task therefore waits while the implementer's
// turn is open, and is adopted and sent when that turn ends — once, whatever arrives after it.
func TestATesterPhaseTaskWaitsForTheImplementersTurnToEnd(t *testing.T) {
	bot := runtime.GitIdentity{Name: "legion-tester[bot]", Email: "7+legion-tester[bot]@users.noreply.github.com"}
	for _, tc := range []struct {
		name string
		send func(h *harness)
	}{
		// The daemon posts this the moment the implementer's own machine has recorded its turn's
		// end (supervisor's wakeIssue), so the task goes as that turn ends rather than a sweep
		// later.
		{name: "the wake the implementer's turn end posts", send: func(h *harness) { h.must(IssueTurnEnded{Claim: testerToken}) }},
		// Nothing of the wait is kept anywhere, so a wake that never comes strands nothing: the
		// implementer's process died in its turn, its claim was suspended, its issue closed —
		// none of those ends a turn on the stream, and all of them leave it not working. The
		// sweep's next observation asks the same question and sends the task.
		{name: "the sweep, where no wake ever comes", send: func(h *harness) { h.observe(runtime.Alive) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, testerClaim())
			h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return bot, nil }
			implementing := true
			h.deps.IssueInTurn = func(issue string, except claim.Token) (claim.Token, bool) {
				if issue != testerClaim().Issue || except != testerToken || !implementing {
					return "", false
				}
				return testToken, true
			}
			h.restart()
			h.reach(StateReady)

			h.must(RequestDeliver{Claim: testerToken, Task: "test the branch", Phase: phase.Testing, Generation: 5})

			h.wantPrompts(0)
			h.wantCalls("AdoptWorkingCopy", 0)
			if p := h.pending(); p.Prompted || !p.ConfirmedAt.IsZero() {
				t.Fatalf("pending %+v, want the task held, unprompted, while the implementer's turn is open", p)
			}

			implementing = false
			tc.send(h)

			if sent := h.wantPrompts(1)[0]; sent.Message != "test the branch" {
				t.Fatalf("sent %+v, want the tester's task once the implementer's turn ended", sent)
			}
			if adoptions := h.wantCalls("AdoptWorkingCopy", 1); adoptions[0].Identity != bot {
				t.Fatalf("adoptions = %+v, want one for %v", adoptions, bot)
			}

			// A second wake, and the sweep behind it, find the task on its way to a turn: it is
			// neither adopted nor prompted again.
			h.must(IssueTurnEnded{Claim: testerToken})
			h.observe(runtime.Alive)
			h.wantPrompts(1)
			h.wantCalls("AdoptWorkingCopy", 1)
		})
	}
}

// Background work of a role — a subagent, a job — goes on writing the working copy the issue's
// roles share after the role's turn ended, so a phase task that would adopt that working copy
// waits while a claim of its issue reports such work running: another role's, and the claim's
// own, whose job writes under the very adoption its next task would make. The hold reads the
// claim's issue, adopts and sends nothing while the report stands, and the sweep's next
// observation after the work ends adopts and sends the task, once.
func TestAPhaseTaskWaitsWhileAClaimOfItsIssueReportsBackgroundWork(t *testing.T) {
	bot := runtime.GitIdentity{Name: "legion-tester[bot]", Email: "7+legion-tester[bot]@users.noreply.github.com"}
	for _, tc := range []struct {
		name   string
		holder claim.Token
	}{
		{name: "another role's", holder: testToken},
		{name: "its own", holder: testerToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, testerClaim())
			h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return bot, nil }
			running := true
			var asked []string
			h.deps.IssueBackgroundWork = func(_ context.Context, issue string) (claim.Token, []string, bool, error) {
				asked = append(asked, issue)
				if !running {
					return "", nil, false, nil
				}
				return tc.holder, []string{"subagent"}, true, nil
			}
			h.restart()
			h.reach(StateReady)

			h.must(RequestDeliver{Claim: testerToken, Task: "test the branch", Phase: phase.Testing, Generation: 5})

			h.wantCalls("AdoptWorkingCopy", 0)
			h.wantPrompts(0)
			if p := h.pending(); p.Prompted || !p.ConfirmedAt.IsZero() {
				t.Fatalf("pending %+v, want the task held, unprompted, while the background work runs", p)
			}
			if len(asked) == 0 || asked[0] != testerClaim().Issue {
				t.Fatalf("background work was read for issues %v, want the claim's issue %s", asked, testerClaim().Issue)
			}

			running = false
			h.observe(runtime.Alive)

			if sent := h.wantPrompts(1)[0]; sent.Message != "test the branch" {
				t.Fatalf("sent %+v, want the tester's task once the background work ended", sent)
			}
			if adoptions := h.wantCalls("AdoptWorkingCopy", 1); adoptions[0].Identity != bot {
				t.Fatalf("adoptions = %+v, want one for %v", adoptions, bot)
			}
		})
	}
}

// An agent can be in a turn the daemon has not seen start: one an Envoy message started, whose
// agent_start the daemon has not read. The adoption runs before the prompt, so a phase task sent
// then would move that turn's edits off the commit they were written on before the agent's busy
// answer came back. The agent is asked first: one that says it is in a turn records the claim
// working, and nothing is adopted or sent. The end of that turn adopts and sends the task, once.
func TestAPhaseTaskWaitsForATurnOfItsAgentTheDaemonHasNotSeenStart(t *testing.T) {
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

	h.conn.SetStreaming(false)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})

	if sent := h.wantPrompts(1)[0]; sent.Message != "implement the plan" {
		t.Fatalf("sent %+v, want the task once the agent's turn ended", sent)
	}
	if adoptions := h.wantCalls("AdoptWorkingCopy", 1); adoptions[0].Identity != bot {
		t.Fatalf("adoptions = %+v, want one for %v", adoptions, bot)
	}
}

func TestAPhaseTaskWaitsForASendThatStartsDuringAdoptionChecks(t *testing.T) {
	bot := runtime.GitIdentity{Name: "legion-tester[bot]", Email: "7+legion-tester[bot]@users.noreply.github.com"}
	h := newHarnessOf(t, testerClaim())
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return bot, nil }
	otherSending := false
	h.deps.IssueInTurn = func(string, claim.Token) (claim.Token, bool) {
		return testToken, otherSending
	}
	h.deps.IssueBackgroundWork = func(context.Context, string) (claim.Token, []string, bool, error) {
		// The implementer's send becomes visible while the tester reads activity reports.
		otherSending = true
		return "", nil, false, nil
	}
	h.restart()
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: testerToken, Task: "test the branch", Phase: phase.Testing, Generation: 5})

	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)
}

// A delivery that is no phase task adopts nothing: a message another role sent, a notice, a
// reminder, an operator's own task. The role is not about to commit for a phase, and the working
// copy is the issue's rather than this claim's, so nothing is asked of the App and nothing is
// taken from the role working in that copy — which is also why such a prompt waits for no turn of
// another role, and for no background work: it has no adoption to hold back.
func TestADeliveryThatIsNoPhaseTaskAdoptsNothingAndWaitsForNoTurn(t *testing.T) {
	h := newHarness(t)
	var asked []claim.Role
	h.deps.Identity = func(_ context.Context, role claim.Role, _ string) (runtime.GitIdentity, error) {
		asked = append(asked, role)
		return runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}, nil
	}
	reads := 0
	h.deps.IssueInTurn = func(string, claim.Token) (claim.Token, bool) {
		reads++
		return testerToken, true
	}
	h.deps.IssueBackgroundWork = func(context.Context, string) (claim.Token, []string, bool, error) {
		reads++
		return testerToken, []string{"subagent"}, true, nil
	}
	h.restart()
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: testToken, Task: "the tester asks how the branch builds"})

	if sent := h.wantPrompts(1)[0]; sent.Message != "the tester asks how the branch builds" {
		t.Fatalf("sent %+v, want the message, which waits for no turn", sent)
	}
	h.wantCalls("AdoptWorkingCopy", 0)
	if len(asked) != 0 {
		t.Fatalf("identity asked for roles %v, want none for a delivery that is no phase task", asked)
	}
	if reads != 0 {
		t.Fatalf("the issue's turns and background work were read %d times, want none: a delivery that adopts nothing is held by neither", reads)
	}
}
