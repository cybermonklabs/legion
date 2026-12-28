// cmd/cipherd/unconverted_boot_test.go
// The REAL compiled broker started on a database that the release before this one served: at the
// profile generation it served, and again at the routine raise a deployment makes next, with a file
// that does not opt in. The boot hands the deployment's old settings to the two rules that decide
// while a store is unconverted (appops.Legacy, requests.Machine.GitHubAppFieldRequesters and
// GitHubAppFieldSecrets), and only a run of the binary shows the boot hands them over. The
// internal/cipher/e2e rig wires itself and cannot see a line missing from main.go.
package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// unconvertedApp is the App the deployment binds dispatch's operations to and lets the
	// github_app field hand over; unconvertedOther is one it does neither for. Both are shared, so
	// no owner rule serves the field and BROKER_GITHUB_APP_FIELD_REQUESTERS alone names who may ask.
	unconvertedApp   = "UNCONVERTED_APP"
	unconvertedOther = "UNCONVERTED_OTHER"

	// unconvertedAccount is the account BROKER_API_ACCOUNTS lists as dispatch, which
	// BROKER_GITHUB_APP_REPOSITORIES scopes to acme/widgets.
	unconvertedAccount = "system:serviceaccount:example-ns:unconverted-dispatch"

	// unconvertedGeneration is the generation of the release before this one, which the first broker
	// starts at unraised.
	unconvertedGeneration int64 = 4
)

// unconvertedBootSecrets is the memory store of the two Apps, each holding value, whose key the
// GitHub stand verifies the App's own token against.
func unconvertedBootSecrets(t *testing.T, value string) string {
	t.Helper()
	quoted, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	entry := func(stored string) string {
		return `{"name": "` + testSecretsPrefix + stored + `", "tags": {"owner": "` + policy.OwnerShared + `", "tier": "agent", "` +
			policy.TagType + `": "` + policy.TypeGitHubApp + `", "` + policy.TagGitHubOwners + `": "` + bootAppAccount + `"}, "value": ` + string(quoted) + `}`
	}
	path := filepath.Join(t.TempDir(), "memory-secrets.json")
	writeWhole(t, path, `{"secrets": [`+entry("unconverted-app")+`, `+entry("unconverted-other")+`]}`)
	return path
}

// unconvertedBootProfiles serves each App through one GitHub profile of its own that the rig's
// service may hold, at generation, with no policy_store statement: the file the release before
// this one served, and what a routine edit leaves of it.
func unconvertedBootProfiles(t *testing.T, generation int64) string {
	t.Helper()
	profile := func(source string) string {
		return `{"name": "` + source + `_READ", "source": "` + source + `", "requesters": ["` + rereadService + `"], ` +
			`"github": {"accounts": ["` + bootAppAccount + `"], "permissions": {"metadata": "read"}}}`
	}
	return atGeneration(t, policytest.ProfilesFile(profile(unconvertedApp), profile(unconvertedOther)), generation)
}

// unconvertedBootEnv is the deployment at unconvertedGeneration: the two Apps, dispatch bound to
// unconvertedApp and scoped to acme/widgets, and the field's two settings naming unconvertedApp and
// the rig's service. It sets none of the conversion's own settings.
func unconvertedBootEnv(t *testing.T, databaseURL, githubBase, issuerURL, appValue string) []string {
	t.Helper()
	return []string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + unconvertedBootSecrets(t, appValue),
		"BROKER_PROFILES_FILE=" + profilesFile(t, unconvertedBootProfiles(t, unconvertedGeneration)),
		"BROKER_K8S_OIDC_ISSUER=" + issuerURL,
		"BROKER_K8S_OIDC_AUDIENCE=" + rereadPodAudience,
		"BROKER_SERVICE_LOGINS=" + rereadService + "=" + rereadLoginAccount,
		"BROKER_SERVICES=" + rereadService + "=" + rereadPodAccount,
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + githubBase,
		"BROKER_API_ACCOUNTS=" + dispatchCaller + "=" + unconvertedAccount,
		"BROKER_GITHUB_APP_OPERATIONS=" + dispatchCaller + "=" + unconvertedApp + ":" + lifecycleApp,
		"BROKER_GITHUB_APP_REPOSITORIES=" + unconvertedAccount + "=" + bootAppAccount + "/widgets",
		"BROKER_GITHUB_APP_FIELD_SECRETS=" + unconvertedApp,
		"BROKER_GITHUB_APP_FIELD_REQUESTERS=" + rereadService,
	}
}

// bootMainDeployment is the head the release before this one left on the broker's database, and
// the probe and settings that release's digest of a later revision is computed from.
type bootMainDeployment struct {
	head  policyrev.Head
	probe policyrev.Head
	cfg   config.Config
}

// commitMainHeadOf commits to databaseURL the head the earlier release leaves for env's deployment
// (policytest.CommitMainHead). Its probe is the revision a broker of env that reads no policy store
// commits on a database of its own (seedUnconverted), so the listing, the profiles file and the
// configuration are the ones config.Load gives the broker under test.
func commitMainHeadOf(t *testing.T, env []string, databaseURL string) bootMainDeployment {
	t.Helper()
	ctx := testwait.Context(t)
	probeURL := storetest.URL(t)
	seedUnconverted(t, append(slices.Clone(env), "BROKER_DATABASE_URL="+probeURL))
	probeStore, err := store.Open(ctx, probeURL)
	if err != nil {
		t.Fatalf("open the probe's database: %v", err)
	}
	t.Cleanup(probeStore.Close)
	d := bootMainDeployment{}
	if d.probe, err = store.ReadPolicyHead(ctx, probeStore.Pool); err != nil || d.probe.Revision == 0 {
		t.Fatalf("the probe committed head %d, %v; want the revision of its first load", d.probe.Revision, err)
	}

	settings := map[string]string{}
	for _, entry := range append(productionEnv(t, env), env...) {
		key, value, _ := strings.Cut(entry, "=")
		settings[key] = value
	}
	if d.cfg, err = config.Load(func(key string) string { return settings[key] }); err != nil {
		t.Fatalf("load this deployment's settings: %v", err)
	}
	st, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the broker's database: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the broker's database: %v", err)
	}
	d.head = policytest.CommitMainHead(ctx, t, st, d.probe, d.cfg.PolicyConfiguration, d.profiles(t, d.cfg.ProfilesFile))
	return d
}

// profiles is the profiles file at path as the broker reads it.
func (d bootMainDeployment) profiles(t *testing.T, path string) policy.Profiles {
	t.Helper()
	profiles, err := readProfiles(path, serviceNames(d.cfg))
	if err != nil {
		t.Fatalf("read the profiles file %s: %v", path, err)
	}
	return profiles
}

// bootRules is what the old rules are driven against: one broker of the deployment, the stand its
// Apps reach, the keys its callers sign with, and the runtime id of the pod it enrols.
type bootRules struct {
	broker *brokerProcess
	github *proxyrulestest.Service
	issuer *oidctest.Issuer
	podKey *oidctest.Key
	pod    string
}

// requireOldRules drives the two old rules on one broker, each beside its refused neighbour.
//
//   - App operations: dispatch's operation on acme/widgets reaches GitHub signed as its bound App;
//     the same on acme/gadgets, outside the account's repositories, is refused 403
//     APP_REPOSITORY_NOT_PERMITTED and reaches nothing.
//   - The github_app field: the rig's service, which BROKER_GITHUB_APP_FIELD_REQUESTERS names, is
//     granted unconvertedApp, which BROKER_GITHUB_APP_FIELD_SECRETS names, and its release hands
//     the minted token over; the same for unconvertedOther is refused 400 GITHUB_APP_FIELD_REMOVED
//     naming that setting.
func (b bootRules) requireOldRules(t *testing.T, when string) {
	t.Helper()
	plain := newPlainBroker(b.broker.Addr)
	operate := func(repository string) (int, string, []proxyrulestest.Request) {
		t.Helper()
		body, err := json.Marshal(wire.AppOperationRequest{Operation: wire.AppOperationGetRepositoryInstallation, Owner: bootAppAccount, Repo: repository})
		if err != nil {
			t.Fatal(err)
		}
		claims := b.issuer.Claims(unconvertedAccount, rereadPodAudience)
		claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
		sent := len(b.github.Requests())
		status, answer := plain.send(t, plain.plain, brokerCall{
			method: http.MethodPost, path: "/v1/github/app-operations", contentType: "application/json",
			body: string(body), bearer: b.issuer.Mint(t, b.podKey, claims), shown: string(body) + " (as <account-token>)",
		})
		return status, string(answer), b.github.Requests()[sent:]
	}
	installation := "/repos/" + bootAppAccount + "/widgets/installation"
	status, answer, reached := operate("widgets")
	if status != http.StatusOK || !slices.ContainsFunc(reached, func(r proxyrulestest.Request) bool { return r.Method == http.MethodGet && r.Path == installation }) {
		t.Fatalf("%s dispatch's operation on %s/widgets = %d %s, reaching GitHub with %v; want GitHub's own answer through the App BROKER_GITHUB_APP_OPERATIONS binds", when, bootAppAccount, status, answer, reached)
	}
	status, answer, reached = operate("gadgets")
	if status != http.StatusForbidden || !strings.Contains(answer, `"APP_REPOSITORY_NOT_PERMITTED"`) || len(reached) != 0 {
		t.Fatalf("%s dispatch's operation on %s/gadgets = %d %s, reaching GitHub with %v; want 403 APP_REPOSITORY_NOT_PERMITTED by BROKER_GITHUB_APP_REPOSITORIES, signing nothing", when, bootAppAccount, status, answer, reached)
	}

	api := podBroker{t: t, base: "http://" + b.broker.Addr, issuer: b.issuer, key: b.podKey, audience: rereadPodAudience}
	p := api.enroll(api.logIn(rereadService, rereadLoginAccount), b.pod, rereadPodAccount, "")
	narrowing := map[string]any{"owner": bootAppAccount, "read_only": true}
	askField := func(name string) (int, []byte) {
		t.Helper()
		request, err := record.Sign(p.key, api.base, []record.AuthorizationDetail{
			{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}},
		}, p.runtimeID+" needs "+name, "", nil, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return api.signed(p, "/v1/requests", map[string]any{"request": request, "session_id": nil, "github_app": narrowing})
	}
	status, body := askField(unconvertedApp)
	var granted requestReply
	if status == http.StatusOK {
		api.decode(body, &granted)
	}
	if status != http.StatusOK || granted.State != "granted" || granted.GrantID == nil {
		t.Fatalf("%s the service's github_app field for %s = %d %s; want a grant at once, the settings naming that App and that service", when, unconvertedApp, status, body)
	}
	sent := len(b.github.Requests())
	status, body = api.signed(p, "/v1/grants/"+*granted.GrantID+"/values", map[string]any{"github_app": narrowing})
	var released struct {
		GitHubApp *struct {
			Owner string `json:"owner"`
		} `json:"github_app"`
	}
	if status == http.StatusOK {
		api.decode(body, &released)
	}
	minted := slices.ContainsFunc(b.github.Requests()[sent:], func(r proxyrulestest.Request) bool {
		return r.Method == http.MethodPost && r.Path == "/app/installations/7/access_tokens"
	})
	if status != http.StatusOK || released.GitHubApp == nil || released.GitHubApp.Owner != bootAppAccount || !minted || !strings.Contains(string(body), "ghs_standin_") {
		t.Fatalf("%s the release of %s with the github_app field = %d, narrowed to %+v, minted at the stand: %t; want the minted token handed over for %s",
			when, unconvertedApp, status, released.GitHubApp, minted, bootAppAccount)
	}
	status, body = askField(unconvertedOther)
	var refused struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &refused)
	if want := "BROKER_GITHUB_APP_FIELD_SECRETS does not name " + unconvertedOther; status != http.StatusBadRequest || refused.Code != "GITHUB_APP_FIELD_REMOVED" || !strings.Contains(string(body), want) {
		t.Fatalf("%s the service's github_app field for %s = %d %s; want 400 GITHUB_APP_FIELD_REMOVED saying %q", when, unconvertedOther, status, body, want)
	}
}

// requireMainWritten requires the database to hold revisions revisions, want at its head as the
// release before this one writes it (version 2, want's digest), and no conversion and no converted
// row.
func requireMainWritten(t *testing.T, when string, db *pgx.Conn, want policyrev.Head, revisions int) {
	t.Helper()
	ctx := testwait.Context(t)
	head, err := store.ReadPolicyHead(ctx, db)
	if err != nil {
		t.Fatalf("read the policy head: %v", err)
	}
	var held, conversions, credentials int
	if err := db.QueryRow(ctx, `select (select count(*) from policy_revisions), (select count(*) from policy_conversions),
		(select count(*) from cedar_credentials)`).Scan(&held, &conversions, &credentials); err != nil {
		t.Fatalf("count the policy tables: %v", err)
	}
	if head.Revision != want.Revision || head.SnapshotDigest != want.SnapshotDigest || head.ConfigurationDigest != want.ConfigurationDigest ||
		head.DescriptorVersion != policytest.MainDescriptorVersion || head.ProfileGeneration != want.ProfileGeneration ||
		held != revisions || conversions != 0 || credentials != 0 {
		t.Fatalf("%s the head is revision %d of generation %d, version %d, digest %s, among %d revisions, %d conversions and %d converted rows; want revision %d of generation %d, version %d, digest %s, among %d revisions and nothing converted",
			when, head.Revision, head.ProfileGeneration, head.DescriptorVersion, head.SnapshotDigest, held, conversions, credentials,
			want.Revision, want.ProfileGeneration, policytest.MainDescriptorVersion, want.SnapshotDigest, revisions)
	}
}

// TestBootServesAnUnconvertedStoreByTheOldRules: the compiled broker, started on a database whose
// head the release before this one committed at the generation the broker starts at, serves it
// unconverted and answers the two old rules by the settings it was booted with
// (bootRules.requireOldRules); the store holds that release's one revision after all of it. Then the
// routine raise a deployment makes next: an activation takes the same deployment to the next
// generation, with a file that does not opt in and none of the conversion's settings, and the broker
// is restarted on it. The raise commits one revision as that release writes it at that generation
// (its digest, version 2) and converts nothing, and the broker answers the old rules as before.
//
// Its controls are cipherd-boot-forgets-the-app-bindings and cipherd-boot-forgets-the-field-settings,
// each of which leaves one of the two rules without its settings and must fail this test.
func TestBootServesAnUnconvertedStoreByTheOldRules(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	podKey := issuer.PublishKey(t, "signing-key")
	appValue, appKey := lifecycleAppValue(t)
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(github.Close)
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{bootAppAccount: 7},
		Repositories:  map[string][]string{bootAppAccount: {"widgets", "gadgets"}},
		AppKey:        appKey,
	}).Answer)

	databaseURL := storetest.URL(t)
	env := unconvertedBootEnv(t, databaseURL, github.URL(), issuer.URL(), appValue)
	deployment := commitMainHeadOf(t, env, databaseURL)
	db := connectToBroker(t, databaseURL)

	// the generation of the release before this one.
	broker := startBroker(t, brokerOptions{Env: env})
	requireHealthy(t, broker.Addr)
	if logged := broker.AwaitRecord(t, policy.PolicyUnconvertedMessage, nil); logged["revision"] != float64(deployment.head.Revision) {
		t.Fatalf("the broker logged %v; want the unconverted line naming the earlier release's revision %d", logged, deployment.head.Revision)
	}
	bootRules{broker: broker, github: github, issuer: issuer, podKey: podKey, pod: "pod-at-main"}.requireOldRules(t, "at the earlier release's generation")
	requireMainWritten(t, "at the earlier release's generation, after the four calls,", db, deployment.head, 1)

	// The routine raise.
	stopBroker(t, broker)
	raisedFile := profilesFile(t, unconvertedBootProfiles(t, unconvertedGeneration+1))
	want := deployment.head
	want.Revision++
	want.ProfileGeneration = unconvertedGeneration + 1
	want.SnapshotDigest = policytest.MainCandidate(t, deployment.probe, deployment.cfg.PolicyConfiguration, deployment.profiles(t, raisedFile)).SnapshotDigest
	raisedEnv := append(slices.Clone(env), "BROKER_PROFILES_FILE="+raisedFile)
	raiseGeneration(t, buildBroker(t), env, raisedEnv)
	requireMainWritten(t, "after the activation,", db, want, 2)
	raised := startBroker(t, brokerOptions{Env: raisedEnv})
	requireHealthy(t, raised.Addr)
	requireMainWritten(t, "after the routine raise,", db, want, 2)
	bootRules{broker: raised, github: github, issuer: issuer, podKey: podKey, pod: "pod-at-the-raise"}.requireOldRules(t, "after the routine raise")
	requireMainWritten(t, "after the routine raise and the four calls,", db, want, 2)
}
