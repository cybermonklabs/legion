package supervise

import (
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const (
	replacingSession     = "ses_fresh"
	replacingSessionFile = "/state/sessions/fresh.jsonl"
)

func (h *harness) registerFresh() {
	h.t.Helper()
	h.connect()
	h.must(RequestRegister{
		Claim:          h.token,
		Generation:     h.generation(),
		Session:        replacingSession,
		SessionFile:    replacingSessionFile,
		CapabilityHash: []byte("capability"),
		PluginContract: h.deps.PluginContract,
	})
	h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: replacingSession})
}

func (h *harness) wantAbandonedToldBy(by, when string) {
	h.t.Helper()
	for where, got := range map[string]AbandonedSession{"the machine": h.claim().Abandoned, "the store": h.store.load(h.token).Abandoned} {
		if got.Session == "" {
			h.t.Fatalf("%s: %s records no abandoned session, want one", when, where)
		}
		if got.Told != (by != "") || got.ToldBy != by {
			h.t.Fatalf("%s: %s records the abandonment told=%v by %q, want told=%v by %q", when, where, got.Told, got.ToldBy, by != "", by)
		}
	}
}

func (h *harness) abandonSession() string {
	h.t.Helper()
	h.reach(StateIdle)
	h.must(RequestStop{Claim: h.token, By: AskedByOperator})
	h.wantState(StateQueued)
	h.must(RequestRetry{Claim: h.token, FreshSession: true})
	return "the retry asked for a new session"
}

func TestTheFreshSessionsFirstTaskNamesTheSessionItReplacedAndWhatOutlivedIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	refusal := h.abandonSession()

	if got := h.claim().Abandoned; got.Session != session || got.SessionFile != sessionFile || !strings.Contains(got.Why, refusal) {
		t.Fatalf("the claim records %+v, want the session %q it left behind and why", got, session)
	}
	h.registerFresh()
	base := len(h.prompts())

	h.must(RequestDeliver{Claim: h.token, Task: "Continue Workflow. Issue: LEGION-209. Phase: implementing."})

	first := h.wantPrompts(base + 1)[base].Message
	for _, want := range []string{
		session, "abandoned", refusal,
		"legion/LEGION-209", "dispatch handoff-read --issue LEGION-209 --phase", handoffWordsClause(),
	} {
		if !strings.Contains(first, want) {
			t.Errorf("the first task of the fresh session does not name %q:\n%s", want, first)
		}
	}
	if quoted := "The session this claim ran before this one, " + strconv.Quote(session) + ", was abandoned"; !strings.Contains(first, quoted) {
		t.Errorf("the first task of the fresh session does not quote the session it replaced, %q:\n%s", quoted, first)
	}
	if !strings.HasSuffix(first, "Continue Workflow. Issue: LEGION-209. Phase: implementing.") {
		t.Errorf("the first task of the fresh session is %q, want it to end with the task itself", first)
	}

	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})

	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})

	if second := h.wantPrompts(base + 2)[base+1].Message; second != "the next task" {
		t.Errorf("the next task of the fresh session is %q, want the task alone", second)
	}
}

func TestTheFreshRetroSessionUsesTheWorkingCopyInItsBrief(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	refusal := h.abandonSession()
	h.registerFresh()
	base := len(h.prompts())
	const brief = "Working copy: branch legion/LEGION-209.reads.\nContinue Workflow. Issue: LEGION-209. Phase: retro."
	h.must(RequestDeliver{Claim: h.token, Task: brief, RetroRun: 1, Generation: 1})

	prompt := h.wantPrompts(base + 1)[base].Message
	wantSays(t, prompt, session, refusal, "dispatch handoff-read --issue LEGION-209 --phase", brief)
	if strings.Contains(prompt, "your branch legion/LEGION-209 and") {
		t.Fatalf("the recovery notice names the issue's branch instead of using the retro's brief: %q", prompt)
	}
}

func TestTheFreshTesterKeepsItsGeneratedAssignmentAfterTheAbandonedSessionNotice(t *testing.T) {
	t.Parallel()
	const (
		issue   = "LEGION-209"
		task    = "generated/production/1/LEGION-209/plan-md#work@1"
		run     = "11111111-1111-4111-8111-111111111111"
		binding = "22222222-2222-4222-8222-222222222222"
	)
	const assignment = "Work on task " + task + " of " + issue + " as tester.\n\n" +
		"Use acme/widgets at revision bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.\n\n" +
		"Assigned pull request: acme/widgets#1.\n\n" +
		`Task report identity: {"run":"` + run + `","launch":1,"binding_id":"` + binding + `","phase":"testing","report_write_route":"reports"}`
	launch := claim.TaskLaunch{Issue: issue, Task: task, Attempt: run, Launch: 1}
	proof := claim.TaskLaunchProof{TeamRun: "33333333-3333-4333-8333-333333333333", BindingID: binding}
	h := newHarnessOf(t, testerClaim())
	refusal := h.abandonSession()
	h.registerFresh()
	base := len(h.prompts())

	h.must(RequestDeliver{Claim: h.token, ID: binding, Task: assignment, PlanTask: task, TaskLaunch: &launch, TaskLaunchProof: proof})

	prompt := h.wantPrompts(base + 1)[base]
	notice, found := strings.CutSuffix(prompt.Message, assignment)
	if !found || !strings.HasSuffix(notice, "\n\n") || prompt.DeliveryID != binding {
		t.Fatalf("first delivery %q = %q, want notice followed by the exact assignment for binding %s:\n%s",
			prompt.DeliveryID, prompt.Message, binding, assignment)
	}
	wantSays(t, notice, "The session this claim ran before this one, "+strconv.Quote(session)+", was abandoned", refusal)
	if pending := h.pending(); pending.TaskLaunch == nil || *pending.TaskLaunch != launch || pending.TaskLaunchProof != proof {
		t.Fatalf("pending task after delivery = %+v, want launch %+v and proof %+v", pending, launch, proof)
	}
}

func TestEveryAbandonmentIsRecordedWithItsOwnReason(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		event   Event
		why     string
		stopped bool
	}{
		{"the operator's fresh session", RequestFreshSession{Claim: testToken, By: AskedByOperator},
			"an operator asked for a fresh session of this agent", false},
		{"the controller's fresh session", RequestFreshSession{Claim: testToken, By: AskedByController},
			"the project's controller asked for a fresh session of this agent", false},
		{"a retry asking for a new session", RequestRetry{Claim: testToken, FreshSession: true}, "the retry asked for a new session", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			if tc.stopped {
				h.must(RequestStop{Claim: h.token, By: AskedByOperator})
				h.wantState(StateQueued)
			}

			h.must(tc.event)

			got := h.claim()
			if got.Session != "" || got.SessionFile != "" {
				t.Fatalf("the claim still records session %q (%s), want it abandoned", got.Session, got.SessionFile)
			}
			if got.Abandoned.Session != session || !strings.Contains(got.Abandoned.Why, tc.why) {
				t.Fatalf("the claim records %+v, want the abandoned %q and a reason naming %q", got.Abandoned, session, tc.why)
			}
		})
	}
}

func TestARefusedPromptLeavesTheAbandonedSessionStillToBeTold(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	refusal := h.abandonSession()
	h.registerFresh()
	base := len(h.prompts())
	h.conn.RefusePrompt("the agent will not take it")

	h.must(RequestDeliver{Claim: h.token, Task: "Continue Workflow. Issue: LEGION-209. Phase: implementing."})

	if first := h.wantPrompts(base + 1)[base].Message; !strings.Contains(first, session) {
		t.Fatalf("the refused prompt is %q, want it to name the abandoned session %q", first, session)
	}
	if told, stored := h.claim().Abandoned.Told, h.store.load(h.token).Abandoned.Told; told || stored {
		t.Fatalf("after the refusal the claim records the abandonment told = %v and the store %v, want it untold in both: the agent the prompt was refused by never read it", told, stored)
	}

	h.conn.FailPrompt(nil)
	h.must(StreamHello{Claim: h.token, Generation: h.generation()})

	acknowledged := h.wantPrompts(base + 2)[base+1]
	for _, want := range []string{session, "abandoned", refusal, "legion/LEGION-209",
		"dispatch handoff-read --issue LEGION-209 --phase", handoffWordsClause()} {
		if !strings.Contains(acknowledged.Message, want) {
			t.Errorf("the task the agent acknowledged does not name %q:\n%s", want, acknowledged.Message)
		}
	}
	h.wantAbandonedToldBy("", "at the acknowledgement")

	h.must(StreamTurnStart{Claim: h.token})
	h.wantAbandonedToldBy(acknowledged.DeliveryID, "once the task's turn began")
	h.must(StreamTurnEnd{Claim: h.token})

	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})

	if next := h.wantPrompts(base + 3)[base+2].Message; next != "the next task" {
		t.Errorf("the task after the one the agent acknowledged is %q, want the task alone", next)
	}
}

func TestAnAbandonedSessionsSentenceIsToldAtConfirmation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	refusal := h.abandonSession()
	h.registerFresh()
	base := len(h.prompts())
	says := []string{session, "abandoned", refusal, "legion/LEGION-209"}

	h.must(RequestDeliver{Claim: h.token, Task: "Continue Workflow. Issue: LEGION-209. Phase: implementing."})
	first := h.wantPrompts(base + 1)[base]
	wantSays(t, first.Message, says...)
	h.wantAbandonedToldBy("", "at the acknowledgement")

	h.must(StreamLateRefusal{Claim: h.token, DeliveryID: first.DeliveryID, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
	h.wantAbandonedToldBy("", "after the busy answer")

	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	second := h.wantPrompts(base + 2)[base+1]
	wantSays(t, second.Message, says...)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantAbandonedToldBy(second.DeliveryID, "once the task's turn began")

	h.must(StreamLateRefusal{Claim: h.token, DeliveryID: second.DeliveryID, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the late busy answer = %+v, want the confirmation taken back", p)
	}
	h.wantAbandonedToldBy("", "after the confirmation that told it was taken back")

	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	third := h.wantPrompts(base + 3)[base+2]
	wantSays(t, third.Message, says...)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantAbandonedToldBy(third.DeliveryID, "once the task's own turn began")
	h.must(StreamTurnEnd{Claim: h.token})

	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
	if next := h.wantPrompts(base + 4)[base+3].Message; next != "the next task" {
		t.Errorf("the task after the one whose turn told the abandonment is %q, want the task alone", next)
	}
}

func handoffWordsClause() string {
	words := make([]string, 0, len(phase.All))
	for _, p := range phase.All {
		if word, _, ok := phase.Handoff(p); ok {
			words = append(words, word)
		}
	}
	if len(words) == 0 {
		panic("no phase has a handoff record: the prompt would name none")
	}
	return "(" + strings.Join(words, ", ") + ")"
}
