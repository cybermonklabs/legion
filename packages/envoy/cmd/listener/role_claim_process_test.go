package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/nats-io/nats.go"
)

const (
	holdingProcess = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	secondProcess  = "9b8a7c6d5e4f3a2b9b8a7c6d5e4f3a2b"
)

type roleClaimProcessRig struct {
	deps *listenerDeps
	logs *logtest.Buffer
	set  http.Handler
}

func newRoleClaimProcessRig(t *testing.T, sessionID string) *roleClaimProcessRig {
	t.Helper()
	registry, sessions := setupSessionsTest(t, nil, nil)
	deps := holdRouteBounds(withRoleClaimDrain(t, &listenerDeps{client: setupPublishTestClient(t), registry: registry, sessions: sessions}))
	holdDeliveryBounds(deps.delivery)
	registerInstance(t, sessions, sessionID, holdingProcess)
	logs := &logtest.Buffer{}
	return &roleClaimProcessRig{
		deps: deps,
		logs: logs,
		set:  roleSetHandler(deps, "test-machine", logging.NewWithWriter("test", logs)),
	}
}

func (r *roleClaimProcessRig) claim(sessionID, role, instance string) *httptest.ResponseRecorder {
	instanceField := ""
	if instance != "" {
		instanceField = fmt.Sprintf(`,"client_instance_id":%q`, instance)
	}
	body := fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true%s}`, sessionID, role, instanceField)
	recorder := httptest.NewRecorder()
	r.set.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set", strings.NewReader(body)))
	return recorder
}

func (r *roleClaimProcessRig) seed(t *testing.T, sessionID, role, instance string) {
	t.Helper()
	if recorder := r.claim(sessionID, role, instance); recorder.Code != http.StatusOK {
		t.Fatalf("seed claim of %s by %q: status %d %s, want 200", role, instance, recorder.Code, recorder.Body.String())
	}
}

func (r *roleClaimProcessRig) lookup(role string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	roleGetHandler(r.deps, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/roles/"+role, nil))
	return recorder
}

func (r *roleClaimProcessRig) holdingProcessOf(t *testing.T, role string) string {
	t.Helper()
	claim, err := r.deps.registry.RoleClaim(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read %s's claim: %v", role, err)
	}
	return claim.ClientInstanceID
}

func TestARoleClaimUnderOneSessionIdIsGrantedToTheProcessTheClaimNames(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_shared_id"
		role      = "legion-controller"
	)
	rig := newRoleClaimProcessRig(t, sessionID)
	rig.seed(t, sessionID, role, holdingProcess)

	recorder := rig.claim(sessionID, role, holdingProcess)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the holding process's own claim: status %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	if got := rig.holdingProcessOf(t, role); got != holdingProcess {
		t.Fatalf("the stored claim names the process %q, want %q", got, holdingProcess)
	}
}

func TestASecondProcessOfOneSessionIdIsRefusedTheRoleWhileTheHoldersClaimIsRenewed(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_shared_id"
		role      = "legion-controller"
	)
	rig := newRoleClaimProcessRig(t, sessionID)
	rig.seed(t, sessionID, role, holdingProcess)

	recorder := rig.claim(sessionID, role, secondProcess)
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), `"holder":"`+sessionID+`"`) {
		t.Fatalf("a second process's claim of a renewed role: status %d %s, want 409 naming %s", recorder.Code, recorder.Body.String(), sessionID)
	}
	if got := rig.holdingProcessOf(t, role); got != holdingProcess {
		t.Fatalf("the stored claim names the process %q after the refusal, want %q: a refused claim writes nothing", got, holdingProcess)
	}
	logged := rig.logs.String()
	for _, want := range []string{`"role":"` + role + `"`, `"session_id":"` + sessionID + `"`, `"holder_client_instance_id":"` + holdingProcess + `"`, `"client_instance_id":"` + secondProcess + `"`} {
		if !strings.Contains(logged, want) {
			t.Fatalf("refusal log = %q, want a line carrying %s", logged, want)
		}
	}
}

func TestASecondProcessOfOneSessionIdTakesTheRoleOnceTheClaimsRenewalIsOlderThanTheWindow(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_shared_id"
		role      = "legion-controller"
	)
	rig := newRoleClaimProcessRig(t, sessionID)
	rig.seed(t, sessionID, role, holdingProcess)
	ageRoleClaim(t, rig.deps, role, 2*roleClaimLiveWindow(rig.deps))

	recorder := rig.claim(sessionID, role, secondProcess)
	if recorder.Code != http.StatusOK {
		t.Fatalf("a second process's claim of a role nobody renews: status %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	if got := rig.holdingProcessOf(t, role); got != secondProcess {
		t.Fatalf("the stored claim names the process %q, want the claimant's %q", got, secondProcess)
	}
}

func TestAClaimWithoutSoftFromASecondProcessOfOneSessionIdTakesTheRole(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_shared_id"
		role      = "legion-controller"
	)
	rig := newRoleClaimProcessRig(t, sessionID)
	rig.seed(t, sessionID, role, holdingProcess)
	if refused := rig.claim(sessionID, role, secondProcess); refused.Code != http.StatusConflict {
		t.Fatalf("a soft claim from the second process: status %d %s, want 409", refused.Code, refused.Body.String())
	}

	body := fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, sessionID, role, secondProcess)
	recorder := httptest.NewRecorder()
	rig.set.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set", strings.NewReader(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("a claim without soft from the second process: status %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	if got := rig.holdingProcessOf(t, role); got != secondProcess {
		t.Fatalf("the stored claim names the process %q, want %q", got, secondProcess)
	}
}

func TestASecondProcessOfOneSessionIdIsRefusedTheRoleWhileTheRoleClaimViewCannotAnswer(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_shared_id"
		role      = "legion-controller"
	)
	rig := newRoleClaimProcessRig(t, sessionID)
	rig.seed(t, sessionID, role, holdingProcess)
	ageRoleClaim(t, rig.deps, role, 2*roleClaimLiveWindow(rig.deps))
	refuseRoleClaimView(t, rig.deps.registry)

	recorder := rig.claim(sessionID, role, secondProcess)
	if !roleViewUnanswered(recorder) {
		t.Fatalf("a second process's claim of a stale claim while the role claim view cannot answer: status %d, Retry-After %q, body %s; want the bus-unavailable 503 naming the role claim view's refusal",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	if got := rig.holdingProcessOf(t, role); got != holdingProcess {
		t.Fatalf("the stored claim names the process %q after the refusal, want the holder's %q: a claim refused for the view writes nothing", got, holdingProcess)
	}
}

func TestASecondProcessOfOneSessionIdTakesTheRoleOnceTheRoleClaimViewAnswersAgain(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_shared_id"
		role      = "legion-controller"
	)
	rig := newRoleClaimProcessRig(t, sessionID)
	rig.seed(t, sessionID, role, holdingProcess)
	ageRoleClaim(t, rig.deps, role, 2*roleClaimLiveWindow(rig.deps))
	answerAgain := refuseRoleClaimView(t, rig.deps.registry)
	if recorder := rig.claim(sessionID, role, secondProcess); !roleViewUnanswered(recorder) {
		t.Fatalf("a second process's claim while the role claim view cannot answer: status %d, Retry-After %q, body %s; want the bus-unavailable 503 naming the role claim view's refusal",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}

	answerAgain()

	recorder := rig.claim(sessionID, role, secondProcess)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the same claim once the role claim view answers again: status %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	if got := rig.holdingProcessOf(t, role); got != secondProcess {
		t.Fatalf("the stored claim names the process %q, want the claimant's %q", got, secondProcess)
	}
}

func TestARoleClaimFromTheProcessTheClaimNamesIsGrantedWhileTheRoleClaimViewCannotAnswer(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_shared_id"
		role      = "legion-controller"
	)
	rig := newRoleClaimProcessRig(t, sessionID)
	rig.seed(t, sessionID, role, holdingProcess)
	refuseRoleClaimView(t, rig.deps.registry)

	recorder := rig.claim(sessionID, role, holdingProcess)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the holding process's own claim while the role claim view cannot answer: status %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	if got := rig.holdingProcessOf(t, role); got != holdingProcess {
		t.Fatalf("the stored claim names the process %q, want %q", got, holdingProcess)
	}
}

func TestARoleClaimRecordThatNamesNoProcessIsWeighedByTheMomentItWasClaimed(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_shared_id"
		role      = "legion-controller"
	)
	rig := newRoleClaimProcessRig(t, sessionID)
	rig.seed(t, sessionID, role, "")
	if got := rig.holdingProcessOf(t, role); got != "" {
		t.Fatalf("the seeded claim names the process %q, want none: its claimant stated none", got)
	}

	refused := rig.claim(sessionID, role, secondProcess)
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"holder":"`+sessionID+`"`) {
		t.Fatalf("a claim over a record claimed inside the window: status %d %s, want 409 naming %s", refused.Code, refused.Body.String(), sessionID)
	}

	ageRoleClaim(t, rig.deps, role, 2*roleClaimLiveWindow(rig.deps))
	granted := rig.claim(sessionID, role, secondProcess)
	if granted.Code != http.StatusOK {
		t.Fatalf("a claim over a record claimed a window ago: status %d %s, want 200", granted.Code, granted.Body.String())
	}
	if got := rig.holdingProcessOf(t, role); got != secondProcess {
		t.Fatalf("the stored claim names the process %q, want the claimant's %q", got, secondProcess)
	}
}

func TestARoleClaimThatStatesNoProcessIsWeighedByTheStandingClaimsRenewal(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_shared_id"
		role      = "legion-controller"
	)
	rig := newRoleClaimProcessRig(t, sessionID)
	rig.seed(t, sessionID, role, holdingProcess)

	refused := rig.claim(sessionID, role, "")
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"holder":"`+sessionID+`"`) {
		t.Fatalf("a claim that states no process against a renewed claim: status %d %s, want 409 naming %s", refused.Code, refused.Body.String(), sessionID)
	}
	if got := rig.holdingProcessOf(t, role); got != holdingProcess {
		t.Fatalf("the stored claim names the process %q after the refusal, want %q", got, holdingProcess)
	}

	ageRoleClaim(t, rig.deps, role, 2*roleClaimLiveWindow(rig.deps))
	granted := rig.claim(sessionID, role, "")
	if granted.Code != http.StatusOK {
		t.Fatalf("a claim that states no process against a claim nobody renews: status %d %s, want 200", granted.Code, granted.Body.String())
	}
	if got := rig.holdingProcessOf(t, role); got != "" {
		t.Fatalf("the stored claim names the process %q, want none: its claimant stated none", got)
	}
}

func TestTheRoleLookupAnswersTheProcessTheHoldersClaimNames(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_shared_id"
	rig := newRoleClaimProcessRig(t, sessionID)
	for name, tc := range map[string]struct{ role, instance string }{
		"a claim that names its process": {role: "legion-controller", instance: holdingProcess},
		"a claim that names none":        {role: "legion-delivery", instance: ""},
	} {
		t.Run(name, func(t *testing.T) {
			rig.seed(t, sessionID, tc.role, tc.instance)
			recorder := rig.lookup(tc.role)
			if recorder.Code != http.StatusOK {
				t.Fatalf("GET /v1/roles/%s: status %d %s, want 200", tc.role, recorder.Code, recorder.Body.String())
			}
			var answer map[string]json.RawMessage
			if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
				t.Fatalf("decode %s: %v", recorder.Body.String(), err)
			}
			if holder := string(answer["holder"]); holder != `"`+sessionID+`"` {
				t.Fatalf("the lookup answers holder %s, want %q: %s", holder, sessionID, recorder.Body.String())
			}
			value, present := answer["client_instance_id"]
			switch {
			case tc.instance == "" && present:
				t.Fatalf("the lookup of a claim that names no process answers client_instance_id %s, want the field left out: %s", value, recorder.Body.String())
			case tc.instance != "" && string(value) != `"`+tc.instance+`"`:
				t.Fatalf("the lookup answers client_instance_id %s, want %q: %s", value, tc.instance, recorder.Body.String())
			}
		})
	}
}

func TestTheRoleLookupAnswersALapsedHoldersProcess(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_shared_id"
		role      = "legion-controller"
	)
	rig := newRoleClaimProcessRig(t, sessionID)
	rig.seed(t, sessionID, role, holdingProcess)
	if err := rig.deps.sessions.Delete(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("end %s's session: %v", sessionID, err)
	}

	recorder := rig.lookup(role)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("GET /v1/roles/%s once its holder's record has gone: status %d %s, want 404", role, recorder.Code, recorder.Body.String())
	}
	var answer listenerwire.RoleRefusal
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body.String(), err)
	}
	if answer.Holder != sessionID || answer.ClientInstanceID != holdingProcess {
		t.Fatalf("the lapsed answer names holder %q of process %q, want %q of %q", answer.Holder, answer.ClientInstanceID, sessionID, holdingProcess)
	}
}

func TestTheRoleLookupOfALapsedClaimThatNamesNoProcessLeavesTheFieldOut(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_shared_id"
		role      = "legion-controller"
	)
	for _, row := range []struct {
		name    string
		deleted bool
		elapsed time.Duration
		state   session.State
	}{
		{name: "a holder whose record has gone", deleted: true, state: session.Gone},
		{name: "an unresponsive holder whose record stands", elapsed: 90 * time.Second, state: session.Unresponsive},
		{name: "a gone holder whose record still stands", elapsed: 3 * time.Minute, state: session.Gone},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			d, now := stalledSessionsRig(t)
			holdRouteBounds(d)
			register(t, d, sessionID, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, ClientInstanceID: holdingProcess})
			claimRoles(t, d.registry, sessionID, role)
			if claim, err := d.registry.RoleClaim(ctx, role); err != nil || claim.ClientInstanceID != "" {
				t.Fatalf("the seeded claim is %+v, %v; want one that names no process", claim, err)
			}
			if row.deleted {
				if err := d.sessions.Delete(ctx, sessionID); err != nil {
					t.Fatalf("end %s's session: %v", sessionID, err)
				}
			}
			now.advance(row.elapsed)
			stored, err := d.sessions.Refresh(ctx, sessionID)
			switch {
			case row.deleted && !errors.Is(err, nats.ErrKeyNotFound):
				t.Fatalf("%s's record once its session ended: %+v, %v; want none", sessionID, stored, err)
			case !row.deleted && (err != nil || stored.ClientInstanceID != holdingProcess):
				t.Fatalf("%s's record: %+v, %v; want it standing and naming the process %s", sessionID, stored, err, holdingProcess)
			}

			recorder := httptest.NewRecorder()
			roleGetHandler(d, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/roles/"+role, nil))
			if recorder.Code != http.StatusNotFound {
				t.Fatalf("GET /v1/roles/%s: status %d %s, want 404", role, recorder.Code, recorder.Body.String())
			}
			var answer map[string]json.RawMessage
			if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
				t.Fatalf("decode %s: %v", recorder.Body.String(), err)
			}
			if holder, state := string(answer["holder"]), string(answer["holder_state"]); holder != `"`+sessionID+`"` || state != `"`+string(row.state)+`"` {
				t.Fatalf("the lapsed answer names holder %s in state %s, want %q in %q: %s", holder, state, sessionID, row.state, recorder.Body.String())
			}
			if value, present := answer["client_instance_id"]; present {
				t.Fatalf("the lapsed answer of a claim that names no process holds client_instance_id %s, want the field left out: %s", value, recorder.Body.String())
			}
		})
	}
}
