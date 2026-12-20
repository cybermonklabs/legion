package daemon

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// The whole daemon on dispatch_token_broker, booted over the real Dispatch of this checkout
// (newStepRecordsRig), trades its machine identity at the package's broker for its own token, and
// Dispatch takes the planner's report-backed handoff record from it: written 201 as the daemon's
// own session, legion-daemon:<P>, naming the planner's session as its step_session, as the plan
// phase's newest record reads back. In the same run Dispatch refuses the same write 403
// HANDOFF_FORBIDDEN from a token the broker minted for the daemon's session without legion-status,
// and from one of the issue's project that proves another daemon's session.
//
// Catches: a daemon whose own calls present the shared bearer (the 400 ACTOR_KIND, then the
// completion's 502 DISPATCH_WRITE_FAILED), and a Dispatch that takes a step_session from a token
// that is not the issue's project's proven daemon.
func TestADaemonOnTheBrokerWritesItsStepsHandoffRecordAsItself(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.plan()
	var planner *stepClaimant
	for _, c := range r.claims {
		if c.role == claim.RolePlanner && c.issue == r.key {
			planner = c
		}
	}
	if planner == nil {
		t.Fatalf("the walk holds no planner of %s", r.key)
	}
	var latest struct {
		Author struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"author"`
		StepSession string `json:"step_session"`
		Version     int    `json:"version"`
	}
	r.person(http.MethodGet, "/api/v1/issues/"+r.key+"/handoffs/plan/latest", nil, http.StatusOK, &latest)
	t.Logf("the plan handoff of %s: version %d, author %s %s, step_session %s", r.key, latest.Version, latest.Author.Kind, latest.Author.ID, latest.StepSession)
	if latest.Author.Kind != "session" || latest.Author.ID != dispatch.DaemonSession(r.cfg.Project) || latest.StepSession != planner.session {
		t.Fatalf("the plan handoff of %s is %s %s's with step_session %q, want session %s's with step_session %s",
			r.key, latest.Author.Kind, latest.Author.ID, latest.StepSession, dispatch.DaemonSession(r.cfg.Project), planner.session)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	broker, jkt := sharedScratchBroker(), keyThumbprint(t, key)
	for name, token := range map[string]string{
		"a token of the daemon's session without legion-status": broker.mint(dispatch.DaemonSession(r.cfg.Project), r.cfg.Project, false, jkt),
		"a token of the issue's project proving another daemon": broker.mint(dispatch.DaemonSession("SROTHER"), r.cfg.Project, true, jkt),
	} {
		body, err := json.Marshal(map[string]string{"step_session": planner.session, "body": "A record no daemon of " + r.cfg.Project + " wrote."})
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.dispatch.base+"/api/v1/issues/"+r.key+"/handoffs/plan", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "DPoP "+token)
		response, err := (&http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}).Do(request)
		if err != nil {
			t.Fatalf("%s: POST the plan handoff: %v", name, err)
		}
		answer, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		t.Logf("%s: POST the plan handoff of %s with step_session %s = %d %s", name, r.key, planner.session, response.StatusCode, answer)
		if response.StatusCode != http.StatusForbidden || !strings.Contains(string(answer), `"HANDOFF_FORBIDDEN"`) {
			t.Errorf("%s: POST the plan handoff = %d %s, want 403 HANDOFF_FORBIDDEN", name, response.StatusCode, answer)
		}
	}
}
