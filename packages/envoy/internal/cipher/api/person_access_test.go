// person_access_test.go drives GET /v1/person-access, the route Dispatch's server asks at a
// sign-out and in its membership pass whether a person has access at the broker that outlives
// their browser, on the same real broker api_test.go mounts.
package api_test

import (
	"encoding/json"
	"maps"
	"net/http"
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
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

// wirePersonAccess is GET /v1/person-access's answer, its fields spelled as Dispatch's broker
// client reads them.
type wirePersonAccess struct {
	Person              string `json:"person"`
	MachineLogins       int    `json:"machine_logins"`
	SignIns             int    `json:"signins"`
	ExchangeEntries     int    `json:"exchange_entries"`
	PodOperatorMappings int    `json:"pod_operator_mappings"`
}

// personAccessBob is a person who holds nothing at the broker: no machine login, no sign-in, no
// exchange entry and no account BROKER_POD_OPERATORS maps to him.
const personAccessBob = "bob@example.com"

// requireBrokerDatabase fails t when BROKER_TEST_DATABASE_URL is unset, where storetest.Open would
// skip it: a run of these tests with no server is a failure, never a pass with nothing run.
func requireBrokerDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal(storetest.DatabaseURLEnv + " is unset: these tests drive the broker on Postgres")
	}
}

// personAccessEntries is the exchange configuration the route counts in, every identity provider's
// listed identities as cmd/cipherd composes them. Five entries name ada: two pod accounts, one
// spelling her in capitals; a workflow, spelling her otherwise; a Google machine; and the second
// result entry of a workflow whose first result entry names grace, so that one listed identity
// names two people. Grace is named twice, by a pod account and by that first result entry. An
// account entry acting as its account, a read entry and a Google entry naming its service alone
// name nobody.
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

// personAccess reads GET /v1/person-access?person=<person> as Dispatch's server, and fails t on
// anything but a 200 whose body is exactly the five fields Dispatch reads.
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

// TestPersonAccessCountsLiveCredentials: the route counts what a person has at the broker that
// outlives their browser. For ada that is her live machine login, her expired login whose box
// still renews, her retired login whose box still renews, her two sign-ins not revoked, and the
// five exchange entries that name her, however each spells her. It leaves out her revoked login,
// her expired login with no live session, the service's login she approved, the credential her
// sign-in holds (a sign-in, not a machine login), her revoked sign-in, and every credential and
// entry of anyone else. Asked in capitals with space around, it answers the same counts for her
// address as Dispatch spells it. Grace's own are counted for her alone, bob holds nothing, a
// request naming no person is 400 PERSON_REQUIRED, and a listed caller without Dispatch's power
// is refused it.
func TestPersonAccessCountsLiveCredentials(t *testing.T) {
	t.Parallel()
	requireBrokerDatabase(t)
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Enroll.Policy = personAccessEntries(t)
		d.APIAccounts[inCluster(listenerAccount)] = ciphertest.Caller(t, listenerCaller)
		// Six machine logins come from one address and five from ada: the default buckets would
		// refuse the sixth, which is not what this test reads.
		d.LauncherLimits = &api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Millisecond, Burst: 100},
			PerLogin:   ratelimit.Limit{Every: time.Millisecond, Burst: 100},
		}
	})

	// Counted: her live machine login.
	ts.mintLauncherCredential(t, signInAda, "example-host-live")
	// Counted: a login past its expiry whose box still renews.
	expiredBusy, expiredBusyKey := ts.mintLauncherCredential(t, signInAda, "example-host-expired-busy")
	ts.enrolledBox(t, expiredBusyKey, expiredBusy, "box-expired-busy-"+t.Name())
	// Not counted: a login past its expiry with no session.
	expiredIdle, _ := ts.mintLauncherCredential(t, signInAda, "example-host-expired-idle")
	ts.expireLauncherCredential(t, expiredBusy)
	ts.expireLauncherCredential(t, expiredIdle)
	// Counted: a login its machine retired after logging in again, whose box still renews.
	retired, retiredKey := ts.mintLauncherCredential(t, signInAda, "example-host-retired")
	ts.enrolledBox(t, retiredKey, retired, "box-retired-"+t.Name())
	if status, body := ts.launcher(t, retiredKey, retired, http.MethodPost, "/v1/operator/machines/"+retired+"/retire", nil); status != http.StatusNoContent {
		t.Fatalf("retire ada's login %s = %d %s, want 204", retired, status, body)
	}
	// Not counted: a revoked login.
	revoked, _ := ts.mintLauncherCredential(t, signInAda, "example-host-revoked")
	if status, body := ts.ui(t, http.MethodPost, "/v1/launcher-credentials/"+revoked+"/revoke-by-approver", map[string]any{"approver": signInAda}); status != http.StatusOK {
		t.Fatalf("revoke ada's login %s = %d %s, want 200", revoked, status, body)
	}
	// Not counted: a service's login she approved, and the credential her sign-in on box one holds.
	ts.mintOutstandingServiceCredential(t, signInAda)
	ts.signInCredential(t, signInAda, adaBoxOne, signInFleetOne)

	// Counted: her sign-ins on boxes one and two. Not counted: her sign-in on a third box, revoked.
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

	// Grace's own: one machine login and one sign-in, none of them ada's.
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

// The accounts BROKER_POD_OPERATORS maps in TestPersonAccessCountsEachPodAccountMappedToThePerson,
// besides projectsPodAccount (bob's, whose pod logs in): a second account of bob's, no pod of
// which logs in, and one of grace's.
const (
	personAccessBobBatch = "system:serviceaccount:people:bob-batch"
	personAccessGracePod = "system:serviceaccount:people:grace"
)

// TestPersonAccessCountsEachPodAccountMappedToThePerson: the route counts each account that
// BROKER_POD_OPERATORS maps to the person (pod_operator_mappings), whether or not a pod of it holds
// a live login, since a pod of such an account logs in as the person at any time with its own
// token, with no step of theirs. Bob's two accounts count 2 before any pod of them logs in, 2 while
// his pod's login is live (which machine_logins counts as well), and 2 once that login has lapsed,
// after which a second pod of the account logs in as him. Grace, whom one account maps, counts 1,
// and ada, whom no account maps, counts 0.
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
	// A second pod of the account logs in as bob, with no step of his.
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

// expireLauncherCredential moves launcher credential id's expiry into the past, as a week passing
// does: its sessions renew on, and it is live while one of them is.
func (ts *testServer) expireLauncherCredential(t *testing.T, id string) {
	t.Helper()
	if _, err := ts.Store.Pool.Exec(t.Context(), `update launcher_credentials set expires_at = now() - interval '1 minute' where id = $1`, id); err != nil {
		t.Fatalf("expire launcher credential %s: %v", id, err)
	}
}
