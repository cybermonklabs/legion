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

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The two processes one session id can be claimed under: the one that registered the session and
// holds the role, and a second that resumed that id - another Oh My Pi Envoy extension instance,
// another Claude Code channel-server process - and so sends the same session_id with a client
// instance of its own.
const (
	holdingProcess = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	secondProcess  = "9b8a7c6d5e4f3a2b9b8a7c6d5e4f3a2b"
)

// roleClaimProcessRig is one listener's role routes over one listener's stores: POST
// /v1/roles/set with the live window main gives it (withRoleClaimDrain reads it from the rig's
// own session registry, as main reads it from its own), the route's log, and the lookup every
// refused claimant reads to see which process holds the role.
type roleClaimProcessRig struct {
	deps *listenerDeps
	logs *logtest.Buffer
	set  http.Handler
}

// newRoleClaimProcessRig registers sessionID as the process that registered it (holdingProcess)
// and returns the routes over it. The registration is written once and never again by these
// tests: what each claim states is the process making it, and the record is the thing the claim
// rule stops trusting.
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

// claim is a soft claim of role under sessionID by the process instance names, as a client makes
// it. An empty instance is a request that states none: a client predating the field, whose claim
// is weighed by the standing claim's renewal alone.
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

// seed is the claim that puts role in the hands of instance, which every test here starts from.
func (r *roleClaimProcessRig) seed(t *testing.T, sessionID, role, instance string) {
	t.Helper()
	if recorder := r.claim(sessionID, role, instance); recorder.Code != http.StatusOK {
		t.Fatalf("seed claim of %s by %q: status %d %s, want 200", role, instance, recorder.Code, recorder.Body.String())
	}
}

// lookup is GET /v1/roles/<role>, the answer a refused claimant reads.
func (r *roleClaimProcessRig) lookup(role string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	roleGetHandler(r.deps, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/roles/"+role, nil))
	return recorder
}

// holdingProcessOf is the process the stored claim names, read from the bucket itself with the
// test binary's deadline as the read's only bound (testwait.Context).
func (r *roleClaimProcessRig) holdingProcessOf(t *testing.T, role string) string {
	t.Helper()
	claim, err := r.deps.registry.RoleClaim(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read %s's claim: %v", role, err)
	}
	return claim.ClientInstanceID
}

// A claim from the very process the standing claim names is granted at once, however recently
// that claim was renewed: it is that process's own role, and a claim is how it says so again.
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

// The incident this guards: a second process resumes a live session's id and claims the role its
// first process holds. The claim's own renewal is inside the live window, so the role stays where
// it is and the claimant reads the 409 that names the holder - and the route logs the refusal
// with both processes, so an operator sees the second one being held off.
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

// Each rig that serves the claim route runs its two registries on the one clock the row moves: the
// route stamps a claim with the registration time the session registry wrote, and the claim
// registry weighs that claim's renewal (store.Registry.ClaimRenewedWithin). Each case opens a rig
// on a fake of its own, or the harness's own (listenerDeliveryHarness.sessionClock), and checks
// both ways the two can part. First it lets wall time pass, as a loaded row does, registers, and
// requires a claim stamped at that registration to read renewed within the same span: a claim
// registry on the wall clock beside a session registry that stood still reads it at least that old.
// Then it moves the row's clock an hour and requires the same claim to read lapsed past a minute: a
// claim registry on a clock the row does not move reads it as young as before. On a rig that parts
// them, a same-session 409 a row holds lasts only until the row has run one live window, or past
// the moment the row moved its clock to.
func TestEachRigJudgesARegistrationTimeOnTheClockThatStampedIt(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_one_clock"
		ran       = 20 * time.Millisecond
	)
	type opened struct {
		registry *store.Registry
		sessions *session.SessionRegistry
		move     func(time.Duration)
	}
	for name, open := range map[string]func(t *testing.T) opened{
		"setupSessionsTest": func(t *testing.T) opened {
			clock := clocktest.New(time.Now())
			registry, sessions := setupSessionsTestAt(t, testnats.URL(t), clock, nil, nil)
			return opened{registry, sessions, clock.Advance}
		},
		"trailingListeners": func(t *testing.T) opened {
			clock := clocktest.New(time.Now())
			claimant, _ := trailingListenersOn(t, clock, nil)
			return opened{claimant.registry, claimant.sessions, clock.Advance}
		},
		"newListenerDeliveryHarness": func(t *testing.T) opened {
			harness := newListenerDeliveryHarness(t)
			return opened{harness.registry, harness.sessions, harness.sessionClock.Advance}
		},
		"newSessionConsumerRig": func(t *testing.T) opened {
			url := testnats.URL(t)
			clock := clocktest.New(time.Now())
			rig := newSessionConsumerRigAt(t, relayRigClient(t, url), url, clock.Now)
			return opened{rig.harness.registry, rig.harness.sessions, clock.Advance}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := open(t)
			testwait.Span(t, ran, "the row needs wall time to pass before its registration, and no state of the test or action of the registries moves the wall clock")
			registerInstance(t, rig.sessions, sessionID, holdingProcess)
			entry, err := rig.sessions.Get(sessionID)
			if err != nil {
				t.Fatalf("read %s's registration: %v", sessionID, err)
			}
			claim := store.RoleClaim{HolderSessionID: sessionID, ClientInstanceID: holdingProcess, ClaimedAt: entry.UpdatedAt, RenewedAt: entry.UpdatedAt}
			if !rig.registry.ClaimRenewedWithin(claim, ran) {
				t.Fatalf("a claim renewed at %s's registration time %d reads older than %s on the claim registry's clock: the claim registry reads a clock that ran on while the session registry's stood still", sessionID, entry.UpdatedAt, ran)
			}
			rig.move(time.Hour)
			if rig.registry.ClaimRenewedWithin(claim, time.Minute) {
				t.Fatalf("a claim renewed at %s's registration time %d still reads renewed within a minute after the row moved its clock an hour: the claim registry does not read the clock the row moves", sessionID, entry.UpdatedAt)
			}
		})
	}
}

// Once nobody has answered for the claim inside the live window, the second process takes the
// role: the holder it names has stopped renewing it, and a claim stale by that much is the one
// thing that frees a role still claimed under the id the claimant is registering as its own.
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

// A claim without soft is last-claim-wins: it reads no holder, so the refusal that holds a second
// process of one session id off the role (roleOwnSessionVerdict) does not reach it. A second
// process under the holder's session id takes the role with a 200 inside the live window, and the
// stored claim then names that second process. The soft claim refused first, at the same moment,
// is what shows the claim was made inside the window.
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

// The refill this guards: a listener restart leaves the role claim view unable to answer, and
// while it cannot, a registration renews only the roles its interest row names, so a claim only the
// view would have named goes unrenewed (store.Registry.RenewRoleClaims). A renewal older than the
// live window then says nothing about the holder, and a refill longer than the window would hand
// the live holder's role to the second process. The claim fails closed instead, with the 503 the
// route answers every read that did not answer with, and writes nothing.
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

// What the refusal above weighs is the view's state and not the claim's: the very same request,
// against the very same record, is granted once the view answers again. The refill is what the
// claimant waits out, and a registration by the holder landing inside it is what would keep the
// role where it is.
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

// The gate holds off the second process alone. A claim from the process the standing claim names
// rests on no renewal at all - the claim says it is that process's role - so the refilling view
// takes nothing from it: this is the holder's own process re-claiming its role after the listener
// restart that left the view refilling, and refusing it would strand it until the refill ended.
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

// A claim record that names no process - one an earlier build wrote, or one whose claimant stated
// none - is no match for any claimant, so it is weighed by its renewal alone. It carries none
// either, so the moment it was claimed is what the window is measured from
// (store.RoleClaim.LastAnsweredAt): the role is kept while that moment is inside the window and
// granted once it is older, which is how a claim standing from before this build is taken over.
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

// A request that states no process is the same rule from the other side: it matches the claim's
// process no more than an absent claim matches a stated one, so it waits out the claim's renewal
// and takes the role once nobody answers for it. That is a client predating the field claiming a
// role held under its own session id.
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

// The lookup answers the process the claim names beside the holder's session id, so a client
// refused the role can see that the holder is another process of its own session id - the 409 of
// POST /v1/roles/set names the session alone. A claim that names no process leaves the field out
// altogether, as the 404 of a lapsed holder does: a client reads an absent field as "no other
// process holds this role" and an empty one as "another process does", so an empty one would
// send the holder of such a claim a soft claim it does not need and a 409 naming itself. The body
// is decoded into a map, because a member decoded into a *string field reads null as absent.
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

// The 404 of a lapsed holder names its process too, on the same field: the claim stands until the
// role reaper takes it, so a client reading this answer still needs to know which process holds
// it. The holder here has left the session bucket, which is what makes the lookup a 404.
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

// The 404 of a lapsed holder whose claim names no process leaves client_instance_id out, as the
// 200 of such a claim does (TestTheRoleLookupAnswersTheProcessTheHoldersClaimNames says why an
// empty field would mislead the client). A resolution counts a holder lapsed in three forms
// (roles.ResolveHolder): its record gone, its record standing past the live window
// (unresponsive), and its record standing past the gone horizon (gone). Where the record stands it
// still names the process that registered the session, which is no process the claim names, so
// each row first reads the record it lapses. The body is decoded into a map, because
// listenerwire.RoleRefusal's string member cannot tell an empty field from no field.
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
