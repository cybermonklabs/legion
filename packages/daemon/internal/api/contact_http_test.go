package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/apihealth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type r1APIClock struct{ *clocktest.Fake }

func (c r1APIClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	return c.Fake.AfterFunc(d, f)
}
func (c r1APIClock) At(at time.Time, f func()) supervise.Cancel {
	return c.AfterFunc(at.Sub(c.Now()), f)
}
func (c r1APIClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

func r1ContactHarness(t *testing.T) (*harness, r1APIClock, *apihealth.Health) {
	t.Helper()
	h := newHarnessUnrelaunchable(t)
	clock := r1APIClock{clocktest.New(stillClock{}.Now())}
	health := apihealth.New(clock.Now())
	h.supervisor.deps.Clock = clock
	h.supervisor.deps.ContactHealth = health
	h.supervisor.deps.ContactReportingContract = ContactReportingContract()
	h.runtime.Now = clock.Now
	return h, clock, health
}

func r1ReadyHTTP(t *testing.T, h *harness, server *httptest.Server, issue string, role claim.Role, pod string, contract int) liveClaim {
	t.Helper()
	token, err := claim.NewToken(testProject, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	if pod != "" {
		h.runtime.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: token,
			Incarnation: runtime.SandboxIncarnation(pod, 1), Sandbox: &runtime.SandboxLocator{
				Namespace: "test", Name: "test-" + issue, PodUID: pod, Container: runtime.IssuePodContainer, Generation: 1}}})
	}
	_, boot := h.launch(issue, role)
	session := "contact-" + string(role) + "-" + issue
	registered := r1Post(server.Client(), h.ctx, server.URL+"/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: boot, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl", AgentID: session, PluginContract: contract,
	}, "")
	if registered.err != nil || registered.status != http.StatusOK {
		t.Fatalf("register = %+v", registered)
	}
	registration := r1Decode[claim.RegisterResponse](t, registered)
	ready := r1Post(server.Client(), h.ctx, server.URL+"/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registration.Secret, Generation: registration.Generation,
	}, "")
	if ready.err != nil || ready.status != http.StatusNoContent {
		t.Fatalf("ready = %+v", ready)
	}
	return liveClaim{h: h, token: token, session: session, secret: registration.Secret, tree: issue, issue: issue}
}

func r1OwedHTTP(server *httptest.Server, worker liveClaim, lease bool) r1HTTPAnswer {
	return r1Post(server.Client(), worker.h.ctx, server.URL+"/legion/v1/claims/owed", map[string]any{
		"claimToken": worker.token, "sessionId": worker.session, "secret": worker.secret, "lease": lease,
	}, "")
}

func TestR1HTTPContactEvidence(t *testing.T) {
	for _, row := range []struct {
		name, secondPod string
		contractOffset  int
		pods            int
		state           apihealth.State
	}{
		{"same_pod", "pod-a", 0, 1, apihealth.Healthy},
		{"two_pods", "pod-b", 0, 2, apihealth.Open},
		{"legacy", "pod-b", -1, 0, apihealth.Healthy},
	} {
		t.Run(row.name, func(t *testing.T) {
			h, clock, health := r1ContactHarness(t)
			server := httptest.NewServer(h.handler)
			t.Cleanup(server.Close)
			contract := ContactReportingContract() + row.contractOffset
			a := r1ReadyHTTP(t, h, server, "LEGION-208", claim.RoleArchitect, "pod-a", contract)
			b := r1ReadyHTTP(t, h, server, "LEGION-209", claim.RoleArchitect, row.secondPod, contract)
			for _, worker := range []liveClaim{a, b} {
				if got := r1OwedHTTP(server, worker, false); got.status != http.StatusOK {
					t.Fatalf("owed = %+v", got)
				}
			}
			clock.Advance(90 * time.Second)
			got := health.Reconcile(clock.Now())
			if got.ReporterPods != row.pods || got.State != row.state {
				t.Fatalf("evidence = %+v", got)
			}
		})
	}
	t.Run("application_refusal_is_contact", func(t *testing.T) {
		h, clock, health := r1ContactHarness(t)
		serveOwedOver(h, nil, record.NewStore())
		server := httptest.NewServer(h.handler)
		t.Cleanup(server.Close)
		worker := r1ReadyHTTP(t, h, server, "LEGION-208", claim.RoleImplementer, "pod-a", DaemonAPIVersion())
		clock.Advance(90 * time.Second)
		if got := r1OwedHTTP(server, worker, true); got.status != http.StatusInternalServerError {
			t.Fatalf("owed refusal = %+v", got)
		}
		if got := health.Reconcile(clock.Now()); got.ReporterPods != 1 || got.State != apihealth.Healthy {
			t.Fatalf("refusal supplied no contact: %+v", got)
		}
	})
	t.Run("health_is_not_worker_contact", func(t *testing.T) {
		h, clock, health := r1ContactHarness(t)
		server := httptest.NewServer(h.handler)
		t.Cleanup(server.Close)
		a := r1ReadyHTTP(t, h, server, "LEGION-208", claim.RoleArchitect, "pod-a", DaemonAPIVersion())
		b := r1ReadyHTTP(t, h, server, "LEGION-209", claim.RoleArchitect, "pod-b", DaemonAPIVersion())
		r1OwedHTTP(server, a, false)
		r1OwedHTTP(server, b, false)
		clock.Advance(90 * time.Second)
		response, err := server.Client().Get(server.URL + "/healthz")
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if got := health.Reconcile(clock.Now()); got.State != apihealth.Open {
			t.Fatalf("health cleared worker silence: %+v", got)
		}
	})
	t.Run("boot_token_recovers_without_qualifying_a_start", func(t *testing.T) {
		h, clock, health := r1ContactHarness(t)
		server := httptest.NewServer(h.handler)
		t.Cleanup(server.Close)
		a := r1ReadyHTTP(t, h, server, "LEGION-208", claim.RoleArchitect, "pod-a", DaemonAPIVersion())
		b := r1ReadyHTTP(t, h, server, "LEGION-209", claim.RoleArchitect, "pod-b", DaemonAPIVersion())
		r1OwedHTTP(server, a, false)
		r1OwedHTTP(server, b, false)
		clock.Advance(90 * time.Second)
		if health.Reconcile(clock.Now()).State != apihealth.Open {
			t.Fatal("no shared episode")
		}
		_, boot := h.launch("LEGION-210", claim.RoleArchitect)
		got := r1Post(server.Client(), h.ctx, server.URL+"/legion/v1/claims/register", claim.RegisterRequest{
			BootToken: boot, SessionID: "boot-contact", OmpSessionFile: "/sessions/boot.jsonl", AgentID: "boot-contact", PluginContract: DaemonAPIVersion(),
		}, "")
		if got.status != http.StatusOK {
			t.Fatalf("register = %+v", got)
		}
		if got := health.Reconcile(clock.Now()); got.State != apihealth.Healthy || got.ReporterPods != 2 {
			t.Fatalf("boot evidence = %+v", got)
		}
	})
}

func TestR1HTTPLeaseRenewal(t *testing.T) {
	for _, row := range []struct {
		name  string
		lease bool
		valid bool
	}{
		{"false", false, true}, {"marked", true, true}, {"wrong_session", true, false}, {"wrong_secret", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			h, clock, _ := r1ContactHarness(t)
			server := httptest.NewServer(h.handler)
			t.Cleanup(server.Close)
			worker := r1ReadyHTTP(t, h, server, "LEGION-208", claim.RoleArchitect, "", DaemonAPIVersion())
			clock.Advance(59 * time.Minute)
			if row.name == "wrong_session" {
				worker.session += "-old"
			}
			if row.name == "wrong_secret" {
				worker.secret += "-old"
			}
			got := r1OwedHTTP(server, worker, row.lease)
			if row.valid && got.status != http.StatusOK || !row.valid && got.status != http.StatusForbidden {
				t.Fatalf("owed = %+v", got)
			}
			clock.Advance(time.Minute)
			if row.valid && row.lease {
				if len(h.runtime.CallsOf("Suspend")) != 0 {
					t.Fatal("a current marked read did not renew")
				}
				clock.Advance(59 * time.Minute)
			}
			if len(h.runtime.CallsOf("Suspend")) != 1 {
				t.Fatal("the isolated lease did not stop its process at its original or renewed bound")
			}
		})
	}
}

type r1ContactStore struct {
	supervise.Store
	refuse, unreadable bool
	writes, reads      int
}

func (s *r1ContactStore) PutClaim(ctx context.Context, c supervise.Claim) error {
	s.writes++
	if s.refuse {
		return &pgconn.PgError{Code: "23514", Message: "contact fixture check refusal"}
	}
	return s.Store.PutClaim(ctx, c)
}
func (s *r1ContactStore) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	s.reads++
	if s.unreadable {
		return supervise.Claim{}, false, errors.New("contact fixture read unavailable")
	}
	return s.Store.ReadClaim(ctx, token)
}

func TestR1HTTPContactDoesNotRepairOrTrustAnOldSnapshot(t *testing.T) {
	for _, rotated := range []bool{false, true} {
		name := "pending_repair"
		if rotated {
			name = "stale_authenticated_hash"
		}
		t.Run(name, func(t *testing.T) {
			h, clock, health := r1ContactHarness(t)
			wrapped := &r1ContactStore{Store: h.supervisor.deps.Store}
			h.supervisor.deps.Store = wrapped
			server := httptest.NewServer(h.handler)
			t.Cleanup(server.Close)
			worker := r1ReadyHTTP(t, h, server, "LEGION-208", claim.RoleArchitect, "pod-a", DaemonAPIVersion())
			m := machineOf(t, worker)
			wrapped.refuse = true
			wrapped.unreadable = rotated
			if rotated {
				if err := m.Handle(h.ctx, supervise.RequestRegister{Claim: worker.token, Generation: m.Claim().Generation, Session: worker.session,
					SessionFile: "/sessions/rotated.jsonl", CapabilityHash: capabilityHash("rotated"), PluginContract: DaemonAPIVersion()}); err == nil {
					t.Fatal("rotation did not leave a refused write")
				}
			} else {
				wrapped.refuse = false
				wrapped.Store = r1OwedClaimStore{Store: wrapped.Store}
				if err := m.Handle(h.ctx, supervise.RequestReady{Claim: worker.token, Generation: m.Claim().Generation, Session: worker.session}); err == nil {
					t.Fatal("ready did not leave a repair")
				}
			}
			writes, reads := wrapped.writes, wrapped.reads
			clock.Fake.Advance(20 * time.Second)
			got := r1OwedHTTP(server, worker, true)
			if got.status != http.StatusOK {
				t.Fatalf("owed = %+v", got)
			}
			if wrapped.writes != writes || wrapped.reads != reads {
				t.Fatal("HTTP contact repaired or rebuilt the claim")
			}
			observed := health.Reconcile(clock.Now())
			if rotated && observed.ReporterPods != 0 {
				t.Fatalf("old authenticated snapshot qualified a reporter: %+v", observed)
			}
			if !rotated && observed.ReporterPods != 1 {
				t.Fatalf("current contact was not observed: %+v", observed)
			}
		})
	}
}

type r1OwedClaimStore struct{ supervise.Store }

func (s r1OwedClaimStore) PutClaim(context.Context, supervise.Claim) error {
	return errors.New("contact fixture write unavailable")
}

func TestR1HTTPInvalidIdentityCannotRecover(t *testing.T) {
	for _, row := range []string{"session", "generation", "retired", "failed_owed_exception"} {
		t.Run(row, func(t *testing.T) {
			h, clock, health := r1ContactHarness(t)
			server := httptest.NewServer(h.handler)
			t.Cleanup(server.Close)
			a := r1ReadyHTTP(t, h, server, "LEGION-208", claim.RoleArchitect, "pod-a", DaemonAPIVersion())
			b := r1ReadyHTTP(t, h, server, "LEGION-209", claim.RoleArchitect, "pod-b", DaemonAPIVersion())
			r1OwedHTTP(server, a, false)
			r1OwedHTTP(server, b, false)
			token, _ := h.launch("LEGION-210", claim.RoleArchitect)
			if row == "retired" || row == "failed_owed_exception" {
				c := h.stored(token)
				c.State, c.Session, c.Locator, c.CapabilityHash = supervise.StateRetired, "stopped-session", nil, nil
				if row == "failed_owed_exception" {
					c.State = supervise.StateFailed
				}
				if err := h.store.PutClaim(h.ctx, c); err != nil {
					t.Fatal(err)
				}
				h.supervisor.restart(t, token)
			}
			clock.Advance(90 * time.Second)
			if health.Reconcile(clock.Now()).State != apihealth.Open {
				t.Fatal("no confirmed episode")
			}
			var answer r1HTTPAnswer
			switch row {
			case "session":
				a.session += "-old"
				answer = r1OwedHTTP(server, a, true)
			case "generation":
				c := a.claimNow(t)
				answer = r1Post(server.Client(), h.ctx, server.URL+"/legion/v1/claims/ready", claim.ReadyRequest{
					ClaimToken: a.token, SessionID: a.session, Secret: a.secret, Generation: c.Generation + 1,
				}, "")
			default:
				answer = r1Post(server.Client(), h.ctx, server.URL+"/legion/v1/claims/owed", map[string]any{
					"claimToken": token, "sessionId": "stopped-session", "secret": "not-an-authenticated-secret", "lease": true,
				}, "")
			}
			// A retired or failed claim answers its recorded session that nothing is owed without a
			// secret (claimOwed); that answer must still count as no contact.
			if row == "retired" || row == "failed_owed_exception" {
				if answer.status != http.StatusOK || r1Decode[OwedResponse](t, answer).Owes {
					t.Fatalf("%s exception = %+v", row, answer)
				}
			} else if answer.status < 400 {
				t.Fatalf("invalid identity was accepted: %+v", answer)
			}
			if got := health.Reconcile(clock.Now()); got.State != apihealth.Open || got.ReporterPods != 2 {
				t.Fatalf("invalid or unauthenticated traffic changed health: %+v", got)
			}
		})
	}
}

func TestR1OperatorControllerHasNoReporter(t *testing.T) {
	h := newControllerHarness(t, false)
	health := apihealth.New(stillClock{}.Now())
	h.supervisor.deps.ContactHealth = health
	h.supervisor.deps.ContactReportingContract = ContactReportingContract()
	h.serve(false)
	server := httptest.NewServer(h.handler)
	t.Cleanup(server.Close)
	registration := r1Post(server.Client(), h.ctx, server.URL+"/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: h.mintedSecret(), SessionID: "operator-contact", OmpSessionFile: "/sessions/operator.jsonl", AgentID: "operator-contact", PluginContract: DaemonAPIVersion(),
	}, "")
	if registration.status != http.StatusOK {
		t.Fatalf("register = %+v", registration)
	}
	answer := r1Decode[ControllerRegisterResponse](t, registration)
	granted := r1Post(server.Client(), h.ctx, server.URL+"/legion/v1/grants", GrantRequest{SessionID: "operator-contact", Secret: answer.Secret}, "")
	if granted.status != http.StatusOK {
		t.Fatalf("grant = %+v", granted)
	}
	if _, supervised := h.supervisor.Machine(claim.ControllerToken(testProject)); supervised {
		t.Fatal("operator controller gained a supervised claim")
	}
	if got := health.Reconcile(stillClock{}.Now().Add(90 * time.Second)); got.ReporterPods != 0 || got.State != apihealth.Healthy {
		t.Fatalf("operator controller supplied reporter evidence: %+v", got)
	}
}

func TestR1HTTPGrantContactDoesNotRenew(t *testing.T) {
	h, clock, health := r1ContactHarness(t)
	server := httptest.NewServer(h.handler)
	t.Cleanup(server.Close)
	worker := r1ReadyHTTP(t, h, server, "LEGION-208", claim.RoleArchitect, "pod-a", DaemonAPIVersion())
	clock.Advance(59 * time.Minute)
	granted := r1Post(server.Client(), h.ctx, server.URL+"/legion/v1/grants", GrantRequest{
		SessionID: worker.session, Secret: worker.secret, Tree: worker.tree, Issue: worker.issue,
	}, "")
	if granted.status != http.StatusOK {
		t.Fatalf("grant = %+v", granted)
	}
	if got := health.Reconcile(clock.Now()); got.ReporterPods != 1 || got.State != apihealth.Healthy {
		t.Fatalf("grant supplied no contact: %+v", got)
	}
	clock.Advance(time.Minute)
	if len(h.runtime.CallsOf("Suspend")) != 1 {
		t.Fatal("a grant renewed the contact lease")
	}
}

func TestR1HTTPRecoveryWindowSnapshot(t *testing.T) {
	h, clock, _ := r1ContactHarness(t)
	server := httptest.NewServer(h.handler)
	t.Cleanup(server.Close)
	a := r1ReadyHTTP(t, h, server, "LEGION-208", claim.RoleArchitect, "pod-a", DaemonAPIVersion())
	b := r1ReadyHTTP(t, h, server, "LEGION-209", claim.RoleArchitect, "pod-b", DaemonAPIVersion())
	r1OwedHTTP(server, a, false)
	r1OwedHTTP(server, b, false)
	token, boot := h.launch("LEGION-210", claim.RoleArchitect)
	registered := r1Post(server.Client(), h.ctx, server.URL+"/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: boot, SessionID: "starting-contact", OmpSessionFile: "/sessions/starting.jsonl", AgentID: "starting-contact", PluginContract: DaemonAPIVersion(),
	}, "")
	if registered.status != http.StatusOK {
		t.Fatalf("register = %+v", registered)
	}
	identity := r1Decode[claim.RegisterResponse](t, registered)
	machine, known := h.supervisor.Machine(token)
	if !known {
		t.Fatal("no starting machine")
	}
	origin := clock.Now()
	clock.Advance(55 * time.Minute)
	if recovered := r1OwedHTTP(server, a, false); recovered.status != http.StatusOK {
		t.Fatalf("reporter recovery = %+v", recovered)
	}
	readRow := func() string {
		var row string
		if err := h.store.Pool().QueryRow(h.ctx, `select to_jsonb(c)::text from claims c where token = $1`, string(token)).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	before, row, calls := asJSON(t, machine.Claim()), readRow(), len(h.runtime.Calls())
	snapshot := machine.ContactWindows()
	if snapshot.Registration.Credit != 55*time.Minute || !snapshot.Registration.Due.Equal(origin.Add(118*time.Minute)) {
		t.Fatalf("other-machine recovery was absent from the starting window: %+v", snapshot)
	}
	if !snapshot.Registration.ArmedFor.Equal(origin.Add(63 * time.Minute)) {
		t.Fatal("the snapshot rearmed the original registration timer")
	}
	if asJSON(t, machine.Claim()) != before || readRow() != row || len(h.runtime.Calls()) != calls {
		t.Fatal("the window snapshot changed the SQL claim, machine claim or runtime")
	}
	ready := r1Post(server.Client(), h.ctx, server.URL+"/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "starting-contact", Secret: identity.Secret, Generation: identity.Generation,
	}, "")
	if ready.status != http.StatusNoContent {
		t.Fatalf("ready = %+v", ready)
	}
	if ended := machine.ContactWindows(); ended.Registration.Sequence != 0 || ended.Lease.Sequence == 0 {
		t.Fatalf("ready left the wrong windows: %+v", ended)
	}
}
