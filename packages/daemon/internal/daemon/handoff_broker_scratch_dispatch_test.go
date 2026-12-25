package daemon

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestADaemonOnTheBrokerWritesItsStepsHandoffRecordAsItself(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1, bindNoReportLaunch)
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

func bindNoReportLaunch(r *stepRecordsRig) {
	t := r.t
	t.Helper()
	upstream, err := url.Parse(r.cfg.DispatchURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPut && strings.Contains(req.URL.Path, "/runs/") && strings.Contains(req.URL.Path, "/launches/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":"NOT_FOUND","error":"this rig binds no report launch"}`)
			return
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(front.Close)
	r.dispatch.acceptProofsAt(front.URL)
	r.cfg.DispatchURL = front.URL
}
