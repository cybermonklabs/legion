package supervise

import (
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

	for _, want := range []string{
		session, "abandoned", refusal,
		"legion/LEGION-209", "dispatch handoff-read --issue LEGION-209 --phase", handoffWordsClause(),
	} {
	}

	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})

}

func TestTheFreshRetroSessionUsesTheWorkingCopyInItsBrief(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_ = h.abandonSession()
	h.registerFresh()
	const brief = "Working copy: branch legion/LEGION-209.reads.\nContinue Workflow. Issue: LEGION-209. Phase: retro."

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
	h := newHarnessOf(t, testerClaim())
	_ = h.abandonSession()
	h.registerFresh()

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
	h.conn.RefusePrompt("the agent will not take it")

	if told, stored := h.claim().Abandoned.Told, h.store.load(h.token).Abandoned.Told; told || stored {
		t.Fatalf("after the refusal the claim records the abandonment told = %v and the store %v, want it untold in both: the agent the prompt was refused by never read it", told, stored)
	}

	h.conn.FailPrompt(nil)
	h.must(StreamHello{Claim: h.token, Generation: h.generation()})

	for _, want := range []string{session, "abandoned", refusal, "legion/LEGION-209",
		"dispatch handoff-read --issue LEGION-209 --phase", handoffWordsClause()} {
	}
	h.wantAbandonedToldBy("", "at the acknowledgement")

	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})

}

func TestAnAbandonedSessionsSentenceIsToldAtConfirmation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_ = h.abandonSession()
	h.registerFresh()

	h.wantAbandonedToldBy("", "at the acknowledgement")

	h.wantAbandonedToldBy("", "after the busy answer")

	h.must(StreamTurnEnd{Claim: h.token})
	h.must(StreamTurnStart{Claim: h.token})

	h.wantAbandonedToldBy("", "after the confirmation that told it was taken back")

	h.must(StreamTurnEnd{Claim: h.token})
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})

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
