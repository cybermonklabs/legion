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

func TestAFreshSessionsClaimRecordsTheSessionItLeftAndWhy(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	why := h.abandonSession()

	for where, got := range map[string]AbandonedSession{"the machine": h.claim().Abandoned, "the store": h.store.load(h.token).Abandoned} {
		if got.Session != session || got.SessionFile != sessionFile || !strings.Contains(got.Why, why) {
			t.Fatalf("%s records %+v, want the session %q it left behind and why", where, got, session)
		}
	}
	h.registerFresh()
	if got := h.claim(); got.Session != replacingSession || got.Abandoned.Session != session {
		t.Fatalf("the new session's claim records session %q and abandoned %+v, want %q and the %q it replaced", got.Session, got.Abandoned, replacingSession, session)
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
