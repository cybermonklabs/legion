package api_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

type wirePersonAccess struct {
	Person              string `json:"person"`
	MachineLogins       int    `json:"machine_logins"`
	SignIns             int    `json:"signins"`
	ExchangeEntries     int    `json:"exchange_entries"`
	PodOperatorMappings int    `json:"pod_operator_mappings"`
}

const personAccessBob = "bob@example.com"

func requireBrokerDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal(storetest.DatabaseURLEnv + " is unset: these tests drive the broker on Postgres")
	}
}

func personAccessEntries(t *testing.T) *exchange.Set {
	t.Helper()
	pods, err := kubernetes.New(kubernetes.Config{
		Accounts: []kubernetes.AccountEntry{
			{Account: "system:serviceaccount:example-ns:example-ada-worker", Project: ciphertest.ExchangeProject, Person: signInAda},
			{Account: "system:serviceaccount:example-ns:example-ada-daemon", Project: ciphertest.ExchangeProject, Person: "ADA@example.com", Session: "example-ada-daemon"},
			{Account: "system:serviceaccount:example-ns:example-grace-worker", Project: ciphertest.ExchangeProject, Person: signInGrace},
			{Account: "system:serviceaccount:example-ns:example-service"},
		},
		Reads: []kubernetes.ReadEntry{{Account: "system:serviceaccount:example-ns:example-reader", Service: "example-reader", Session: "example-reader"}},
	})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	const repository, results = "example-org/example-repo", ".github/workflows/ci-results.yaml"
	workflows, err := github.New(github.Config{
		Workflows: []github.WorkflowEntry{{
			Repository: repository, Workflow: ".github/workflows/release.yaml", Ref: "refs/heads/main",
			Project: ciphertest.ExchangeProject, Person: "Ada@Example.com",
		}},
		Results: []github.ResultEntry{
			{Repository: repository, Workflow: results, WorkflowRef: "refs/heads/main", RefPattern: "refs/heads/*", Project: ciphertest.ExchangeProject, Person: signInGrace},
			{Repository: repository, Workflow: results, WorkflowRef: "refs/heads/main", RefPattern: "refs/tags/*", Project: ciphertest.ExchangeProject, Person: signInAda},
		},
	})
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	fleets, err := google.New(google.Config{Machines: []google.GoogleEntry{
		{Account: signInFleetOne, Service: signInCredentialFleet, Project: ciphertest.ExchangeProject, Person: signInAda},
		{Account: signInFleetTwo, Service: "example-pool"},
	}})
	if err != nil {
		t.Fatalf("google.New: %v", err)
	}
	registry, err := identity.NewRegistry([]identity.Provider{pods, workflows, fleets}, nil)
	if err != nil {
		t.Fatalf("identity.NewRegistry: %v", err)
	}
	return registry.Policy()
}

func (ts *testServer) personAccess(t *testing.T, person string) wirePersonAccess {
	t.Helper()
	status, body := ts.ui(t, http.MethodGet, "/v1/person-access?person="+url.QueryEscape(person), nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/person-access?person=%q = %d: %s", person, status, body)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("GET /v1/person-access?person=%q answered %s, which is no JSON object: %v", person, body, err)
	}
	if got, want := slices.Sorted(maps.Keys(fields)), []string{"exchange_entries", "machine_logins", "person", "pod_operator_mappings", "signins"}; !slices.Equal(got, want) {
		t.Fatalf("GET /v1/person-access?person=%q answered the fields %v, want %v: an absent count reads as 0 to Dispatch, which then forgets the person's token", person, got, want)
	}
	return decode[wirePersonAccess](t, body)
}

func TestPersonAccessCountsLiveCredentials(t *testing.T) {
	t.Parallel()
	requireBrokerDatabase(t)
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Enroll.Policy = personAccessEntries(t)
		d.APIAccounts[inCluster(listenerAccount)] = ciphertest.Caller(t, listenerCaller)
		d.LauncherLimits = &api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Millisecond, Burst: 100},
			PerLogin:   ratelimit.Limit{Every: time.Millisecond, Burst: 100},
		}
	})

	ts.mintLauncherCredential(t, signInAda, "example-host-live")
	expiredBusy, expiredBusyKey := ts.mintLauncherCredential(t, signInAda, "example-host-expired-busy")
	ts.enrolledBox(t, expiredBusyKey, expiredBusy, "box-expired-busy-"+t.Name())
	expiredIdle, _ := ts.mintLauncherCredential(t, signInAda, "example-host-expired-idle")
	ts.expireLauncherCredential(t, expiredBusy)
	ts.expireLauncherCredential(t, expiredIdle)
	retired, retiredKey := ts.mintLauncherCredential(t, signInAda, "example-host-retired")
	ts.enrolledBox(t, retiredKey, retired, "box-retired-"+t.Name())
	if status, body := ts.launcher(t, retiredKey, retired, http.MethodPost, "/v1/operator/machines/"+retired+"/retire", nil); status != http.StatusNoContent {
		t.Fatalf("retire ada's login %s = %d %s, want 204", retired, status, body)
	}
	revoked, _ := ts.mintLauncherCredential(t, signInAda, "example-host-revoked")
	if status, body := ts.ui(t, http.MethodPost, "/v1/launcher-credentials/"+revoked+"/revoke-by-approver", map[string]any{"approver": signInAda}); status != http.StatusOK {
		t.Fatalf("revoke ada's login %s = %d %s, want 200", revoked, status, body)
	}
	ts.mintOutstandingServiceCredential(t, signInAda)
	ts.signInCredential(t, signInAda, adaBoxOne, signInFleetOne)

	adaBoxThree := strings.Repeat("D", len(adaBoxOne))
	for _, box := range []string{adaBoxOne, adaBoxTwo, adaBoxThree} {
		ts.signIn(t, signInAda, box, signInFleetOne)
	}
	for _, row := range ts.personSignIns(t, signInAda) {
		if row.Thumbprint != adaBoxThree {
			continue
		}
		if status, body := ts.ui(t, http.MethodPost, "/v1/person-signins/"+row.SignInID+"/revoke", map[string]any{"person": signInAda}); status != http.StatusOK {
			t.Fatalf("revoke ada's sign-in on her third box = %d %s, want 200", status, body)
		}
	}

	ts.mintLauncherCredential(t, signInGrace, "example-host-grace")
	ts.signIn(t, signInGrace, graceBox, signInFleetOne)

	for _, c := range []struct {
		asked string
		want  wirePersonAccess
	}{
		{signInAda, wirePersonAccess{Person: signInAda, MachineLogins: 3, SignIns: 2, ExchangeEntries: 5}},
		{" ADA@Example.com\t", wirePersonAccess{Person: signInAda, MachineLogins: 3, SignIns: 2, ExchangeEntries: 5}},
		{signInGrace, wirePersonAccess{Person: signInGrace, MachineLogins: 1, SignIns: 1, ExchangeEntries: 2}},
		{personAccessBob, wirePersonAccess{Person: personAccessBob}},
	} {
		if got := ts.personAccess(t, c.asked); got != c.want {
			t.Errorf("GET /v1/person-access?person=%q = %+v, want %+v", c.asked, got, c.want)
		} else {
			t.Logf("GET /v1/person-access?person=%q = %+v, as wanted", c.asked, got)
		}
	}

	for _, path := range []string{"/v1/person-access", "/v1/person-access?person=", "/v1/person-access?person=" + url.QueryEscape(" \t ")} {
		status, body := ts.ui(t, http.MethodGet, path, nil)
		if status != http.StatusBadRequest || decode[wireError](t, body).Code != "PERSON_REQUIRED" {
			t.Errorf("GET %s = %d %s, want 400 PERSON_REQUIRED", path, status, body)
		}
	}

	listener := ts.accountToken(t, listenerAccount, "", time.Hour)
	status, body := ts.req(t, http.MethodGet, "/v1/person-access?person="+url.QueryEscape(signInAda), map[string]string{"Authorization": "Bearer " + listener}, nil)
	if status != http.StatusForbidden || decode[wireError](t, body).Code != "ACCOUNT_LACKS_POWER" {
		t.Errorf("GET /v1/person-access as the listener = %d %s, want 403 ACCOUNT_LACKS_POWER: what a person holds is Dispatch's to ask", status, body)
	}
}

const (
	personAccessBobBatch = "system:serviceaccount:people:bob-batch"
	personAccessGracePod = "system:serviceaccount:people:grace"
)

func TestPersonAccessCountsEachPodAccountMappedToThePerson(t *testing.T) {
	t.Parallel()
	requireBrokerDatabase(t)
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Enroll.ServiceLogins[projectsPodAccount] = enroll.ServiceLogin{Service: projectsPodService}
		d.Enroll.ServiceLogins[personAccessBobBatch] = enroll.ServiceLogin{Service: "person-bob-batch"}
		d.Enroll.ServiceLogins[personAccessGracePod] = enroll.ServiceLogin{Service: "person-grace"}
		d.Enroll.PodOperators = map[string]string{
			projectsPodAccount:   projectsPodPerson,
			personAccessBobBatch: projectsPodPerson,
			personAccessGracePod: signInGrace,
		}
	})
	before := ts.personAccess(t, projectsPodPerson)
	pod := logInBobsPod(t, ts, "pod-uid-bob-access-1")
	live := ts.personAccess(t, projectsPodPerson)
	ts.expireLauncherCredential(t, pod.login)
	lapsed := ts.personAccess(t, projectsPodPerson)
	logInBobsPod(t, ts, "pod-uid-bob-access-2")

	for _, c := range []struct {
		what      string
		got, want wirePersonAccess
	}{
		{"bob, no pod of his accounts logged in", before, wirePersonAccess{Person: projectsPodPerson, PodOperatorMappings: 2}},
		{"bob, his pod's login live", live, wirePersonAccess{Person: projectsPodPerson, MachineLogins: 1, PodOperatorMappings: 2}},
		{"bob, his pod's login lapsed", lapsed, wirePersonAccess{Person: projectsPodPerson, PodOperatorMappings: 2}},
		{"grace, whom one account maps", ts.personAccess(t, signInGrace), wirePersonAccess{Person: signInGrace, PodOperatorMappings: 1}},
		{"ada, whom no account maps", ts.personAccess(t, signInAda), wirePersonAccess{Person: signInAda}},
	} {
		if c.got != c.want {
			t.Errorf("GET /v1/person-access for %s = %+v, want %+v", c.what, c.got, c.want)
		} else {
			t.Logf("GET /v1/person-access for %s = %+v, as wanted", c.what, c.got)
		}
	}
}

func TestPersonAccessCountsActorAccessAfterPilotSettingsChange(t *testing.T) {
	t.Parallel()
	requireBrokerDatabase(t)
	r := newPilotRig(t)
	if status, body := r.register(t, testPilot.Person); status != http.StatusOK {
		t.Fatalf("register the pilot's binding = %d %s, want 200", status, body)
	}
	binding, err := r.sessions.ActorBindingForSession(t.Context(), testPilot.Session)
	if err != nil {
		t.Fatalf("read the registered binding: %v", err)
	}

	pilot := testPilot
	pilot.Person, pilot.Project = personAccessBob, "OTHER"
	matching := personAccessPilotReplica(t, r, pilot)
	pilot.Owner = "another-owner"
	mismatched := personAccessPilotReplica(t, r, pilot)
	check := func(ts *testServer, state string, count int) {
		t.Helper()
		want := wirePersonAccess{Person: testPilot.Person, ExchangeEntries: count}
		if got := ts.personAccess(t, testPilot.Person); got != want {
			t.Errorf("person access %s = %+v, want %+v", state, got, want)
		}
	}
	check(matching, "with a binding that can still issue for the old person", 1)
	check(mismatched, "with no issued token and an owner that no longer matches", 0)

	now := time.Now()
	googleToken := r.google.Mint(t, r.googleKey, map[string]any{
		"iss": r.google.URL(), "sub": testPilot.Subject, "aud": ciphertest.GoogleMachineAudience,
		"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(30 * time.Minute).Unix(),
		"email": testPilot.Account, "email_verified": true,
	})
	trade, token := matching.tradeForm(t, r.key, url.Values{
		"grant_type": {cipherclient.GrantTypeTokenExchange}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {googleToken}, oauth.FormSubjectTokenType: {oauthwire.SubjectTokenTypeGoogle},
		oauthwire.FormSession: {binding.Session},
	})
	if trade.status != http.StatusOK || token == "" {
		t.Fatalf("exchange with the binding's original owner = %+v, want 200 with a token", trade)
	}
	renew := "/v1/oauth/exchange/actor-bindings/" + binding.ID + "/renew"
	if status, body := matching.req(t, http.MethodPost, renew, map[string]string{
		"DPoP": signedDPoPProof(t, r.key, matching.URL+renew),
	}, nil); status != http.StatusOK || decode[ciphertest.TokenResponse](t, body).AccessToken == "" {
		t.Fatalf("renew with the binding's original owner = %d %s, want 200 with a token", status, body)
	}
	if status, body := mismatched.req(t, http.MethodPost, renew, map[string]string{
		"DPoP": signedDPoPProof(t, r.key, mismatched.URL+renew),
	}, nil); status != http.StatusBadRequest || decode[map[string]any](t, body)["error"] != "invalid_grant" {
		t.Fatalf("renew after changing the owner = %d %s, want 400 invalid_grant", status, body)
	}
	if answer := mismatched.introspectToken(t, token); !answer.Active || answer.Person != testPilot.Person {
		t.Fatalf("the issued token after changing the owner = %+v, want active for %s", answer, testPilot.Person)
	}
	check(mismatched, "with a live token but an owner that no longer matches", 1)

	// The original registrar can still end the binding on the broker that registered it.
	if status, body := r.req(t, http.MethodPost, "/v1/oauth/exchange/actor-bindings/end", r.registrar, map[string]any{
		"session": binding.Session, "actor_uid": binding.ActorUID, "binding_generation": binding.Generation,
	}); status != http.StatusNoContent {
		t.Fatalf("end the binding = %d %s, want 204", status, body)
	}
	if answer := mismatched.introspectToken(t, token); answer.Active {
		t.Fatalf("the issued token after ending the binding = %+v, want inactive", answer)
	}
	check(mismatched, "after ending the binding", 0)
}

func personAccessPilotReplica(t *testing.T, r *pilotRig, pilot exchange.ActorPilot) *testServer {
	t.Helper()
	policy, err := exchange.NewSet([]exchange.Listing{{
		Where: "BROKER_ACTOR_PILOT", Principal: pilot.Principal(), Session: exchange.FixedSessions(pilot.Session),
		Person: pilot.Person, Project: pilot.Project, Service: "actor-pilot",
	}})
	if err != nil {
		t.Fatalf("build the replica's exchange policy: %v", err)
	}
	deps := r.deps
	deps.Enroll = &enroll.Service{Store: r.Store, Policy: policy}
	provider := ciphertest.NewOAuthProvider(t, r.Store, r.podIssuer, ciphertest.WithGoogleIssuer(r.google), ciphertest.WithActorPilot(pilot))
	logins := *deps.MachineLogin
	logins.OAuth = provider
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	deps.PublicURL = srv.URL
	deps.OAuth, deps.MachineLogin, deps.DeviceLogin, deps.TokenHooks = provider, &logins, logins.LoginDevice, logins.TokenHooks()
	api.Register(mux, deps)
	return &testServer{URL: srv.URL, Store: r.Store, uiToken: r.uiToken}
}

func (ts *testServer) expireLauncherCredential(t *testing.T, id string) {
	t.Helper()
	if _, err := ts.Store.Pool.Exec(t.Context(), `update launcher_credentials set expires_at = now() - interval '1 minute' where id = $1`, id); err != nil {
		t.Fatalf("expire launcher credential %s: %v", id, err)
	}
}
