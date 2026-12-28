// cmd/cipherd/converted_lifecycle_test.go
// Rows against the REAL compiled broker once its own boot has converted: who the App-operations
// route admits after the conversion, and what one grant of a converted GitHub profile does from
// its release to its revocation, in the audit trail and in the decision record. Each drives the
// binary over HTTP against the rig's Postgres, its own proxy and a GitHub stand-in; nothing here
// calls into the broker's packages.
package main

import (
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// lifecycleAccount is the account BROKER_API_ACCOUNTS lists as the dispatch caller. It is the
	// Cedar Workload the converted app-operation permit names, so it is the one account the route
	// decides on its binding profile rather than refusing at its own list.
	lifecycleAccount = "system:serviceaccount:example-ns:lifecycle-dispatch"
	// lifecycleOutsider is an account of the same cluster and audience that BROKER_API_ACCOUNTS
	// does not list: its token verifies and its holder is refused all the same.
	lifecycleOutsider = "system:serviceaccount:example-ns:lifecycle-outsider"
	// lifecycleHost is the GitHub API host this deployment reads, which the binding block decides
	// requests of.
	lifecycleHost = "api.lifecycle.test"
	lifecycleApp  = "123456"
)

// lifecycleProfile is an installations-form profile of the converted credential: its grant holds
// one slot per installation, which is the form a per-request decision covers.
const lifecycleProfile = `{"name": "AIRLOCK_APP_READ", "source": "AIRLOCK_APP",
	"github": {"accounts": ["` + decisionAccount + `"], "permissions": {"contents": "read", "metadata": "read"}}}`

// lifecycleAppSecret is the stored App this stack converts. Its owner tag is ada, the person the
// owner table names, because a converted use permit follows the tags and not the table: with the
// service rereadAppSecret tags it with, ada's own request is denied no-policy-permits. Its
// requesters tag names ada and the rig's own service, so the owner's session and the rig's pod
// each hold a grant of it, which is what the second read below needs.
func lifecycleAppSecret(t *testing.T, value string) string {
	t.Helper()
	quoted, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return `{"name": "` + testSecretsPrefix + `airlock-app",
		 "tags": {"owner": "` + ada + `", "tier": "agent", "` + policy.TagRequesters + `": "` + ada + ` ` + rereadService + `",
		  "` + policy.TagType + `": "` + policy.TypeGitHubApp + `", "` + policy.TagGitHubOwners + `": "` + decisionAccount + `",
		  "` + policy.TagProxy + `": "` + rereadKind + `"},
		 "value": ` + string(quoted) + `}`
}

// lifecycleRepository is the repository each read below names. The rig's kind allows GET under
// /v1/ alone, and such a path carries no owner and repository for the binder to read, so the
// caller names it in the header the proxy reads and removes (Cipher-Repository).
const lifecycleRepository = decisionAccount + "/widgets"

// namedCall is cacheCall with that header on it, and answers the proxy's answer and its body.
func namedCall(t *testing.T, g proxied, host, path string) (*http.Response, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+host+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+g.placeholder)
	request.Header.Set("Cipher-Repository", lifecycleRepository)
	answer, err := g.client.Do(request)
	if err != nil {
		t.Fatalf("GET %s through the airlock's proxy: %v", path, err)
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("read the answer to GET %s: %v", path, err)
	}
	return answer, string(body)
}

// lifecycleAppValue is a github-app value whose key this test holds, so the GitHub stand-in can
// verify the App JSON Web Token the broker signs for an App operation. policytest's own fixture
// value keeps its key to itself, and GET /app is answered only against the App's public key.
func lifecycleAppValue(t *testing.T) (value string, public *rsa.PublicKey) {
	t.Helper()
	key, pemText := githubtest.Key(t)
	raw, err := json.Marshal(map[string]string{"app_id": lifecycleApp, "private_key": pemText})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), &key.PublicKey
}

// lifecycleToken is a cluster token of account for this rig's audience, which is the rig's own and
// not the one accountToken mints for.
func lifecycleToken(t *testing.T, r *airlockRereadRig, account string) string {
	t.Helper()
	claims := r.api.issuer.Claims(account, rereadPodAudience)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	return r.api.issuer.Mint(t, r.api.key, claims)
}

// decision is one recorded row, told apart by what it holds: github_request_decisions carries no
// grant id, so principal, profile, path and the repositories the request named are what name the
// call a row is of.
type decision struct {
	principal, profile, path string
	repositories             []string
}

// decisionRows is every recorded decision of one route, oldest first and, within one batch, by
// path: every row a batch commits carries the database's now() as its at, so two rows written
// within the same second are not ordered by at alone.
func decisionRows(t *testing.T, r *airlockRereadRig, route string) []decision {
	t.Helper()
	rows, err := r.db.Query(testwait.Context(t),
		`select principal, profile, coalesce(path,''), coalesce(repositories,'{}') from github_request_decisions where route=$1 order by at, path`, route)
	if err != nil {
		t.Fatalf("read the recorded %s decisions: %v", route, err)
	}
	defer rows.Close()
	var all []decision
	for rows.Next() {
		var d decision
		if err := rows.Scan(&d.principal, &d.profile, &d.path, &d.repositories); err != nil {
			t.Fatalf("read a recorded %s decision: %v", route, err)
		}
		all = append(all, d)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the recorded %s decisions: %v", route, err)
	}
	return all
}

// awaitDecisions waits until this broker has recorded want rows on route and answers them. The
// writer commits a batch each second (requests' requestDecisionBatch), so a read taken straight
// after a call can miss a row that is on its way.
func awaitDecisions(t *testing.T, r *airlockRereadRig, route string, want int) []decision {
	t.Helper()
	var all []decision
	testwait.Until(t, fmt.Sprintf("the writer to commit %d %s decisions", want, route), func() (string, bool) {
		all = decisionRows(t, r, route)
		return fmt.Sprintf("%d recorded: %v", len(all), all), len(all) >= want
	})
	return all
}

// auditKinds is the kinds of audit row this broker wrote for one grant, with the actor of each, in
// the order they were written. Reading them by grant id is what keeps another grant's rows from
// standing in for these.
func auditKinds(t *testing.T, r *airlockRereadRig, grantID string) [][2]string {
	t.Helper()
	rows, err := r.db.Query(testwait.Context(t),
		`select kind, actor from audit where grant_id=$1 order by id`, grantID)
	if err != nil {
		t.Fatalf("read the audit rows of grant %s: %v", grantID, err)
	}
	defer rows.Close()
	var all [][2]string
	for rows.Next() {
		var kind, actor string
		if err := rows.Scan(&kind, &actor); err != nil {
			t.Fatalf("read an audit row of grant %s: %v", grantID, err)
		}
		all = append(all, [2]string{kind, actor})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the audit rows of grant %s: %v", grantID, err)
	}
	return all
}

// held reports whether rows holds one of kind, and what its actor was.
func held(rows [][2]string, kind string) (actor string, found bool) {
	for _, row := range rows {
		if row[0] == kind {
			return row[1], true
		}
	}
	return "", false
}

// startConvertedLifecycle is the compiled broker on a deployment that stores one GitHub App
// credential, serves an installations-form profile of it, lists one API account and binds that
// account's App operations, with an owner table for the conversion. Its first load converts, which
// the caller waits for: every row below is about what the broker does once the rows decide.
func startConvertedLifecycle(t *testing.T, appKey *rsa.PublicKey, appValue string, upstream *proxyrulestest.Service) (*airlockRereadRig, *proxyrulestest.Service) {
	t.Helper()
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(github.Close)
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{decisionAccount: 7},
		// Bare names, for the reason github_request_decision_test.go gives: the stand composes
		// owner/name, so a full name would be read as a repository outside the installation.
		Repositories: map[string][]string{decisionAccount: {"widgets"}},
		AppKey:       appKey,
	}).Answer)

	r := startAirlockRereadWith(t, airlockRereadExtras{
		secrets: []string{lifecycleAppSecret(t, appValue)},
		env: []string{
			"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + github.URL(),
			"BROKER_AIRLOCK_TEST_GITHUB_API_HOST=" + lifecycleHost,
			"BROKER_API_ACCOUNTS=" + dispatchCaller + "=" + lifecycleAccount,
			// The owner signs in for a launcher credential through the device grant, which this
			// setting is what serves (POST /v1/oauth/device_authorization).
			"BROKER_MACHINE_LOGIN_URL=" + testMachineLoginURL,
			"BROKER_GITHUB_APP_OPERATIONS=" + dispatchCaller + "=AIRLOCK_APP:" + lifecycleApp,
			gateOwnerTableEnv(t, map[string]string{"AIRLOCK_APP": ada}),
		},
		upstream: upstream,
		apps:     []string{"AIRLOCK_APP"},
	}, []string{lifecycleHost}, lifecycleProfile)

	// Until the conversion commits, the profile is the tags' to serve and no row decides it, so
	// every refusal below could be the old rules' rather than the converted policy's.
	r.broker.AwaitRecord(t, policy.PolicyConversionMessage, nil)
	return r, github
}

// TestTheConvertedAppOperationsRouteAdmitsOnlyItsListedAccount: after the conversion, POST
// /v1/github/app-operations refuses an account BROKER_API_ACCOUNTS does not list, 403
// ACCOUNT_NOT_LISTED, where the route looks its caller up and before it reaches a binding — so the
// refusal signs nothing and records nothing. The listed account, whose binding the conversion
// moved, gets GitHub's own answer and exactly one allowed decision row naming it.
//
// The listed half is what makes the refusal mean something, and it is also what proves the
// refusal recorded nothing: rows are queued in order, so once the listed caller's row is
// committed an earlier one would be there too, and the whole table is read then. A read taken
// straight after the refusal would pass whatever the broker did, since the writer commits a batch
// only each second.
//
// A person's own credential is not driven here. This rig trusts one Kubernetes issuer
// (airlock_reread_test.go:131-132, BROKER_K8S_OIDC_ISSUER and BROKER_K8S_OIDC_AUDIENCE) and sets
// no BROKER_GOOGLE_OIDC_ISSUER or BROKER_GOOGLE_OIDC_AUDIENCE, which is what the route reads a
// person's Google identity token through; and startAirlockRereadWith makes its issuer after the
// caller's env is fixed, so extras.env cannot name it. internal/cipher/api's own row covers the
// person's token against the same route.
func TestTheConvertedAppOperationsRouteAdmitsOnlyItsListedAccount(t *testing.T) {
	t.Parallel()
	appValue, appKey := lifecycleAppValue(t)
	r, github := startConvertedLifecycle(t, appKey, appValue, nil)
	plain := newPlainBroker(r.broker.Addr)
	// The answer is read as bytes, not as JSON: the stand answers GET /app 200 with no body at
	// all (proxyrulestest's github.go, case "app"), and the route carries that through, so a
	// helper that decoded every answer would fail on the admitted call.
	ask := func(account string) (int, string) {
		t.Helper()
		body, err := json.Marshal(wire.AppOperationRequest{Operation: wire.AppOperationGetApp})
		if err != nil {
			t.Fatal(err)
		}
		status, answer := plain.send(t, plain.plain, brokerCall{
			method: http.MethodPost, path: "/v1/github/app-operations", contentType: "application/json",
			body: string(body), bearer: lifecycleToken(t, r, account), shown: string(body) + " (as <account-token>)",
		})
		return status, string(answer)
	}

	sent := len(github.Requests())
	if before := decisionRows(t, r, "app-operation"); len(before) != 0 {
		t.Fatalf("this broker had already recorded %d App-operation decisions before its first call: %v", len(before), before)
	}
	status, answered := ask(lifecycleOutsider)
	if status != http.StatusForbidden || !strings.Contains(answered, `"ACCOUNT_NOT_LISTED"`) {
		t.Fatalf("an App operation as %s = %d %s; want 403 ACCOUNT_NOT_LISTED, which is the broker's list refusing and not the policy", lifecycleOutsider, status, answered)
	}
	if reached := len(github.Requests()) - sent; reached != 0 {
		t.Fatalf("the refused operation reached the GitHub stand-in %d times; want none: a caller the list refuses signs nothing", reached)
	}
	status, answered = ask(lifecycleAccount)
	if status != http.StatusOK {
		t.Fatalf("an App operation as the listed %s = %d %s; want GitHub's own 200 through the binding the conversion moved", lifecycleAccount, status, answered)
	}
	if reached := len(github.Requests()) - sent; reached == 0 {
		t.Fatal("the admitted operation reached the GitHub stand-in not at all; want the App's own GET /app")
	}
	recorded := awaitDecisions(t, r, "app-operation", 1)
	if len(recorded) != 1 || recorded[0].principal != lifecycleAccount {
		t.Fatalf("the App operations recorded %v; want one row, the admitted one, naming %s as its principal: the refused call must have recorded none", recorded, lifecycleAccount)
	}
}

// TestAConvertedGrantIsReadThenEndedWithAMatchingTrail: one grant of a converted GitHub profile
// held by the credential's own owner, from its release to its revocation, through the compiled
// broker. The owner signs in for a launcher credential, enrols a session under it, reads through
// the broker's own proxy with the stand-in behind it seeing a minted token, then revokes the
// grant through the broker's own route, after which the same read is refused and the stand-in
// sees nothing.
//
// The audit rows are read by that grant's id and name the session. The decision rows cannot be:
// that table carries no grant id and names a person by their login (ghrequest.Record.Principal), so
// the two are told apart by path, and the refused read is shown
// to have recorded nothing by making a later allowed read under a second grant and waiting for
// its row — rows are queued in order, so once the later one is committed an earlier one would be
// there too.
//
// Both grants are ada's, from two sessions of one machine login, and both are taken before the
// revoke. The rig's pod is a listed requester of this credential but not its owner, so its own
// request waits for ada to approve it rather than being granted at once, and a pending request
// holds no grant to read with.
func TestAConvertedGrantIsReadThenEndedWithAMatchingTrail(t *testing.T) {
	t.Parallel()
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{lifecycleHost}})
	if err != nil {
		t.Fatalf("start the service the proxy forwards to: %v", err)
	}
	t.Cleanup(upstream.Close)
	appValue, appKey := lifecycleAppValue(t)
	r, _ := startConvertedLifecycle(t, appKey, appValue, upstream)

	login := lifecycleOwnerLogin(t, r)
	owner := *r
	owner.pod = lifecycleOwnerSession(t, r, login, "owner-session-1")
	g := githubGrant(&owner, "AIRLOCK_APP_READ", decisionAccount)

	// The second grant, taken while the first is still live: a revoked grant's session asking
	// again would be a different test. It must be a grant of its own, since a second read under
	// the first grant would be refused for the revocation rather than carried.
	next := *r
	next.pod = lifecycleOwnerSession(t, r, login, "owner-session-2")
	second := githubGrant(&next, "AIRLOCK_APP_READ", decisionAccount)
	if second.grantID == g.grantID {
		t.Fatalf("%s's second session was given grant %s again; want a grant of its own, or the read below would prove nothing", ada, g.grantID)
	}
	sent := len(upstream.Requests())
	answer, body := namedCall(t, g, lifecycleHost, "/v1/read")
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/read under %s's converted grant = %d %q; want the service's 200", ada, answer.StatusCode, body)
	}
	carried := upstream.Requests()[sent:]
	if len(carried) != 1 {
		t.Fatalf("the read reached the service %d times; want once", len(carried))
	}
	if token := carried[0].Header.Get("Authorization"); token == "" || token == "Bearer "+g.placeholder {
		t.Fatalf("the service was sent Authorization %q; want the installation token the broker minted, not the placeholder", token)
	}

	if status, revoked := owner.api.signed(owner.pod, "/v1/grants/"+g.grantID+"/revoke", nil); status != http.StatusOK {
		t.Fatalf("%s's revoke of grant %s = %d %s; want 200", ada, g.grantID, status, revoked)
	}
	sent = len(upstream.Requests())
	refused, refusedBody := namedCall(t, g, lifecycleHost, "/v1/read-again")
	if refused.StatusCode != http.StatusProxyAuthRequired || refused.Header.Get("Cipher-Proxy-Code") != "GRANT_NOT_LIVE" || refused.Header.Get("Cipher-Proxy-Forwarded") != "false" {
		t.Fatalf("GET /v1/read-again after the revoke = %d, Cipher-Proxy-Code %q, Cipher-Proxy-Forwarded %q (%q); want the proxy's own 407 GRANT_NOT_LIVE",
			refused.StatusCode, refused.Header.Get("Cipher-Proxy-Code"), refused.Header.Get("Cipher-Proxy-Forwarded"), refusedBody)
	}
	if reached := len(upstream.Requests()) - sent; reached != 0 {
		t.Fatalf("the refused read reached the service %d times; want none", reached)
	}

	// The later allowed read, under the second session's own live grant, whose row is what says
	// the refused read's row is not merely late.
	if later, _ := namedCall(t, second, lifecycleHost, "/v1/read-later"); later.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/read-later under a second live grant = %d; want 200, so its row orders the one before it", later.StatusCode)
	}
	recorded := awaitDecisions(t, r, "proxy", 2)
	want := []decision{
		{principal: ada, profile: "AIRLOCK_APP_READ", path: "/v1/read", repositories: []string{lifecycleRepository}},
		{principal: ada, profile: "AIRLOCK_APP_READ", path: "/v1/read-later", repositories: []string{lifecycleRepository}},
	}
	if !reflect.DeepEqual(recorded, want) {
		t.Fatalf("the proxy recorded %v; want %v: the two allowed reads and nothing for the refused one", recorded, want)
	}

	// The grant itself, by its id: an automatically granted request writes request.created with
	// the request's id and no grant id (requests' machine_state.go, createRequest), and
	// request.granted is the row an approval writes. So the grant's holder and its request are read
	// from the grants table, the creation from audit by that request, and the release and the
	// revocation from audit by the grant.
	var holderOf, requestOf string
	if err := r.db.QueryRow(testwait.Context(t),
		`select enrollment_id::text, request_id::text from grants where id=$1`, g.grantID).Scan(&holderOf, &requestOf); err != nil {
		t.Fatalf("read the holder and the request of grant %s: %v", g.grantID, err)
	}
	if holderOf != owner.pod.enrollmentID {
		t.Fatalf("grant %s hangs off enrolment %s; want %s, %s's own session", g.grantID, holderOf, owner.pod.enrollmentID, ada)
	}
	var created []string
	rows, err := r.db.Query(testwait.Context(t), `select actor from audit where kind='request.created' and request_id=$1`, requestOf)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var actor string
		if err := rows.Scan(&actor); err != nil {
			t.Fatal(err)
		}
		created = append(created, actor)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(created, []string{"session:" + owner.pod.enrollmentID}) {
		t.Fatalf("request %s of grant %s has request.created rows naming %v; want one, naming %s's own session", requestOf, g.grantID, created, ada)
	}

	trail := auditKinds(t, r, g.grantID)
	holder := "session:" + owner.pod.enrollmentID
	for _, want := range []struct{ kind, actor string }{
		{"grant.used", holder},
		{"grant.revoked", holder},
	} {
		actor, found := held(trail, want.kind)
		if !found {
			t.Fatalf("grant %s has no %s audit row; its trail is %v", g.grantID, want.kind, trail)
		}
		if actor != want.actor {
			t.Fatalf("the %s row of grant %s names actor %q; want %q, the owner's own session", want.kind, g.grantID, actor, want.actor)
		}
	}
	t.Logf("grant %s: %v", g.grantID, trail)
}

// lifecycleOwnerLogin signs ada, the person the owner table names as this credential's
// administrator, in to the broker for a launcher credential. Every step is a deployed route: the
// device authorization, and the lookup and approval the listed API account relays. No CLI is
// involved.
func lifecycleOwnerLogin(t *testing.T, r *airlockRereadRig) launcher {
	t.Helper()
	return machineLoginFor(t, newPlainBroker(r.broker.Addr), "http://"+r.broker.Addr, ada, "owner-box",
		lifecycleToken(t, r, lifecycleAccount))
}

// lifecycleOwnerSession enrols one of ada's sessions under that login, through POST
// /v1/enrollments with a launcher proof. The session's key is this test's own, as
// machineLoginFor's is. One login enrols several, each with a name and a key of its own, which is
// how the holder of one grant is told from the holder of another.
func lifecycleOwnerSession(t *testing.T, r *airlockRereadRig, login launcher, name string) pod {
	t.Helper()
	base := "http://" + r.broker.Addr
	key := proofKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := proof.SignLauncher(login.key, login.credentialID, http.MethodPost, base+"/v1/enrollments", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, answer := r.api.post("/v1/enrollments", map[string]string{"Proof": signed}, map[string]any{
		"kind": "session", "runtime_id": name, "operator": ada,
		"thumbprint": thumbprint, "session_id": name,
	})
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	r.api.decode(answer, &enrolled)
	if status != http.StatusCreated || enrolled.EnrollmentID == "" {
		t.Fatalf("%s's session %s enrolment = %d %s; want 201 with an enrollment id", ada, name, status, answer)
	}
	return pod{runtimeID: name, key: key, enrollmentID: enrolled.EnrollmentID}
}
