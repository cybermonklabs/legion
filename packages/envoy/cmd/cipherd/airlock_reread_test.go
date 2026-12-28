package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const airlockProxyLine = "airlock proxy listening"

func airlockProxyAddr(t *testing.T, broker *brokerProcess) string {
	t.Helper()
	record := broker.AwaitRecord(t, airlockProxyLine, nil)
	addr, _ := record["addr"].(string)
	if addr == "" {
		t.Fatalf("the broker's %q line names no address: %v", airlockProxyLine, record)
	}
	return addr
}

func airlockOf(b podBroker, p pod, grantID string) (password string, slots map[string]string) {
	b.t.Helper()
	status, answer := b.signed(p, "/v1/grants/"+grantID+"/values", nil)
	if status != http.StatusOK {
		b.t.Fatalf("%s's grant values = %d %s, want 200", p.runtimeID, status, answer)
	}
	var release struct {
		Airlock *struct {
			ProxyPassword string `json:"proxy_password"`
			Names         map[string]struct {
				Slots map[string]string `json:"slots"`
			} `json:"names"`
		} `json:"airlock"`
	}
	b.decode(answer, &release)
	if release.Airlock == nil || len(release.Airlock.Names) != 1 {
		b.t.Fatalf("the release carries no airlock for one name: %s", answer)
	}
	for _, held := range release.Airlock.Names {
		slots = held.Slots
	}
	return release.Airlock.ProxyPassword, slots
}

const (
	rereadPodAudience  = "example-broker-pod"
	rereadService      = "example-service"
	rereadLoginAccount = "system:serviceaccount:example-system:example-service-login"
	rereadPodAccount   = "system:serviceaccount:example:example-worker"
	rereadBoundAddress = "192.0.2.1"
	rereadKind         = "airlock"
)

type airlockRereadRig struct {
	t                   *testing.T
	broker              *brokerProcess
	api                 podBroker
	pod                 pod
	databaseURL         string
	db                  *pgx.Conn
	certFile, proxyAddr string
	memorySecretsFile   string
}

func startAirlockReread(t *testing.T, hosts []string, profiles ...string) *airlockRereadRig {
	t.Helper()
	return startAirlockRereadWith(t, airlockRereadExtras{}, hosts, profiles...)
}

func rereadKinds(t *testing.T, hosts []string, allow string) string {
	t.Helper()
	bound, err := json.Marshal(hosts)
	if err != nil {
		t.Fatal(err)
	}
	return `[{"name": "` + rereadKind + `", "hosts": ` + string(bound) + `, "headers": ["authorization"], "ways": ["swap", "mint"], "allow": ` + allow + `}]`
}

type airlockRereadExtras struct {
	secrets  []string
	env      []string
	upstream *proxyrulestest.Service
	// apps opts the rig's profiles file into the conversion, naming every GitHub App it moves
	// (policytest.PolicyStore). A raised generation, or a first start, converts nothing by itself:
	// a rig that reads the policy store's rows names its Apps here, and one that leaves this nil
	// stays on the rules from before the policy store.
	apps []string
}

func startAirlockRereadWith(t *testing.T, extras airlockRereadExtras, hosts []string, profiles ...string) *airlockRereadRig {
	t.Helper()
	databaseURL := storetest.URL(t)
	issuer := oidctest.New(t)
	podKey := issuer.PublishKey(t, "signing-key")
	r := &airlockRereadRig{t: t, databaseURL: databaseURL, memorySecretsFile: filepath.Join(t.TempDir(), "memory-secrets.json")}
	r.writeSecrets(extras.secrets...)
	address, allow, env := rereadBoundAddress, "[]", extras.env
	if extras.upstream != nil {
		address, allow = extras.upstream.Addr(), `[{"method": "GET", "pathPrefix": "/v1/"}]`
		caFile := filepath.Join(t.TempDir(), "upstream-ca.pem")
		writeWhole(t, caFile, string(extras.upstream.Authority().CertificatePEM()))
		dial := make([]string, len(hosts))
		for i, host := range hosts {
			dial[i] = host + ":443"
		}
		env = append([]string{"BROKER_AIRLOCK_TEST_DIAL_ALLOW=" + strings.Join(dial, " "), "BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE=" + caFile}, env...)
	}
	resolve := make([]string, len(hosts))
	for i, host := range hosts {
		resolve[i] = host + "=" + address
	}
	certFile, keyFile := airlockCAFiles(t)
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append([]string{
		giveUp,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + r.memorySecretsFile,
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + rereadPodAudience,
		"BROKER_SERVICE_LOGINS=" + rereadService + "=" + rereadLoginAccount,
		"BROKER_SERVICES=" + rereadService + "=" + rereadPodAccount,
		"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381",
		"BROKER_AIRLOCK_CA_CERT_FILE=" + certFile,
		"BROKER_AIRLOCK_CA_KEY_FILE=" + keyFile,
		"BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_AIRLOCK_TEST_RESOLVE=" + strings.Join(resolve, " "),
		"BROKER_PROFILES_FILE=" + profilesFile(t, rereadProfilesFile(policytest.KindsFileOf(rereadKinds(t, hosts, allow), profiles...), extras.apps)),
	}, env...)})
	requireHealthy(t, broker.Addr)
	r.broker, r.certFile, r.proxyAddr = broker, certFile, airlockProxyAddr(t, broker)
	r.api = podBroker{t: t, base: "http://" + broker.Addr, issuer: issuer, key: podKey, audience: rereadPodAudience}
	r.pod = r.api.enroll(r.api.logIn(rereadService, rereadLoginAccount), "airlock-pod", rereadPodAccount, "")
	r.db = connectToBroker(t, databaseURL)
	return r
}

// rereadProfilesFile is file, with the conversion opted into for apps where apps is not nil. An
// empty list is a statement that the deployment has no GitHub App, and is written as one.
func rereadProfilesFile(file string, apps []string) string {
	if apps == nil {
		return file
	}
	return policytest.PolicyStore(file, apps...)
}

func (r *airlockRereadRig) writeSecrets(extra ...string) {
	r.t.Helper()
	entries := append([]string{`{"name": "` + testSecretsPrefix + `airlock-token",
		 "tags": {"owner": "` + rereadService + `", "tier": "agent", "` + policy.TagProxy + `": "` + rereadKind + `"}, "value": "the-real-airlock-token"}`}, extra...)
	writeWhole(r.t, r.memorySecretsFile, `{"secrets": [`+strings.Join(entries, ",\n")+`]}`)
}

type proxied struct {
	grantID, placeholder string
	client               *http.Client
}

func (r *airlockRereadRig) grant(name string) proxied {
	r.t.Helper()
	granted := r.api.ask(r.pod, name)
	if granted.GrantID == nil {
		r.t.Fatalf("the pod's request for %s = %+v, want a grant at once", name, granted)
	}
	password, slots := airlockOf(r.api, r.pod, *granted.GrantID)
	placeholder := slots[requests.SlotValue]
	if password == "" || placeholder == "" {
		r.t.Fatalf("the release of %s carries no proxy password or no value placeholder: %q, %v", name, password, slots)
	}
	anchor := x509.NewCertPool()
	certificate, err := os.ReadFile(r.certFile)
	if err != nil {
		r.t.Fatal(err)
	}
	if !anchor.AppendCertsFromPEM(certificate) {
		r.t.Fatalf("the airlock authority's certificate did not parse: %s", r.certFile)
	}
	proxyURL, err := url.Parse("http://agent:" + password + "@" + r.proxyAddr)
	if err != nil {
		r.t.Fatal("the proxy URL, which holds the grant's password, does not parse")
	}
	return proxied{grantID: *granted.GrantID, placeholder: placeholder, client: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{RootCAs: anchor, MinVersion: tls.VersionTLS12},
	}}}
}

func (r *airlockRereadRig) call(g proxied, host, path string) {
	r.t.Helper()
	request, err := http.NewRequest(http.MethodGet, "https://"+host+path, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+g.placeholder)
	answer, err := g.client.Do(request)
	if err != nil {
		r.t.Fatalf("GET %s through the airlock's proxy: %v", path, err)
	}
	defer answer.Body.Close()
	body, _ := io.ReadAll(answer.Body)
	if answer.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "not allowed by rule") {
		r.t.Fatalf("GET %s through the airlock's proxy = %d %q, want 403 naming \"not allowed by rule\": the kind allows nothing", path, answer.StatusCode, body)
	}
}

func (r *airlockRereadRig) proxyReads(g proxied) int {
	r.t.Helper()
	var reads int
	if err := r.db.QueryRow(testwait.Context(r.t), `select count(*) from audit
		where kind='grant.used' and grant_id=$1 and detail->>'airlock'='true'`, g.grantID).Scan(&reads); err != nil {
		r.t.Fatalf("count the proxy's reads of grant %s: %v", g.grantID, err)
	}
	return reads
}

func (r *airlockRereadRig) reread(name string) {
	r.t.Helper()
	if status, _, reread := r.broker.sessionReread(r.t, r.databaseURL, name); status != http.StatusOK || reread["served"] != true {
		r.t.Fatalf("a session's reread of %s = status %d, %v; want 200 and served", name, status, reread)
	}
}

func (r *airlockRereadRig) requireReads(g proxied, want int, when string) {
	r.t.Helper()
	if reads := r.proxyReads(g); reads != want {
		r.t.Fatalf("the proxy read grant %s's values %d times %s; want %d", g.grantID, reads, when, want)
	}
}

func TestARereadOfASecretReachesTheAirlocksProxy(t *testing.T) {
	t.Parallel()
	const boundHost = "reread.airlock.test"
	r := startAirlockReread(t, []string{boundHost})
	token := r.grant("AIRLOCK_TOKEN")

	r.call(token, boundHost, "/v1/first")
	r.requireReads(token, 1, "for its first request")
	r.call(token, boundHost, "/v1/second")
	r.requireReads(token, 1, "for two requests: the answer is held")

	r.reread("AIRLOCK_TOKEN")
	r.call(token, boundHost, "/v1/third")
	r.requireReads(token, 2, "after the reread: the reread of the name is what says the value may be new")
}

func TestARereadOfASourceReachesTheProxysValuesOfEachProfileOfIt(t *testing.T) {
	t.Parallel()
	const readHost, secondHost = "read.airlock.test", "second.airlock.test"
	r := startAirlockReread(t, []string{readHost, secondHost},
		`{"name": "AIRLOCK_READ", "source": "AIRLOCK_TOKEN"}`,
		`{"name": "AIRLOCK_SECOND", "source": "AIRLOCK_TOKEN"}`)
	read, second := r.grant("AIRLOCK_READ"), r.grant("AIRLOCK_SECOND")
	r.call(read, readHost, "/v1/first")
	r.call(second, secondHost, "/v1/first")
	r.requireReads(read, 1, "for its first request")
	r.requireReads(second, 1, "for its first request")

	r.reread("AIRLOCK_TOKEN")
	r.call(read, readHost, "/v1/second")
	r.requireReads(read, 2, "after a reread of its source")
	r.call(second, secondHost, "/v1/second")
	r.requireReads(second, 2, "after a reread of its source")

	r.reread("AIRLOCK_READ")
	r.call(second, secondHost, "/v1/third")
	r.requireReads(second, 3, "after a reread of its sibling profile, which rereads their one source")
}

func rereadAppSecret(t *testing.T, value string) string {
	t.Helper()
	quoted, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return `{"name": "` + testSecretsPrefix + `airlock-app",
		 "tags": {"owner": "` + rereadService + `", "tier": "agent", "` + policy.TagType + `": "` + policy.TypeGitHubApp + `", "` + policy.TagGitHubOwners + `": "acme-org", "` + policy.TagProxy + `": "` + rereadKind + `"},
		 "value": ` + string(quoted) + `}`
}

func TestARereadOfAGitHubAppSourceDropsItsProfilesTokensOnlyWhenItMovedItsValue(t *testing.T) {
	t.Parallel()
	const boundHost = "app.airlock.test"
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	// Repositories, by bare name, because the conversion's gate samples the repositories each
	// converted profile's account holds and reports an account with none as a population it
	// could not read.
	service.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"acme-org": 7},
		Repositories:  map[string][]string{"acme-org": {"widgets"}},
	}).Answer)
	tokenRequests := func() int {
		asked := 0
		for _, seen := range service.Requests() {
			if seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/access_tokens") {
				asked++
			}
		}
		return asked
	}
	value := policytest.TypeValue(policy.TypeGitHubApp)
	r := startAirlockRereadWith(t, airlockRereadExtras{
		secrets: []string{rereadAppSecret(t, value)},
		env:     []string{"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + service.URL(), gateOwnerTableEnv(t, map[string]string{"AIRLOCK_APP": ada})},
		apps:    []string{"AIRLOCK_APP"},
	}, []string{boundHost}, `{"name": "AIRLOCK_APP_READ", "source": "AIRLOCK_APP",
		"github": {"accounts": ["acme-org"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`)
	app := r.grant("AIRLOCK_APP_READ")
	r.call(app, boundHost, "/v1/first")
	r.requireReads(app, 1, "for its first request")
	minted := tokenRequests()

	r.reread("AIRLOCK_APP")
	r.call(app, boundHost, "/v1/second")
	r.requireReads(app, 1, "after a reread that found the App's value as the broker held it: the token the proxy holds is still the one that value mints")
	if asked := tokenRequests(); asked != minted {
		t.Fatalf("GitHub was asked for %d tokens after that reread; want none: the proxy spends the token it holds", asked-minted)
	}

	r.writeSecrets(rereadAppSecret(t, value+" "))
	r.reread("AIRLOCK_APP")
	r.call(app, boundHost, "/v1/third")
	r.requireReads(app, 2, "after a reread that found a new version of the App's value")
	if asked := tokenRequests(); asked != minted+1 {
		t.Fatalf("GitHub was asked for %d tokens after that reread; want one, the proxy's mint from the new value", asked-minted)
	}
}

// rereadAppID is the App id of each value rereadAppValue makes.
const rereadAppID = "123456"

// rereadAppValue is a stored GitHub App value with a private key of its own, and the public half of that key.
func rereadAppValue(t *testing.T) (value string, public *rsa.PublicKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("make an App key: %v", err)
	}
	encoded := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	raw, err := json.Marshal(map[string]string{"app_id": rereadAppID, "private_key": string(encoded)})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), &key.PublicKey
}

// TestARereadOfAReplacedKeyDropsTheHeldToken: the private key of an App is replaced in the secret store, and a
// session has its name read again. No policy revision commits. The token the proxy spent until then is dropped:
// the next call of the same grant reads the App's value, asks GitHub for one token with a JSON Web Token the new
// key signed, and carries that token.
//
// Its control is the source mutant cipherd-reread-drops-no-held-value.
func TestARereadOfAReplacedKeyDropsTheHeldToken(t *testing.T) {
	t.Parallel()
	const boundHost = "key.airlock.test"
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(github.Close)
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations:  map[string]int64{"acme-org": 7},
		Repositories:   map[string][]string{"acme-org": {"widgets"}},
		DistinctTokens: true,
	}).Answer)
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{boundHost}})
	if err != nil {
		t.Fatalf("start the stand-in service: %v", err)
	}
	t.Cleanup(upstream.Close)
	value, key := rereadAppValue(t)
	replacement, replacementKey := rereadAppValue(t)
	r := startAirlockRereadWith(t, airlockRereadExtras{
		secrets:  []string{rereadAppSecret(t, value)},
		env:      []string{"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + github.URL(), gateOwnerTableEnv(t, map[string]string{"AIRLOCK_APP": ada})},
		upstream: upstream,
		apps:     []string{"AIRLOCK_APP"},
	}, []string{boundHost}, `{"name": "AIRLOCK_APP_READ", "source": "AIRLOCK_APP",
		"github": {"accounts": ["acme-org"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`)
	r.broker.AwaitRecord(t, policy.PolicyConversionMessage, nil)

	// served is one call of the grant, which must reach the service once: the credential it arrived with.
	served := func(what string, app proxied, path string) string {
		t.Helper()
		sent := len(upstream.Requests())
		answer, body, _ := cacheCall(t, app, boundHost, path)
		reached := upstream.Requests()[sent:]
		if answer.StatusCode != http.StatusOK || len(reached) != 1 {
			t.Fatalf("%s = %d (%s) with %d requests at the service; want 200 and one", what, answer.StatusCode, body, len(reached))
		}
		return reached[0].Header.Get("Authorization")
	}
	// tokensAsked is how many tokens GitHub was asked for after its first from requests. Each App token it was
	// shown since then must be signed by want.
	tokensAsked := func(what string, from int, want *rsa.PublicKey) (asked int) {
		t.Helper()
		for _, seen := range github.Requests()[from:] {
			token, _ := strings.CutPrefix(seen.Header.Get("Authorization"), "Bearer ")
			if strings.Count(token, ".") != 2 {
				continue
			}
			if issuer, _, err := proxyrulestest.AppJWTClaims(want, token); err != nil || issuer != rereadAppID {
				t.Fatalf("%s: %s %s carries a token of App %q that the expected key does not verify: %v", what, seen.Method, seen.Path, issuer, err)
			}
			if seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/access_tokens") {
				asked++
			}
		}
		return asked
	}
	revision := func() (now int64) {
		t.Helper()
		if err := r.db.QueryRow(testwait.Context(t), `select revision from policy_head where singleton`).Scan(&now); err != nil {
			t.Fatalf("read the policy's revision: %v", err)
		}
		return now
	}

	from := len(github.Requests())
	app := r.grant("AIRLOCK_APP_READ")
	first := served("the first call", app, "/v1/first")
	if asked := tokensAsked("the first call", from, key); asked != 1 {
		t.Fatalf("GitHub was asked for %d tokens by the grant and its first call; want one", asked)
	}
	reads := r.proxyReads(app)
	from = len(github.Requests())
	if again := served("a second call", app, "/v1/second"); again != first || len(github.Requests()) != from {
		t.Fatalf("a second call carried the first call's token: %t, with %d requests to GitHub; want that token and none", again == first, len(github.Requests())-from)
	}
	r.requireReads(app, reads, "for a second call: the answer is held")

	committed := revision()
	from = len(github.Requests())
	r.writeSecrets(rereadAppSecret(t, replacement))
	r.reread("AIRLOCK_APP")
	third := served("the call after the reread", app, "/v1/third")
	r.requireReads(app, reads+1, "after a reread that found the App's new key")
	if asked := tokensAsked("the call after the reread", from, replacementKey); asked != 1 {
		t.Fatalf("GitHub was asked for %d tokens after the reread; want one", asked)
	}
	if third == first {
		t.Fatal("the call after the reread carried the token of the replaced key; want a token that is not that one")
	}
	if now := revision(); now != committed {
		t.Fatalf("the policy is at revision %d and was at %d before the reread; this test rests on a reread that commits none", now, committed)
	}
	var live bool
	if err := r.db.QueryRow(testwait.Context(t), `select revoked_at is null from grants where id=$1`, app.grantID).Scan(&live); err != nil || !live {
		t.Fatalf("after the reread the grant is live: %t, %v; want the same grant live", live, err)
	}
}
