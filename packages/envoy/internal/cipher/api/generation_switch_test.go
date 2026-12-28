package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// holdNext has the server's process hold the next profile generation prepared: file over store,
// under the configuration its policy has with change made to it. It answers what activates that
// generation, as another process does.
func (ts *testServer) holdNext(t *testing.T, file string, store *memory.Store, change func(*policy.Configuration)) (activate func()) {
	t.Helper()
	current := ts.deps.Policy
	loader := policytest.Loader(store)
	loader.Configuration = *current.Get().Configuration()
	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, current, file))
	if change != nil {
		change(&loader.Configuration)
	}
	candidate, err := policy.NewCandidateOn(t.Context(), policytest.Bind(loader, ts.Store), nil)
	if err != nil {
		t.Fatalf("load the next generation: %v", err)
	}
	current.HoldCandidate(t.Context(), candidate, nil)
	return func() {
		t.Helper()
		if err := policytest.ActivateGeneration(t.Context(), loader, ts.Store, nil); err != nil {
			t.Fatalf("activate the next generation: %v", err)
		}
	}
}

// TestTheApprovalPageFollowsTheLivePolicysSignIn: a broker that has the approval page serves its
// routes while the live policy signs people in, answers each of them 404 once the process switches
// to one that does not, as a broker started into it does, and serves them again after the next
// switch back.
func TestTheApprovalPageFollowsTheLivePolicysSignIn(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	served := func(when string, want bool) {
		t.Helper()
		for _, path := range []string{"/approve/not-a-record", "/signin/status"} {
			status, body := ts.req(t, http.MethodGet, path, nil, nil)
			if (status != http.StatusNotFound) != want {
				t.Errorf("GET %s %s = %d %s; want the page's route served=%t", path, when, status, body, want)
			}
		}
	}
	served("before any switch", true)
	for _, on := range []bool{false, true} {
		activate := ts.holdNext(t, policytest.ProfilesFile(), ts.Secrets, func(c *policy.Configuration) { c.SignInOff = !on })
		activate()
		if err := ts.deps.Policy.FollowHead(t.Context()); err != nil {
			t.Fatalf("switch to the policy with sign-in on=%t: %v", on, err)
		}
		served(fmt.Sprintf("after a switch to a policy with sign-in on=%t", on), on)
	}
}

// TestTheApprovalPageFollowsAnActivationThisProcessHasNotMet: the first request of a page's route
// after an activation is answered by the new policy, though nothing has switched the process yet: the
// page opens where that policy turns sign-in on, and is a 404 where it turns sign-in off.
//
// Control: read the live set in handle and not the set at the head, and the first request after each
// activation is answered as before it.
func TestTheApprovalPageFollowsAnActivationThisProcessHasNotMet(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	for _, on := range []bool{false, true} {
		ts.holdNext(t, policytest.ProfilesFile(), ts.Secrets, func(c *policy.Configuration) { c.SignInOff = !on })()
		status, body := ts.req(t, http.MethodGet, "/approve/not-a-record", nil, nil)
		if (status != http.StatusNotFound) != on {
			t.Errorf("the page after a policy with sign-in on=%t activated = %d %s; want it served=%t", on, status, body, on)
		}
	}
}

// TestAContainerIsWrittenToTheCommittedPolicysStore: the next generation is served from another
// secret store. The first container written after it activates is made there, with no beat and no
// other operation to have switched the process first, and is served from it; the store before it
// gets nothing; and GET /v1/settings names the new store.
func TestAContainerIsWrittenToTheCommittedPolicysStore(t *testing.T) {
	t.Parallel()
	kinds, err := policy.ParseContainerKinds("BROKER_PERSON_CONTAINERS", containerKindsSetting)
	if err != nil {
		t.Fatal(err)
	}
	file := `{"profiles": [], "kinds": ` + containerKinds + `, "namespaces": ["legion"]}`
	next := memory.New(policytest.Secret("WORKER_TOKEN", policy.OwnerShared, policy.TierAgent, "worker-next"))
	ts := newProfiledTestServer(t, file, func(d *api.Deps) {
		first := d.Policy.Get().Head.ProfileGeneration
		old := memory.NewWriter(d.Machine.Secrets.(*memory.Store), policytest.Prefix)
		d.PersonContainers = api.PersonContainers{Domain: "example.com", Kinds: kinds}
		d.StoreOf = func(set *policy.Set) api.StoreSettings {
			if set.Head.ProfileGeneration == first {
				return api.StoreSettings{Name: "old-store", Prefix: policytest.Prefix, Writer: old}
			}
			return api.StoreSettings{Name: "next-store", Prefix: policytest.Prefix, Writer: memory.NewWriter(next, policytest.Prefix)}
		}
	})
	credID, key := ts.mintLauncherCredential(t, testApprover, "example-host-devbox-a")
	ts.holdNext(t, file, next, nil)()

	status, body := ts.launcher(t, key, credID, http.MethodPut, "/v1/operator/containers/githubtoken.sami", map[string]string{"value": "token-one"})
	if status != http.StatusOK {
		t.Fatalf("the store after the activation = %d %s, want 200", status, body)
	}
	if got := decode[wireContainer](t, body); !got.Created || !got.Served {
		t.Errorf("the store answered %+v, want githubtoken.sami created and served", got)
	}
	if stored, ok := next.Get(policytest.ID("githubtoken.sami")); !ok || stored.Value != "token-one" {
		t.Errorf("the new policy's store holds %+v, %t; want token-one", stored, ok)
	}
	if stored, ok := ts.Secrets.Get(policytest.ID("githubtoken.sami")); ok {
		t.Errorf("the old policy's store holds %+v; want nothing", stored)
	}
	if _, settings := ts.req(t, http.MethodGet, "/v1/settings", nil, nil); decode[wireSettings](t, settings).Store != "next-store" {
		t.Errorf("GET /v1/settings = %s; want the store next-store", settings)
	}
}

// overtakenBody is a request's body at whose first read an activation lands: its route has checked
// the caller by then, and has written nothing.
type overtakenBody struct {
	io.Reader
	once     sync.Once
	activate func()
}

func (b *overtakenBody) Read(p []byte) (int, error) {
	b.once.Do(b.activate)
	return b.Reader.Read(p)
}

// switchLogins has the server read its service logins off a policy that lists serving, and hold the
// next generation beside it, which lists next. It answers what activates that one, as another process
// does, and fails nothing itself, since a request it runs in may be served off the test's goroutine.
func (ts *testServer) switchLogins(t *testing.T, serving, next map[string]policy.ServiceLogin) (activate func()) {
	t.Helper()
	after := func(current *policy.Current, logins map[string]policy.ServiceLogin) policy.Loader {
		loader := policytest.Loader(ts.Secrets)
		loader.Attribution.ServiceLogins = logins
		loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, current, policytest.ProfilesFile()))
		return loader
	}
	current := policytest.Bound(t, after(ts.deps.Policy, serving), ts.Store, nil)
	second := after(current, next)
	candidate, err := policy.NewCandidateOn(t.Context(), policytest.Bind(second, ts.Store), nil)
	if err != nil {
		t.Fatalf("load the next generation: %v", err)
	}
	current.HoldCandidate(t.Context(), candidate, nil)
	ts.deps.Enroll.Live, ts.deps.Enroll.ServiceLogins = current, nil
	return func() {
		if err := policytest.ActivateGeneration(t.Context(), second, ts.Store, nil); err != nil {
			t.Errorf("activate the next generation: %v", err)
		}
	}
}

// registrationRoutes are the routes on which a registrar registers a pod's or an actor's session, each with
// the table it writes and a body it accepts.
var registrationRoutes = []struct {
	name, path, rows string
	body             func(*testing.T, *pilotRig) map[string]any
}{
	{"a pod", "/v1/oauth/exchange/pod-sessions", `select pod_uid from oauth_pod_sessions`, func(t *testing.T, r *pilotRig) map[string]any {
		return map[string]any{"pod_token": r.rolesPodToken(t, "pod-uid-overtaken"), "session": "implementer-g1"}
	}},
	{"an actor", "/v1/oauth/exchange/actor-bindings", `select session from oauth_actor_bindings`, func(t *testing.T, r *pilotRig) map[string]any {
		return r.binding(t, testPilot.Person)
	}},
}

// TestARegistrationAnActivationOvertakesIsCheckedUnderTheNewPolicy: a generation activates once a
// pod's or an actor's registration has had its registrar checked, and before it writes. The registrar
// is checked again under the new policy: one it still logs in registers, and one it logs in no more
// is refused as a registrar that calls after the activation is, and nothing is written.
//
// Control: testdata/mutants/api-overtaken-registrar-is-not-checked-again.patch has the registration
// written under the new policy with no second look at its registrar, and the dropped one registers.
func TestARegistrationAnActivationOvertakesIsCheckedUnderTheNewPolicy(t *testing.T) {
	t.Parallel()
	listed := map[string]policy.ServiceLogin{daemonAccount: {Service: "legion-daemon"}}
	for _, route := range registrationRoutes {
		for _, next := range []struct {
			name   string
			logins map[string]policy.ServiceLogin
			status int
			code   string
			rows   int
		}{
			{"still logs its registrar in", listed, http.StatusOK, "", 1},
			{"logs its registrar in no more", map[string]policy.ServiceLogin{otherDaemonAccount: {Service: "legion-daemon"}}, http.StatusForbidden, "ACCOUNT_NOT_LISTED", 0},
		} {
			t.Run(route.name+", under a policy that "+next.name, func(t *testing.T) {
				t.Parallel()
				r := newPilotRig(t)
				body, err := json.Marshal(route.body(t, r))
				if err != nil {
					t.Fatal(err)
				}
				sent := &overtakenBody{Reader: bytes.NewReader(body), activate: r.switchLogins(t, listed, next.logins)}
				generation := r.deps.Enroll.Live.Get().Head.ProfileGeneration
				request := httptest.NewRequest(http.MethodPost, route.path, sent)
				request.Header.Set("Authorization", r.registrar["Authorization"])
				w := httptest.NewRecorder()
				r.handler.ServeHTTP(w, request)
				if served := r.deps.Enroll.Live.Get().Head.ProfileGeneration; served != generation+1 {
					t.Fatalf("the broker serves generation %d after the registration; want %d, the one that activated during it", served, generation+1)
				}
				if code := decode[wireError](t, w.Body.Bytes()).Code; w.Code != next.status || code != next.code {
					t.Errorf("the registration = %d %s; want %d %s", w.Code, w.Body, next.status, next.code)
				}
				if rows := r.column(t, route.rows); len(rows) != next.rows {
					t.Errorf("the registration left the rows %v; want %d", rows, next.rows)
				}
			})
		}
	}
}

// TestARegistrationItsCallerLeavesIsNoFailure: a pod's or an actor's registration waits for the policy's
// head, which an activation holds, and its caller hangs up. That says nothing of the broker: the answer
// is counted cancelled and not failed, and nothing is written.
//
// Control: testdata/mutants/api-registration-left-counts-as-failed.patch answers it as a failure.
func TestARegistrationItsCallerLeavesIsNoFailure(t *testing.T) {
	t.Parallel()
	listed := map[string]policy.ServiceLogin{daemonAccount: {Service: "legion-daemon"}}
	for _, route := range registrationRoutes {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			r := newPilotRig(t)
			body, err := json.Marshal(route.body(t, r))
			if err != nil {
				t.Fatal(err)
			}
			// A registration asks for the head only where a policy checked its registrar.
			r.switchLogins(t, listed, listed)
			activation, err := r.Store.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = activation.Rollback(context.Background()) }()
			if _, err := activation.Exec(t.Context(), `select from policy_head where singleton for update nowait`); err != nil {
				t.Fatalf("hold the policy's head: %v", err)
			}
			ctx, hangUp := context.WithCancel(t.Context())
			defer hangUp()
			request := httptest.NewRequest(http.MethodPost, route.path, bytes.NewReader(body)).WithContext(ctx)
			request.Header.Set("Authorization", r.registrar["Authorization"])
			w, answered := httptest.NewRecorder(), make(chan int, 1)
			go func() {
				r.handler.ServeHTTP(w, request)
				answered <- w.Code
			}()
			holder := int32(activation.Conn().PgConn().PID())
			testwait.UntilBeforeAnswer(t, "the registration to wait for the policy's head", "the registration", answered, func() (int, bool) {
				var waiting int
				if err := r.Store.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where $1 = any(pg_blocking_pids(pid))`, holder).Scan(&waiting); err != nil {
					t.Fatalf("read who waits for the policy's head: %v", err)
				}
				return waiting, waiting > 0
			})
			hangUp()
			testwait.Receive(t, "the end of the registration", answered)
			if got := r.outcomesCounted(t, answer.CallerService); got["cancelled"] != "1" || got["failed"] != "" {
				t.Errorf("the registration its caller left was counted %v; want one cancelled and none failed", got)
			}
			if rows := r.column(t, route.rows); len(rows) != 0 {
				t.Errorf("the registration its caller left wrote %v; want nothing", rows)
			}
		})
	}
}

// TestARegistrarCheckedAgainIsRecordedAsTheNewPolicyNamesIt: an activation gives a registrar's account
// another service once a registration of it was checked. The registration is checked again and then
// refused, and the refusal's record names the registrar by the service it has now.
//
// Control: testdata/mutants/api-registrar-checked-again-recorded-as-before.patch leaves the first name.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestARegistrarCheckedAgainIsRecordedAsTheNewPolicyNamesIt(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts := newTestServer(t)
	const session, heldPod = "implementer-g1", "pod-uid-of-the-holder"
	ts.admits(t, "the other registrar's registration for "+session, ts.accountToken(t, otherDaemonAccount, "", time.Hour),
		ts.rolesPodToken(t, heldPod), heldPod, session)
	body, err := json.Marshal(map[string]any{"pod_token": ts.rolesPodToken(t, "pod-uid-overtaken"), "session": session})
	if err != nil {
		t.Fatal(err)
	}
	activate := ts.switchLogins(t, map[string]policy.ServiceLogin{daemonAccount: {Service: "legion-daemon"}},
		map[string]policy.ServiceLogin{daemonAccount: {Service: "example-session"}})
	request := httptest.NewRequest(http.MethodPost, "/v1/oauth/exchange/pod-sessions", &overtakenBody{Reader: bytes.NewReader(body), activate: activate})
	request.Header.Set("Authorization", "Bearer "+ts.accountToken(t, daemonAccount, "", time.Hour))
	w := httptest.NewRecorder()
	ts.handler.ServeHTTP(w, request)
	if code := decode[wireError](t, w.Body.Bytes()).Code; w.Code != http.StatusConflict || code != "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR" {
		t.Fatalf("the registration for a name another registrar holds = %d %s; want 409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR", w.Code, w.Body)
	}
	records := refusalRecords(capture, w.Header().Get(answer.Header))
	if len(records) != 1 {
		t.Fatalf("the refused registration wrote %d refusal records, want 1", len(records))
	}
	if want := "example-session@legion-system/legion-daemon-test"; records[0]["caller"] != want {
		t.Errorf("the refusal's record names the caller %v; want %s, as the new policy does", records[0]["caller"], want)
	}
}
