package supervise

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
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
	h.tasks.answerWith(freshSessionHolder)
	h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: replacingSession})
}

func freshSessionHolder(taskPublish) (string, error) { return replacingSession, nil }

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
	h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})
	h.wantState(StateRetired)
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

	// The fresh agent has taken that first task, so it has read it: the next one is the task
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.must(StreamTurnEnd{Claim: h.token})

	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})

	if second := h.wantPrompts(base + 2)[base+1].Message; second != "the next task" {
		t.Errorf("the next task of the fresh session is %q, want the task alone", second)
	}
}

func TestEveryAbandonmentIsRecordedWithItsOwnReason(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		event Event
		why   string
	}{
		{"the operator forgetting the session", RequestForgetSession{Claim: testToken, Session: session, By: SuspendedByOperator}, "forget-session"},
		{"the controller's fresh session", RequestForgetSession{Claim: testToken, Session: session, By: SuspendedByController},
			"the project's controller asked for a fresh session of this agent"},
		{"a retry asking for a new session", RequestRetry{Claim: testToken, FreshSession: true}, "the retry asked for a new session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})
			h.wantState(StateRetired)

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

// A publish the listener refused reached nobody, so the abandoned session is still owed to the
// fresh agent: the task stays queued and the claim and the store both still record the sentence
// as untold. The publish that goes carries it again, and the agent's take of that message is what
// marks it told — not the publish, which says only that the message waits on the holder's subject
// — so the task after it is the task alone. Marking it at the send would omit those details
// from the first task the fresh session actually takes.
func TestARefusedPublishLeavesTheAbandonedSessionStillToBeTold(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	refusal := h.abandonSession()
	h.registerFresh()
	base := len(h.prompts())
	h.tasks.answerWith(func(taskPublish) (string, error) { return "another-session", nil })

	h.must(RequestDeliver{Claim: h.token, Task: "Continue Workflow. Issue: LEGION-209. Phase: implementing."})

	if first := h.wantPrompts(base + 1)[base].Message; !strings.Contains(first, session) {
		t.Fatalf("the refused publish is %q, want it to name the abandoned session %q", first, session)
	}
	if told, stored := h.claim().Abandoned.Told, h.store.load(h.token).Abandoned.Told; told || stored {
		t.Fatalf("after the refusal the claim records the abandonment told = %v and the store %v, want it untold in both: the publish reached no session of the claim's", told, stored)
	}

	// The shim's next hello publishes the task again, and this time it reaches the claim's session.
	h.tasks.answerWith(freshSessionHolder)
	h.must(StreamHello{Claim: h.token, Generation: h.generation()})

	published := h.wantPrompts(base + 2)[base+1]
	for _, want := range []string{session, "abandoned", refusal, "legion/LEGION-209",
		"dispatch handoff-read --issue LEGION-209 --phase", handoffWordsClause()} {
		if !strings.Contains(published.Message, want) {
			t.Errorf("the task the listener stored does not name %q:\n%s", want, published.Message)
		}
	}
	h.wantAbandonedToldBy("", "at the publish")

	// The agent takes that task, which tells the abandonment, and once its turn is over the one
	// after it is the task alone.
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.wantAbandonedToldBy(published.DeliveryID, "once the agent took the task")
	h.must(StreamTurnEnd{Claim: h.token})

	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})

	if next := h.wantPrompts(base + 3)[base+2].Message; next != "the next task" {
		t.Errorf("the task after the one the agent took is %q, want the task alone", next)
	}
}

// The abandoned session's sentence is told at the take of the message that carried it, by the
// rule the record of a let-go follows (confirmCarrying). A turn of the fresh agent's own takes no
// card of it, so the abandonment is still untold after that turn, and the publication stands, so
// nothing goes again. The agent's take of the task tells it, by that delivery. A provider error
// that ends the turn which took it leaves the task owed: the confirmation goes back, and the
// telling with it, so the task's next publish names the session again, and the take of that
// message tells it.
func TestAnAbandonedSessionsSentenceIsToldAtTheTake(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	refusal := h.abandonSession()
	h.registerFresh()
	base := len(h.prompts())
	says := []string{session, "abandoned", refusal, "legion/LEGION-209"}

	h.must(RequestDeliver{Claim: h.token, Task: "Continue Workflow. Issue: LEGION-209. Phase: implementing."})
	first := h.wantPrompts(base + 1)[base]
	wantSays(t, first.Message, says...)
	h.wantAbandonedToldBy("", "at the publish")

	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantAbandonedToldBy("", "after a turn that took no card of the task")
	h.wantPrompts(base + 1)

	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.wantAbandonedToldBy(first.DeliveryID, "once the agent took the task")

	// The provider fails the last run of that turn: the task is owed still, and what its take told
	// is taken back with the confirmation.
	h.must(StreamAnswered{Claim: h.token, Model: "anthropic/claude", StopReason: "error", Generation: h.generation()})
	h.must(StreamTurnEnd{Claim: h.token})
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the turn the provider failed = %+v, want the confirmation taken back", p)
	}
	h.wantAbandonedToldBy("", "after the confirmation that told it was taken back")

	h.advance(promptRetryDelay(1))
	second := h.wantPrompts(base + 2)[base+1]
	wantSays(t, second.Message, says...)
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.wantAbandonedToldBy(second.DeliveryID, "once the agent took the task again")
	h.must(StreamTurnEnd{Claim: h.token})

	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
	if next := h.wantPrompts(base + 3)[base+2].Message; next != "the next task" {
		t.Errorf("the task after the one whose take told the abandonment is %q, want the task alone", next)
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
