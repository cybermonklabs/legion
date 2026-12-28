// cmd/cipherd/stored_kind_boot_test.go
// The REAL compiled broker, started again on a database it has converted, once the converted
// profile's entry has left the profiles file: its row is then the only place that says where its
// credential may go. No other test covers the start: the end-to-end rig builds its own proxy.
package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// storedKindProfile holds its limits in an inline proxy block, in a file that declares no kind.
	// storedBareProfile is behind no proxy, so its release hands the session the token itself.
	storedKindProfile = "AIRLOCK_APP_READ"
	storedBareProfile = "AIRLOCK_APP_BARE"

	// standToken opens every installation token the GitHub stand-in mints.
	standToken = "ghs_standin_"
)

// storedKindFile is the deployment's profiles file, opting into the conversion of its one GitHub
// App: a raised generation converts nothing by itself.
func storedKindFile() string {
	scope := `"accounts": ["` + decisionAccount + `"], "permissions": {"contents": "read", "metadata": "read"}`
	return policytest.PolicyStore(`{"generation": 1, "profiles": [
		{"name": "`+storedKindProfile+`", "source": "AIRLOCK_APP", "github": {`+scope+`},
		 "proxy": {"hosts": ["`+lifecycleHost+`"], "allow": [{"method": "GET", "pathPrefix": "/v1/"}]}},
		{"name": "`+storedBareProfile+`", "source": "AIRLOCK_APP", "github": {`+scope+`, "value": "token"}}]}`, "AIRLOCK_APP")
}

// storedKind is that deployment after its first broker converted it and stopped. settings is every
// setting of a broker over it but the profiles file and the proxy's, which each start gives, and
// profiles is the BROKER_PROFILES_FILE setting of the generation its head is at.
type storedKind struct {
	t        *testing.T
	settings []string
	proxy    []string
	profiles string
	certFile string
	upstream *proxyrulestest.Service
	issuer   *oidctest.Issuer
	key      *oidctest.Key
	db       *pgx.Conn
	session  pod
	grantID  string // a live grant of storedKindProfile, from before the entry left the file
}

// convertStoredKind starts the first broker on the file with its entries, reads through its proxy, and
// stops it once it has converted. It also shows that the search for a token finds one: in the
// release of the profile that is meant to hand its token out.
func convertStoredKind(t *testing.T) *storedKind {
	t.Helper()
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(github.Close)
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{decisionAccount: 7}, Repositories: map[string][]string{decisionAccount: {"widgets"}},
	}).Answer)
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{lifecycleHost}})
	if err != nil {
		t.Fatalf("start the service the proxy forwards to: %v", err)
	}
	t.Cleanup(upstream.Close)

	app := policytest.TypeSecret("AIRLOCK_APP", ada, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	app.Tags[policy.TagGitHubOwners] = decisionAccount
	secrets, err := json.Marshal(map[string][]memory.Secret{"secrets": {app}})
	if err != nil {
		t.Fatal(err)
	}
	secretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	writeWhole(t, secretsFile, string(secrets))
	issuer := oidctest.New(t)
	databaseURL := storetest.URL(t)
	certFile, keyFile := airlockCAFiles(t)
	s := &storedKind{
		t: t, certFile: certFile, upstream: upstream, issuer: issuer, key: issuer.PublishKey(t, "signing-key"), db: connectToBroker(t, databaseURL),
		settings: []string{
			"BROKER_DATABASE_URL=" + databaseURL,
			"BROKER_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_PUBLIC_URL=http://127.0.0.1:0",
			"BROKER_SECRETS_STORE=memory",
			"BROKER_MEMORY_SECRETS_FILE=" + secretsFile,
			"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
			"BROKER_K8S_OIDC_AUDIENCE=" + rereadPodAudience,
			"BROKER_API_ACCOUNTS=" + dispatchCaller + "=" + lifecycleAccount,
			"BROKER_MACHINE_LOGIN_URL=" + testMachineLoginURL,
			"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + github.URL(),
			"BROKER_AIRLOCK_TEST_GITHUB_API_HOST=" + lifecycleHost,
			"BROKER_AIRLOCK_TEST_RESOLVE=" + lifecycleHost + "=" + upstream.Addr(),
			"BROKER_AIRLOCK_TEST_DIAL_ALLOW=" + lifecycleHost + ":443",
			"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE=" + writeTempFile(t, "upstream-ca.pem", upstream.Authority().CertificatePEM()),
			gateOwnerTableEnv(t, map[string]string{"AIRLOCK_APP": ada}),
		},
		proxy: []string{
			"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381",
			"BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_AIRLOCK_CA_CERT_FILE=" + certFile,
			"BROKER_AIRLOCK_CA_KEY_FILE=" + keyFile,
		},
	}

	s.profiles = "BROKER_PROFILES_FILE=" + profilesFile(t, storedKindFile())
	first := s.start(append(slices.Clone(s.proxy), s.profiles)...)
	first.broker.AwaitRecord(t, policy.PolicyConversionMessage, nil)
	s.session = lifecycleOwnerSession(t, first, lifecycleOwnerLogin(t, first), "owner-session")
	first.pod = s.session
	s.grantID = s.requireLimitedRead(first, "before its entry left the file")
	s.requireTokenFound(first)
	stopBroker(t, first.broker)
	return s
}

// raise takes the deployment to the generation of profiles, a BROKER_PROFILES_FILE setting, by the
// activation of one broker on the proxy's settings, which then stops (raiseGeneration).
func (s *storedKind) raise(profiles string) {
	s.t.Helper()
	over := func(profiles string) []string { return slices.Concat(s.settings, s.proxy, []string{profiles}) }
	raiseGeneration(s.t, buildBroker(s.t), over(s.profiles), over(profiles))
	s.profiles = profiles
}

// start is a broker over the deployment, whose proxyAddr is empty where it runs no proxy.
func (s *storedKind) start(env ...string) *airlockRereadRig {
	s.t.Helper()
	broker := startBroker(s.t, brokerOptions{Env: append(slices.Clone(s.settings), env...)})
	// The proxy's line is written before the broker serves, so a healthy broker without it runs none.
	requireHealthy(s.t, broker.Addr)
	r := &airlockRereadRig{t: s.t, broker: broker, db: s.db, certFile: s.certFile, pod: s.session,
		api: podBroker{t: s.t, base: "http://" + broker.Addr, issuer: s.issuer, key: s.key, audience: rereadPodAudience}}
	if lines := recordsWith(broker.Log(), airlockProxyLine, nil); len(lines) != 0 {
		r.proxyAddr, _ = lines[0]["addr"].(string)
	}
	return r
}

// requireLimitedRead requires that ada's session reads through r's proxy under storedKindProfile
// with a token the session never held, and that a path outside the profile's kind is refused. It
// answers the grant.
func (s *storedKind) requireLimitedRead(r *airlockRereadRig, when string) string {
	s.t.Helper()
	if r.proxyAddr == "" {
		s.t.Fatalf("the broker runs no airlock proxy %s, and %s is served behind it", when, storedKindProfile)
	}
	g := githubGrant(r, storedKindProfile, decisionAccount)
	sent := len(s.upstream.Requests())
	answer, body := namedCall(s.t, g, lifecycleHost, "/v1/read")
	carried := s.upstream.Requests()[sent:]
	if answer.StatusCode != http.StatusOK || len(carried) != 1 {
		s.t.Fatalf("GET /v1/read %s = %d %q, and reached the service %d times; want its 200 from one call", when, answer.StatusCode, body, len(carried))
	}
	if !strings.HasPrefix(carried[0].Header.Get("Authorization"), "Bearer "+standToken) {
		s.t.Fatalf("GET /v1/read %s reached the service without a token GitHub minted", when)
	}
	answer, body = namedCall(s.t, g, lifecycleHost, "/v2/read")
	if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, "not allowed by rule") || len(s.upstream.Requests()) != sent+1 {
		s.t.Fatalf("GET /v2/read %s = %d %q, and reached the service %d times; want 403 by the profile's own rule and no call",
			when, answer.StatusCode, body, len(s.upstream.Requests())-sent-1)
	}
	return g.grantID
}

// requireTokenFound requires that the release of storedBareProfile holds the token it hands out.
func (s *storedKind) requireTokenFound(r *airlockRereadRig) {
	s.t.Helper()
	granted := r.api.ask(r.pod, storedBareProfile)
	if granted.GrantID == nil {
		s.t.Fatalf("the request for %s is answered %s; want a grant at once", storedBareProfile, granted.State)
	}
	status, answer := r.api.signed(r.pod, "/v1/grants/"+*granted.GrantID+"/values", nil)
	if status != http.StatusOK || !strings.Contains(string(answer), standToken) {
		s.t.Fatalf("the release of %s = %d, holding a token: %t; want one, or a search for a token proves nothing", storedBareProfile, status, strings.Contains(string(answer), standToken))
	}
}

// requireNoToken requires that none of received holds a token GitHub minted or a placeholder for
// one. It never prints what it was given.
func (s *storedKind) requireNoToken(received map[string]string) {
	s.t.Helper()
	for what, text := range received {
		if strings.Contains(text, standToken) {
			s.t.Errorf("%s holds a token GitHub minted", what)
		}
		if strings.Contains(text, placeholder.Prefix) {
			s.t.Errorf("%s holds a placeholder", what)
		}
	}
}

// TestTheProxyStartsForAKindOnlyTheStoreHolds: with the entry deleted from the file, a broker
// started on the converted database runs its proxy, signs for the profile's host and holds the
// profile to the limits it had. The grant made before is still released, as placeholders.
//
// Its control is the source mutant cipherd-proxy-starts-on-the-file-alone, a boot that asks the
// profiles file alone.
func TestTheProxyStartsForAKindOnlyTheStoreHolds(t *testing.T) {
	t.Parallel()
	s := convertStoredKind(t)
	s.raise(emptyProfilesAt(t, 2))
	r := s.start(append(slices.Clone(s.proxy), s.profiles)...)
	s.requireLimitedRead(r, "after its entry left the file")
	if password, slots := airlockOf(r.api, r.pod, s.grantID); password == "" || len(slots) != 1 {
		t.Errorf("the grant from before its entry left the file is released with %d placeholders and a proxy password: %t; want one of each", len(slots), password != "")
	}
}

// TestADroppedKindHandsOutNoToken: a stored profile that names a kind its row no longer holds, or
// holds in a form nobody can read, is served to nobody. The session's grant and its next request are
// refused, and nothing it receives holds a token or a placeholder. The other profile of the same App
// is released on the same broker, so the search below could find a token.
func TestADroppedKindHandsOutNoToken(t *testing.T) {
	t.Parallel()
	for name, damage := range map[string]string{
		"the kind is gone":        `update cedar_profiles set private_kind = null where name = $1 and removed_revision is null`,
		"the kind cannot be read": `update cedar_profiles set private_kind = private_kind - 'hosts' where name = $1 and removed_revision is null`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := convertStoredKind(t)
			s.raise(emptyProfilesAt(t, 2))
			if changed, err := s.db.Exec(testwait.Context(t), damage, storedKindProfile); err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("damage the stored row of %s: %d rows, %v; want one", storedKindProfile, changed.RowsAffected(), err)
			}
			r := s.start(append(slices.Clone(s.proxy), s.profiles)...)

			released, held := r.api.signed(r.pod, "/v1/grants/"+s.grantID+"/values", nil)
			if released != http.StatusForbidden || !strings.Contains(string(held), `"GRANT_NOT_LIVE"`) {
				t.Errorf("the release of the grant from before = %d; want 403 GRANT_NOT_LIVE", released)
			}
			asked, next := r.api.askRaw(r.pod, storedKindProfile)
			if asked != http.StatusForbidden || !strings.Contains(string(next), `"PROFILE_REFUSED"`) || !strings.Contains(string(next), policy.ReasonProfileRowUnreadable) {
				t.Errorf("a new request = %d; want 403 PROFILE_REFUSED for %s", asked, policy.ReasonProfileRowUnreadable)
			}
			s.requireNoToken(map[string]string{"the release's answer": string(held), "the request's answer": string(next), "the broker's log": r.broker.Log()})
			s.requireTokenFound(r)
		})
	}
}

// TestABrokerRefusesToStartWithoutTheProxyAStoredKindNeeds: where the proxy cannot serve a stored
// profile, the broker does not start, as for a kind of the profiles file. So a roll keeps the pods
// that serve it, and no session is handed a placeholder that nothing takes. The same deployment
// starts once the settings are right, so each refusal is of what the row left out.
func TestABrokerRefusesToStartWithoutTheProxyAStoredKindNeeds(t *testing.T) {
	t.Parallel()
	s := convertStoredKind(t)
	s.raise(emptyProfilesAt(t, 2))
	binary := buildBroker(t)
	elsewhereCert, elsewhereKey, _ := mountedIntermediate(t, []string{"elsewhere.example"})
	const proxyURL = "BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381"
	for _, row := range []struct {
		name string
		env  []string
		want []string
	}{
		{"with no certificate authority", []string{proxyURL},
			[]string{storedKindProfile, "missing BROKER_AIRLOCK_CA_CERT_FILE, BROKER_AIRLOCK_CA_KEY_FILE"}},
		{"with an authority for other hosts", []string{proxyURL, "BROKER_AIRLOCK_CA_CERT_FILE=" + elsewhereCert, "BROKER_AIRLOCK_CA_KEY_FILE=" + elsewhereKey},
			[]string{"BROKER_AIRLOCK_CA_CERT_FILE", "name constraints permit", lifecycleHost}},
	} {
		out := runRefusedBroker(t, binary, append(append(slices.Clone(s.settings), row.env...), s.profiles)...)
		for _, want := range row.want {
			if !strings.Contains(out, want) {
				t.Errorf("%s the broker refused to start, and its output does not name %q", row.name, want)
			}
		}
		s.requireNoToken(map[string]string{"the output " + row.name: out})
	}
	s.requireLimitedRead(s.start(append(slices.Clone(s.proxy), s.profiles)...), "once the settings are right")
}
