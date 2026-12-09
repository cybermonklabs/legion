package supervise

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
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

// Adopting the shared working copy during another role's turn moves that worker onto a fresh
// commit mid-write and gives its later work the adopting role's author.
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

// Background work can keep writing the shared working copy after its role's turn ends.
// A phase task that would adopt it waits while IssueBackgroundWork reports such work.
func TestAPhaseTaskWaitsWhileAClaimOfItsIssueReportsBackgroundWork(t *testing.T) {
	bot := runtime.GitIdentity{Name: "legion-tester[bot]", Email: "7+legion-tester[bot]@users.noreply.github.com"}
	h := newHarnessOf(t, testerClaim())
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return bot, nil }
	running := true
	var asked []string
	const limit = 4 * time.Hour
	since := h.clock.Now()
	h.deps.IssueBackgroundWork = func(_ context.Context, issue string) (AdoptionBackgroundHold, error) {
		asked = append(asked, issue)
		if !running {
			return AdoptionBackgroundHold{}, nil
		}
		return AdoptionBackgroundHold{Holder: testToken, Kinds: []string{"subagent"}, Since: since}, nil
	}
	h.deps.AdoptionBackgroundLimit = limit
	var notices []AdoptionBackgroundStall
	h.deps.AdoptionBackgroundStalled = func(_ context.Context, waiting Claim, stall AdoptionBackgroundStall) (bool, error) {
		if waiting.Token != testerToken {
			t.Errorf("waiting token = %s, want %s", waiting.Token, testerToken)
		}
		notices = append(notices, stall)
		return true, nil
	}
	// The fresh daemon first sees this report when it is already at the limit.
	h.advance(limit)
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
	h.observe(runtime.Alive)
	if len(notices) != 1 || notices[0].Holder != testToken || notices[0].Age != limit {
		t.Fatalf("notices on first reading an old report = %+v, want one for %s at %v", notices, testToken, limit)
	}
	if lines := h.logs.lines(`notice="queued for architect"`); len(lines) != 1 {
		t.Fatalf("queued notice logged %d times, want once", len(lines))
	}
	if lines := h.logs.lines("phase task waits rather than adopt the working copy", "background="+string(testToken)); len(lines) != 1 {
		t.Fatalf("background hold logged %d times, want once", len(lines))
	}
	// A second job replaces the activity report without an intervening settled read.
	since = h.clock.Now()
	h.observe(runtime.Alive)
	h.advance(limit - time.Second)
	h.observe(runtime.Alive)
	if len(notices) != 1 {
		t.Fatalf("notices before the second report reaches the limit = %+v, want only the first", notices)
	}
	h.advance(time.Second)
	h.observe(runtime.Alive)
	h.observe(runtime.Alive)
	if len(notices) != 2 || !notices[1].Since.Equal(since) {
		t.Fatalf("notices after both reports reach the limit = %+v, want one for each", notices)
	}
	h.wantCalls("AdoptWorkingCopy", 0)

	running = false
	h.observe(runtime.Alive)

	if sent := h.wantPrompts(1)[0]; sent.Message != "test the branch" {
		t.Fatalf("sent %+v, want the tester's task once the background work ended", sent)
	}
	if adoptions := h.wantCalls("AdoptWorkingCopy", 1); adoptions[0].Identity != bot {
		t.Fatalf("adoptions = %+v, want one for %v", adoptions, bot)
	}
}

// A deployment with no outbox still diagnoses the hold without claiming it told the architect.
func TestAnAdoptionHoldWithoutANoticeRouteSaysSo(t *testing.T) {
	h := newHarnessOf(t, testerClaim())
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
		return runtime.GitIdentity{Name: "tester", Email: "tester@example.com"}, nil
	}
	h.deps.AdoptionBackgroundLimit = time.Hour
	since := h.clock.Now()
	h.deps.IssueBackgroundWork = func(context.Context, string) (AdoptionBackgroundHold, error) {
		return AdoptionBackgroundHold{Holder: testToken, Since: since}, nil
	}
	attempts := 0
	h.deps.AdoptionBackgroundStalled = func(context.Context, Claim, AdoptionBackgroundStall) (bool, error) {
		attempts++
		return false, nil
	}
	h.restart()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testerToken, Task: "test the branch", Phase: phase.Testing, Generation: 5})
	h.advance(time.Hour - time.Second)
	h.observe(runtime.Alive)
	if lines := h.logs.lines(`notice="not written"`); attempts != 0 || len(lines) != 0 {
		t.Fatalf("below the limit: %d attempts and %d warnings, want neither", attempts, len(lines))
	}
	h.advance(time.Second)
	h.observe(runtime.Alive)
	h.observe(runtime.Alive)

	if lines := h.logs.lines(`notice="not written"`); len(lines) != 1 {
		t.Fatalf("unwritten notice logged %d times, want once", len(lines))
	}
	if attempts != 1 {
		t.Fatalf("notice attempts at the limit = %d, want one", attempts)
	}
	h.wantCalls("AdoptWorkingCopy", 0)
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

// When the agent says it is streaming while an earlier prompt of this same phase task is still
// outstanding (noTurn rotated the pending id because the first prompt's turn had not started), that
// turn is the earlier prompt's own rather than a foreign turn whose end sends the task again.
// adoptionHeld records the claim working with the earlier-prompt line, adopts and prompts nothing
// more, and the late agent_start confirms the task under the agent-reported turn line.
func TestAPhaseTaskWithAnOutstandingPromptLogsItsOwnTurnWhenStreaming(t *testing.T) {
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

// getStateCountingConn wraps a fake.Conn and counts every GetState call made against it so tests
// can verify that a cheap in-memory hold exits before asking the agent.
type getStateCountingConn struct {
	*fake.Conn
	getStates atomic.Int32
}

func (c *getStateCountingConn) GetState(ctx context.Context) (runtime.ConnState, error) {
	c.getStates.Add(1)
	return c.Conn.GetState(ctx)
}

// adoptionHeld reads IssueInTurn first as a cheap in-memory exit so a phase task held by another
// claim's turn does not pay the background-work store scan or a get_state round trip at every
// trigger while that turn runs. Once the other claim's turn ends, the probes run and the task is
// adopted and sent once.
func TestAPhaseTaskHeldByAnotherClaimsTurnSkipsAdoptionProbes(t *testing.T) {
	bot := runtime.GitIdentity{Name: "legion-tester[bot]", Email: "7+legion-tester[bot]@users.noreply.github.com"}
	h := newHarnessOf(t, testerClaim())
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return bot, nil }
	implementing := true
	h.deps.IssueInTurn = func(issue string, except claim.Token) (claim.Token, bool) {
		if issue != testerClaim().Issue || except != testerToken || !implementing {
			return "", false
		}
		return testToken, true
	}
	bgReads := 0
	h.deps.IssueBackgroundWork = func(context.Context, string) (AdoptionBackgroundHold, error) {
		bgReads++
		return AdoptionBackgroundHold{}, nil
	}
	h.restart()
	h.reach(StateReady)
	cc := &getStateCountingConn{Conn: h.conn}
	h.conns.Register(testerToken, cc)

	h.must(RequestDeliver{Claim: testerToken, Task: "test the branch", Phase: phase.Testing, Generation: 5})
	h.observe(runtime.Alive)
	h.observe(runtime.Alive)

	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)
	if bgReads != 0 {
		t.Fatalf("IssueBackgroundWork read %d times while another claim was in a turn, want 0", bgReads)
	}
	if got := cc.getStates.Load(); got != 0 {
		t.Fatalf("GetState called %d times while another claim was in a turn, want 0", got)
	}

	implementing = false
	h.must(IssueTurnEnded{Claim: testerToken})

	if sent := h.wantPrompts(1)[0]; sent.Message != "test the branch" {
		t.Fatalf("sent %+v, want the tester's task once the implementer's turn ended", sent)
	}
	if adoptions := h.wantCalls("AdoptWorkingCopy", 1); adoptions[0].Identity != bot {
		t.Fatalf("adoptions = %+v, want one for %v", adoptions, bot)
	}
	if bgReads != 1 {
		t.Fatalf("IssueBackgroundWork read %d times after the turn ended, want 1", bgReads)
	}
	if got := cc.getStates.Load(); got != 1 {
		t.Fatalf("GetState called %d times after the turn ended, want 1", got)
	}
}

// adoptionHeld reads IssueInTurn again after the background-work scan and the agent's get_state
// round trip so another claim starting a send or turn during those reads still holds the phase
// task rather than letting two roles adopt the shared working copy together. This test covers the
// background-work read's window only, not the get_state round trip's.
func TestAPhaseTaskWaitsForASendThatStartsDuringAdoptionChecks(t *testing.T) {
	bot := runtime.GitIdentity{Name: "legion-tester[bot]", Email: "7+legion-tester[bot]@users.noreply.github.com"}
	h := newHarnessOf(t, testerClaim())
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return bot, nil }
	otherSending := false
	h.deps.IssueInTurn = func(string, claim.Token) (claim.Token, bool) {
		return testToken, otherSending
	}
	h.deps.IssueBackgroundWork = func(context.Context, string) (AdoptionBackgroundHold, error) {
		// The implementer's send becomes visible while the tester reads activity reports.
		otherSending = true
		return AdoptionBackgroundHold{}, nil
	}
	h.restart()
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: testerToken, Task: "test the branch", Phase: phase.Testing, Generation: 5})

	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)
}

// Re-registering on the daemon's current plugin contract ends a legacy plugin round and releases
// the phase task that round held back (reregister, endCurrentPluginRound, leaveRound, sendPending).
// When the agent says it is streaming at that send, adoptionHeld records the claim working, so the
// reregister row must allow StateWorking rather than reporting a move outside its destinations.
func TestReregisterReleasingAPluginRoundRecordsAStreamingAgentWorking(t *testing.T) {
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
	h.deps.IssueBackgroundWork = func(context.Context, string) (AdoptionBackgroundHold, error) {
		reads++
		return AdoptionBackgroundHold{Holder: testerToken, Kinds: []string{"subagent"}}, nil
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

// A review role takes its phase task without adoption beside the tester's turn.
// A current private-clone launch also exempts its turn from writer adoption holds.
// Every shared-checkout role still adopts and holds other adoptions while working.
func TestAJoinedReviewerTakesItsTaskWhileTheTesterIsInATurn(t *testing.T) {
	deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
	deployment.Roles["security-reviewer"] = plan.RoleDef{Name: "security-reviewer", Type: plan.TypeReview}
	deployment.Roles["checker"] = plan.RoleDef{Name: "checker", Type: plan.TypeTesting}
	commits := deployment.CommitsInPhase

	const (
		issue          = "LEGION-209"
		reviewerToken  = claim.Token("legion-LEGION-209-reviewer")
		deployRevToken = claim.Token("legion-LEGION-209-security-reviewer")
		plannerToken   = claim.Token("legion-LEGION-209-planner")
		mergerToken    = claim.Token("legion-LEGION-209-merger")
		checkerToken   = claim.Token("legion-LEGION-209-checker")
	)

	var machines []*Machine
	issueInTurn := func(of string, except claim.Token) (claim.Token, bool) {
		for _, m := range machines {
			view := m.View()
			if view.Token == except || view.Issue != of {
				continue
			}
			if ClaimHoldsAdoption(commits, &view) {
				return view.Token, true
			}
		}
		return "", false
	}

	readyClaim := func(token claim.Token, role claim.Role) *harness {
		t.Helper()
		h := newHarnessOf(t, Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: issue, Role: role, State: StateQueued})
		h.deps.Identity = func(_ context.Context, r claim.Role, _ string) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-" + string(r) + "[bot]", Email: string(r) + "@example.invalid"}, nil
		}
		h.deps.RoleCommits = commits
		h.deps.IssueInTurn = issueInTurn
		h.restart()
		h.reach(StateReady)
		machines = append(machines, h.m)
		return h
	}

	implementer := readyClaim(testToken, claim.RoleImplementer)
	tester := readyClaim(testerToken, claim.RoleTester)
	reviewer := readyClaim(reviewerToken, claim.RoleReviewer)
	deployRev := readyClaim(deployRevToken, "security-reviewer")
	planner := readyClaim(plannerToken, claim.RolePlanner)
	merger := readyClaim(mergerToken, claim.RoleMerger)
	checker := readyClaim(checkerToken, "checker")

	// 1. While the implementer is in a turn, the tester's phase task is held with no adoption.
	implementer.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 5})
	implementer.wantPrompts(1)
	implementer.wantCalls("AdoptWorkingCopy", 1)
	implementer.must(StreamTurnStart{Claim: testToken})
	implementer.wantState(StateWorking)

	tester.must(RequestDeliver{Claim: testerToken, Task: "test the branch", Phase: phase.Testing, Generation: 5})
	tester.wantPrompts(0)
	tester.wantCalls("AdoptWorkingCopy", 0)

	// The implementer's turn ends; the tester takes its phase task with one adoption and starts its turn.
	implementer.must(StreamTurnEnd{Claim: testToken})
	tester.must(IssueTurnEnded{Claim: testerToken})
	tester.wantPrompts(1)
	tester.wantCalls("AdoptWorkingCopy", 1)
	tester.must(StreamTurnStart{Claim: testerToken})
	tester.wantState(StateWorking)

	// 2. While the tester is in its turn, the joined reviewer takes its phase task at once with no
	// adoption, and so does a deployment review role.
	reviewer.must(RequestDeliver{Claim: reviewerToken, Task: "review the head", Phase: phase.Testing, Generation: 5})
	if prompts := reviewer.wantPrompts(1); !strings.Contains(prompts[0].Message, "review the head") {
		t.Fatalf("the reviewer was prompted %+v while the tester was in a turn, want its phase task", prompts)
	}
	reviewer.wantCalls("AdoptWorkingCopy", 0)
	reviewer.must(StreamTurnStart{Claim: reviewerToken})
	reviewer.wantState(StateWorking)

	deployRev.must(RequestDeliver{Claim: deployRevToken, Task: "security review", Phase: phase.Step, Generation: 5})
	if prompts := deployRev.wantPrompts(1); prompts[0].Message != "security review" {
		t.Fatalf("the deployment review role was prompted %+v while the tester was in a turn, want its phase task", prompts)
	}
	deployRev.wantCalls("AdoptWorkingCopy", 0)
	deployRev.must(StreamTurnStart{Claim: deployRevToken})
	deployRev.wantState(StateWorking)

	// 3. The tester's turn ends while the reviewer and the deployment review role remain in their
	// turns. Their turns hold no other claim's adoption: the tester's next phase task is adopted and
	// sent at once, and once that turn ends, so is the implementer's next phase task.
	tester.must(StreamTurnEnd{Claim: testerToken})

	tester.must(RequestDeliver{Claim: testerToken, Task: "test the head again", Phase: phase.Testing, Generation: 5})
	if prompts := tester.wantPrompts(2); prompts[1].Message != "test the head again" {
		t.Fatalf("the tester was prompted %+v while only review roles were in turns, want its phase task at once", prompts)
	}
	tester.wantCalls("AdoptWorkingCopy", 2)
	tester.must(StreamTurnStart{Claim: testerToken})
	tester.wantState(StateWorking)
	tester.must(StreamTurnEnd{Claim: testerToken})

	implementer.must(RequestDeliver{Claim: testToken, Task: "address findings", Phase: phase.Implementing, Generation: 5})
	if prompts := implementer.wantPrompts(2); prompts[1].Message != "address findings" {
		t.Fatalf("the implementer was prompted %+v while only review roles were in turns, want its phase task at once", prompts)
	}
	implementer.wantCalls("AdoptWorkingCopy", 2)
	implementer.must(StreamTurnStart{Claim: testToken})
	implementer.wantState(StateWorking)

	// End the implementer's turn so planner, merger and a non-review deployment role can be checked.
	implementer.must(StreamTurnEnd{Claim: testToken})

	// 4. Planner, merger and a non-review deployment role still adopt and hold other adoptions.
	testerPrompts, testerAdoptions := 2, 2
	for _, tc := range []struct {
		name   string
		holder *harness
		phase  phase.Phase
	}{
		{"planner", planner, phase.Planning},
		{"merger", merger, phase.Merging},
		{"deployment testing role", checker, phase.Step},
	} {
		tc.holder.must(RequestDeliver{Claim: tc.holder.token, Task: tc.name + " work", Phase: tc.phase, Generation: 5})
		tc.holder.wantPrompts(1)
		tc.holder.wantCalls("AdoptWorkingCopy", 1)
		tc.holder.must(StreamTurnStart{Claim: tc.holder.token})
		tc.holder.wantState(StateWorking)

		tester.must(RequestDeliver{Claim: testerToken, Task: "test after " + tc.name, Phase: phase.Testing, Generation: 5})
		tester.wantPrompts(testerPrompts)
		tester.wantCalls("AdoptWorkingCopy", testerAdoptions)

		tc.holder.must(StreamTurnEnd{Claim: tc.holder.token})
		tester.must(IssueTurnEnded{Claim: testerToken})
		testerPrompts++
		testerAdoptions++
		tester.wantPrompts(testerPrompts)
		tester.wantCalls("AdoptWorkingCopy", testerAdoptions)
		tester.must(StreamTurnStart{Claim: testerToken})
		tester.must(StreamTurnEnd{Claim: testerToken})
	}
}

func TestReviewLaunchProvenanceProtectsSharedTurnsAndSends(t *testing.T) {
	deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
	deployment.Roles["security-reviewer"] = plan.RoleDef{Name: "security-reviewer", Type: plan.TypeReview}
	for _, role := range []claim.Role{claim.RoleReviewer, "security-reviewer", claim.RoleTester, claim.RoleArchitect, claim.RoleController} {
		for _, cloneGeneration := range []uint64{0, 1, 2} {
			for _, state := range []ClaimState{StateReady, StateWorking} {
				for _, sending := range []bool{false, true} {
					view := ClaimView{Claim: Claim{Role: role, State: state, Generation: 2, ReviewLaunchGeneration: cloneGeneration},
						SendInFlight: sending}
					shared := role != claim.RoleController &&
						(role == claim.RoleTester || role == claim.RoleArchitect || cloneGeneration != 2)
					// An architect's live turn supervises the phase and holds no adoption; its send in
					// flight still holds.
					turnHolds := state == StateWorking && role != claim.RoleArchitect
					if got := ClaimHoldsAdoption(deployment.CommitsInPhase, &view); got != (shared && (turnHolds || sending)) {
						t.Errorf("role=%s clone-generation=%d state=%s sending=%t holds=%t, shared=%t",
							role, cloneGeneration, state, sending, got, shared)
					}
				}
			}
		}
	}
	// The nil callback retains the built-in policy and still protects an unproven reviewer.
	for _, generation := range []uint64{0, 1} {
		view := ClaimView{Claim: Claim{Role: claim.RoleReviewer, State: StateWorking, Generation: 1, ReviewLaunchGeneration: generation}}
		if got := ClaimHoldsAdoption(nil, &view); got != (generation == 0) {
			t.Errorf("built-in fallback at clone-generation=%d holds=%t", generation, got)
		}
	}
}

func TestAPhaseTaskHeldByTurnsNotifiesOnceAtLimitAcrossHolderChanges(t *testing.T) {
	bot := runtime.GitIdentity{Name: "legion-tester[bot]", Email: "7+legion-tester[bot]@users.noreply.github.com"}
	reviewerToken := claim.Token("legion-LEGION-209-reviewer")
	h := newHarnessOf(t, testerClaim())
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return bot, nil }
	const limit = 4 * time.Hour
	h.deps.AdoptionBackgroundLimit = limit
	inTurn := true
	holder := testToken
	h.deps.IssueInTurn = func(issue string, except claim.Token) (claim.Token, bool) {
		if issue != testerClaim().Issue || except != testerToken || !inTurn {
			return "", false
		}
		return holder, true
	}
	bgRunning := false
	var bgSince time.Time
	h.deps.IssueBackgroundWork = func(context.Context, string) (AdoptionBackgroundHold, error) {
		if !bgRunning {
			return AdoptionBackgroundHold{}, nil
		}
		return AdoptionBackgroundHold{Holder: testToken, Kinds: []string{"subagent"}, Since: bgSince}, nil
	}
	var notices []AdoptionBackgroundStall
	h.deps.AdoptionBackgroundStalled = func(_ context.Context, waiting Claim, stall AdoptionBackgroundStall) (bool, error) {
		if waiting.Token != testerToken {
			t.Errorf("waiting token = %s, want %s", waiting.Token, testerToken)
		}
		notices = append(notices, stall)
		return true, nil
	}
	h.restart()
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: testerToken, ID: "outbox:1", Task: "test the branch", Phase: phase.Testing, Generation: 5})
	firstHold := h.clock.Now()
	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)
	if len(notices) != 0 {
		t.Fatalf("notices at first turn hold = %+v, want none", notices)
	}

	// The first holder ends its turn and holds briefly on background work, then a second holder
	// takes a turn before the tester can adopt. Age still counts from firstHold.
	h.advance(limit / 2)
	inTurn = false
	bgRunning = true
	bgSince = h.clock.Now()
	h.observe(runtime.Alive)
	h.advance(limit / 4)
	bgRunning = false
	inTurn = true
	holder = reviewerToken
	h.advance(limit/4 - time.Second)
	h.observe(runtime.Alive)
	if len(notices) != 0 {
		t.Fatalf("notices just below the limit = %+v, want none", notices)
	}

	h.advance(time.Second)
	h.observe(runtime.Alive)
	if len(notices) != 1 {
		t.Fatalf("notices at the limit = %+v, want one", notices)
	}
	got := notices[0]
	if !got.Turn || got.Holder != reviewerToken || got.DeliveryID != "outbox:1" || got.Phase != phase.Testing || !got.Since.Equal(firstHold) || got.Age != limit {
		t.Fatalf("turn notice = %+v, want Turn=true holder=%s delivery=outbox:1 phase=%s since=%s age=%s",
			got, reviewerToken, phase.Testing, firstHold, limit)
	}
	if lines := h.logs.lines("still holds the phase task past worker_background_hours", `notice="queued for architect"`); len(lines) != 1 {
		t.Fatalf("queued turn-stall warning logged %d times, want once", len(lines))
	}
	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)

	holder = testToken
	h.advance(time.Hour)
	h.observe(runtime.Alive)
	h.must(IssueTurnEnded{Claim: testerToken})
	if len(notices) != 1 {
		t.Fatalf("notices after further turns and holder change = %+v, want still one", notices)
	}
	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)

	inTurn = false
	h.must(IssueTurnEnded{Claim: testerToken})
	if sent := h.wantPrompts(1)[0]; sent.DeliveryID != "outbox:1" {
		t.Fatalf("sent %+v, want outbox:1 once the turn hold cleared", sent)
	}
	h.wantCalls("AdoptWorkingCopy", 1)
	h.must(StreamTurnStart{Claim: testerToken})
	h.must(StreamTurnEnd{Claim: testerToken})
	if c := h.claim(); c.Pending != nil || c.State != StateIdle {
		t.Fatalf("after task 1 completed: state=%s pending=%+v, want idle with no pending task", c.State, c.Pending)
	}

	inTurn = true
	holder = testToken
	h.must(RequestDeliver{Claim: testerToken, ID: "outbox:2", Task: "test the follow-up", Phase: phase.Testing, Generation: 6})
	secondHold := h.clock.Now()
	if len(notices) != 1 {
		t.Fatalf("notices at start of delivery 2 = %+v, want only delivery 1's notice", notices)
	}
	h.advance(limit - time.Second)
	h.observe(runtime.Alive)
	if len(notices) != 1 {
		t.Fatalf("notices just below delivery 2's limit = %+v, want still one", notices)
	}
	h.advance(time.Second)
	h.observe(runtime.Alive)
	h.observe(runtime.Alive)
	if len(notices) != 2 {
		t.Fatalf("notices after delivery 2 reached the limit = %+v, want two", notices)
	}
	got = notices[1]
	if !got.Turn || got.Holder != testToken || got.DeliveryID != "outbox:2" || !got.Since.Equal(secondHold) || got.Age != limit {
		t.Fatalf("delivery 2 turn notice = %+v, want Turn=true holder=%s delivery=outbox:2 since=%s age=%s",
			got, testToken, secondHold, limit)
	}
	h.wantCalls("AdoptWorkingCopy", 1)
	h.wantPrompts(1)
}

func TestATurnAdoptionNoticeRetriesAfterAWriteError(t *testing.T) {
	bot := runtime.GitIdentity{Name: "legion-tester[bot]", Email: "7+legion-tester[bot]@users.noreply.github.com"}
	reviewerToken := claim.Token("legion-LEGION-209-reviewer")
	t.Run("write error retries on the next decision", func(t *testing.T) {
		h := newHarnessOf(t, testerClaim())
		h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return bot, nil }
		const limit = time.Hour
		h.deps.AdoptionBackgroundLimit = limit
		holder := testToken
		h.deps.IssueInTurn = func(string, claim.Token) (claim.Token, bool) { return holder, true }
		writeErr := errors.New("outbox unavailable")
		attempts := 0
		var notices []AdoptionBackgroundStall
		h.deps.AdoptionBackgroundStalled = func(_ context.Context, _ Claim, stall AdoptionBackgroundStall) (bool, error) {
			attempts++
			if attempts == 1 {
				return false, writeErr
			}
			notices = append(notices, stall)
			return true, nil
		}
		h.restart()
		h.reach(StateReady)

		h.must(RequestDeliver{Claim: testerToken, ID: "outbox:1", Task: "test the branch", Phase: phase.Testing, Generation: 5})
		firstHold := h.clock.Now()
		h.advance(limit)

		err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}})
		if !errors.Is(err, writeErr) {
			t.Fatalf("first attempt at limit returned %v, want %v", err, writeErr)
		}
		if len(notices) != 0 {
			t.Fatalf("recorded notices after failed write = %+v, want none", notices)
		}
		if lines := h.logs.lines("still holds the phase task past worker_background_hours"); len(lines) != 0 {
			t.Fatalf("warn lines after failed write = %v, want none", lines)
		}
		h.wantCalls("AdoptWorkingCopy", 0)
		h.wantPrompts(0)

		holder = reviewerToken
		h.advance(5 * time.Minute)
		h.observe(runtime.Alive)
		h.observe(runtime.Alive)
		if attempts != 2 || len(notices) != 1 {
			t.Fatalf("after retry: attempts=%d notices=%+v, want 2 attempts and 1 notice", attempts, notices)
		}
		got := notices[0]
		if !got.Turn || got.Holder != reviewerToken || !got.Since.Equal(firstHold) || got.Age != limit+5*time.Minute {
			t.Fatalf("retried turn notice = %+v, want Turn=true holder=%s since=%s age=%s",
				got, reviewerToken, firstHold, limit+5*time.Minute)
		}
		if lines := h.logs.lines("still holds the phase task past worker_background_hours", `notice="queued for architect"`); len(lines) != 1 {
			t.Fatalf("queued turn-stall warning logged %d times, want once", len(lines))
		}
		h.wantCalls("AdoptWorkingCopy", 0)
		h.wantPrompts(0)
	})

	t.Run("unwritten result logs once without retrying", func(t *testing.T) {
		h := newHarnessOf(t, testerClaim())
		h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return bot, nil }
		h.deps.AdoptionBackgroundLimit = time.Hour
		h.deps.IssueInTurn = func(string, claim.Token) (claim.Token, bool) { return testToken, true }
		attempts := 0
		h.deps.AdoptionBackgroundStalled = func(context.Context, Claim, AdoptionBackgroundStall) (bool, error) {
			attempts++
			return false, nil
		}
		h.restart()
		h.reach(StateReady)

		h.must(RequestDeliver{Claim: testerToken, ID: "outbox:1", Task: "test the branch", Phase: phase.Testing, Generation: 5})
		h.advance(time.Hour)
		h.observe(runtime.Alive)
		h.observe(runtime.Alive)

		if attempts != 1 {
			t.Fatalf("notice attempts = %d, want 1", attempts)
		}
		if lines := h.logs.lines("still holds the phase task past worker_background_hours", `notice="not written"`); len(lines) != 1 {
			t.Fatalf("unwritten turn-stall warning logged %d times, want once", len(lines))
		}
		h.wantCalls("AdoptWorkingCopy", 0)
		h.wantPrompts(0)
	})
}

func TestATurnAdoptionHoldSurvivesRebuildAndResetsOnDaemonRestart(t *testing.T) {
	bot := runtime.GitIdentity{Name: "legion-tester[bot]", Email: "7+legion-tester[bot]@users.noreply.github.com"}
	const limit = 4 * time.Hour
	var notices []AdoptionBackgroundStall
	h, s := refusingHarness(t, testerClaim(), func(h *harness) {
		h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return bot, nil }
		h.deps.IssueInTurn = func(string, claim.Token) (claim.Token, bool) { return testToken, true }
		h.deps.AdoptionBackgroundLimit = limit
		h.deps.AdoptionBackgroundStalled = func(_ context.Context, _ Claim, stall AdoptionBackgroundStall) (bool, error) {
			notices = append(notices, stall)
			return true, nil
		}
	})
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: testerToken, ID: "outbox:1", Task: "test the branch", Phase: phase.Testing, Generation: 5})
	firstHold := h.clock.Now()
	h.advance(limit / 2)

	readsBefore := s.readCount()
	s.refuseCalls("PutClaim")
	if err := h.handle(StreamTurnStart{Claim: testerToken}); !errors.Is(err, s.err) {
		t.Fatalf("turn start during first rebuild returned %v, want %v", err, s.err)
	}
	s.refuseWhere(nil)
	if s.readCount() <= readsBefore {
		t.Fatalf("store reads = %d (before %d), want a rebuild read after the refused PutClaim", s.readCount(), readsBefore)
	}
	h.wantState(StateReady)

	h.advance(limit / 2)
	h.observe(runtime.Alive)
	if len(notices) != 1 || !notices[0].Turn || !notices[0].Since.Equal(firstHold) || notices[0].Age != limit {
		t.Fatalf("notices after rebuild reached limit = %+v, want one Turn=true from %s with age %s", notices, firstHold, limit)
	}

	s.refuseCalls("PutClaim")
	if err := h.handle(StreamTurnStart{Claim: testerToken}); !errors.Is(err, s.err) {
		t.Fatalf("turn start during second rebuild returned %v, want %v", err, s.err)
	}
	s.refuseWhere(nil)
	h.advance(time.Hour)
	h.observe(runtime.Alive)
	if len(notices) != 1 {
		t.Fatalf("notices after post-warning rebuild = %+v, want still one", notices)
	}

	h.restart()
	h.observe(runtime.Alive)
	restartedHold := h.clock.Now()
	if len(notices) != 1 {
		t.Fatalf("notices right after daemon restart = %+v, want still one until the fresh clock reaches limit", notices)
	}
	h.advance(limit - time.Second)
	h.observe(runtime.Alive)
	if len(notices) != 1 {
		t.Fatalf("notices just below the restarted limit = %+v, want still one", notices)
	}
	h.advance(time.Second)
	h.observe(runtime.Alive)
	if len(notices) != 2 || !notices[1].Turn || !notices[1].Since.Equal(restartedHold) || notices[1].Age != limit {
		t.Fatalf("notices after restarted clock reached limit = %+v, want second Turn=true from %s with age %s", notices, restartedHold, limit)
	}
	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)
}
