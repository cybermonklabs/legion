package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func askTurnOf(t *testing.T, c liveClaim, body map[string]any) (int, TurnAskResponse) {
	t.Helper()
	recorder := c.h.request(http.MethodPost, "/legion/v1/claims/turn-ask", body, nil)
	var answer TurnAskResponse
	if recorder.Code == http.StatusOK {
		decodeInto(t, recorder, &answer)
	}
	return recorder.Code, answer
}

func TestTurnAskAnswersTheClaimsOwnSessionFromItsMachine(t *testing.T) {
	t.Parallel()
	h, _, tester := taskHarness(t)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	own := func(extra map[string]any) map[string]any {
		body := map[string]any{"claimToken": string(tester.token), "sessionId": tester.session, "secret": tester.secret, "ask": "envoy:1"}
		for k, v := range extra {
			body[k] = v
		}
		return body
	}
	if code, answer := askTurnOf(t, tester, own(nil)); code != http.StatusOK || !answer.Start {
		t.Fatalf("the idle tester's turn ask = %d %+v, want 200 start", code, answer)
	}
	if !machineOf(t, tester).View().TurnAsked(h.supervisor.deps.Clock.Now()) {
		t.Fatal("the tester's machine records no allowed turn once its ask was answered start")
	}
	if code, answer := askTurnOf(t, tester, own(map[string]any{"forget": true})); code != http.StatusOK || answer.Start {
		t.Fatalf("the tester's forget of its turn ask = %d %+v, want 200 and no start", code, answer)
	}
	if machineOf(t, tester).View().TurnAsked(h.supervisor.deps.Clock.Now()) {
		t.Fatal("the tester's machine still records the allowed turn its session forgot")
	}
	for name, body := range map[string]map[string]any{
		"another claim's secret": own(map[string]any{"secret": implementer.secret}),
		"no ask":                 own(map[string]any{"ask": ""}),
		"an unknown member":      own(map[string]any{"turn": "1"}),
	} {
		if code, _ := askTurnOf(t, tester, body); code == http.StatusOK {
			t.Errorf("a turn ask with %s = 200, want it refused", name)
		}
	}
}
