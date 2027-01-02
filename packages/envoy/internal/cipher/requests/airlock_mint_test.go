// packages/envoy/internal/cipher/requests/airlock_mint_test.go
// Where an airlock grant's mints happen, driven through the broker's exported surface, the
// production minters and metadata readers, and real airlock proxies (proxy.Server), each one pod's.
// A session's release of a name behind the airlock reads the name's type and metadata and mints
// nothing (airlock_slots.go), and the proxy mints the value once for each value generation of the
// grant on its pod. The GitHub stand-in is one TLS service that is both GitHub's API host behind
// the airlock and the minter's endpoint, so its records count every mint, every revoke and every
// call a proxy carried.
//
// These rows are this directory's external test package, as profile_check_test.go's are, and use
// its GitHub stand-in, its enrollment and its replay seam.
package requests_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// mintRigInstallationAcme and mintRigInstallationAda are the App's installations on otherOwner
	// and standInOwner at the rig's GitHub stand-in.
	mintRigInstallationAcme = 6
	mintRigInstallationAda  = 7
	// boundServiceAccount is the Google service account the stored value of SA_KEY, FED_KEY and
	// DATA_KEY names (policytest.TypeValue), which the rig's deployment binds to each.
	boundServiceAccount = "robot-1@acme-deployment.iam.gserviceaccount.com"
	// grantedSeconds is the lifetime every request of the rig names: an hour, the max-grant of
	// the google-service-account and anthropic-federation secrets (policytest.FixtureMaxGrant).
	grantedSeconds = 60 * 60
	// mintRigAppID is the App the stored values of APP_KEY and KMS_APP_KEY name
	// (policytest.TypeValue): one App, whose key the rig holds both in a github-app value and in
	// the Cloud KMS stand-in.
	mintRigAppID = 123456
)

// mintRigProfiles is the rig's profiles file: the kinds of policytest.Kinds, and the GitHub
// profiles of APP_KEY behind the github kind. AUTO_READ is a bare token of standInOwner, and
// AUTO_PROOFS one of its standInRepository alone, each granted at once; APP_PROOFS is the same as
// AUTO_PROOFS at human tier, so its request goes to the secret's owner and gets Create's check
// mint first; BOTH_PROOFS is the installations of both accounts, each for a repository it names, and
// AUTO_INSTALLATIONS the installations of both with no repository named, AUTO_JWT the App's own JSON
// Web Token, AUTO_KMS_READ a bare token of standInOwner from KMS_APP_KEY, the same App signed for
// by Cloud KMS, and INSTALLED_READ the stored tokens of INSTALLED_KEY. Every other secret of the
// rig is behind its kind by its own proxy tag.
var mintRigProfiles = policytest.KindsFile(
	`{"name": "AUTO_READ", "source": "APP_KEY", "tier": "agent", "github": {"accounts": ["ada"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}, "proxy": "github"}`,
	`{"name": "AUTO_PROOFS", "source": "APP_KEY", "tier": "agent", "github": {"accounts": ["ada"], "repositories": ["ada/proofs"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}, "proxy": "github"}`,
	`{"name": "APP_PROOFS", "source": "APP_KEY", "tier": "human", "github": {"accounts": ["ada"], "repositories": ["ada/proofs"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}, "proxy": "github"}`,
	`{"name": "BOTH_PROOFS", "source": "APP_KEY", "tier": "agent", "github": {"accounts": ["acme", "ada"], "repositories": ["acme/proofs", "ada/proofs"], "permissions": {"contents": "read", "metadata": "read"}}, "proxy": "github"}`,
	`{"name": "AUTO_INSTALLATIONS", "source": "APP_KEY", "tier": "agent", "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "read", "metadata": "read"}}, "proxy": "github"}`,
	`{"name": "AUTO_JWT", "source": "APP_KEY", "tier": "agent", "github": {"accounts": ["acme", "ada"], "permissions": {"metadata": "read"}, "value": "app"}, "proxy": "github"}`,
	`{"name": "AUTO_KMS_READ", "source": "KMS_APP_KEY", "tier": "agent", "github": {"accounts": ["ada"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}, "proxy": "github"}`,
	`{"name": "INSTALLED_READ", "source": "INSTALLED_KEY", "tier": "agent", "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "read", "metadata": "read"}}, "proxy": "github"}`,
)

// mintRigPair is AWS_PAIR's stored value: a key pair document, whose access key and secret are
// what the airlock stands placeholders in for and whose region is released as it is stored. It
// holds no credential.
const mintRigPair = `{"access_key_id": "AKIAEXAMPLE", "secret_access_key": "not-a-secret", "region": "us-west-2"}`

// listingTrouble is how the rig's GitHub stand-in answers GET /app/installations: as GitHub does
// (listingOrdinary), 503 as an outage does, or as an object of the organization endpoint's shape,
// which the App's listing parser does not read.
type listingTrouble int

const (
	listingOrdinary listingTrouble = iota
	listingUnavailable
	listingMalformed
)

// mintRig is a broker on a database of its own, with one live session of checkOperator, its
// secrets behind the airlock, the GitHub stand-in, and a stand-in for every other upstream a type's
// minter reaches, which mints nothing and counts each call (elsewhere and identities). Its pods are
// made by pod, each a Machine of its own beside an airlock proxy of its own, as a broker's pods are.
type mintRig struct {
	st           *store.Store
	local        *memory.Store
	policy       *policy.Current
	enrollmentID string
	key          *ecdsa.PrivateKey

	stand       *gitHubStand
	standClient *http.Client
	elsewhere   *httptest.Server
	elsewhered  atomic.Int64
	identities  atomic.Int64
	// tokenFile is the azure-login minter's projected token file, which does not exist: a
	// release that read it would fail.
	tokenFile string
	// kms is the Cloud KMS stand-in, which signs for KMS_APP_KEY with the App's key.
	kms *kmssigntest.Server

	// caCert and caKey are the airlock authority's files, which every pod's proxy signs with, and
	// trust the pool of its certificate, which a session's client trusts.
	caCert, caKey string
	caPEM         string
	trust         *x509.CertPool

	mu       sync.Mutex
	trouble  listingTrouble
	machines []*requests.Machine
}

// openSealer is the rig's sealer of Slack login chains, which leaves each pair as it is. The rig
// mints no Slack token.
type openSealer struct{}

func (openSealer) Seal(_ context.Context, plaintext, _ []byte) ([]byte, error) { return plaintext, nil }

func (openSealer) Open(_ context.Context, ciphertext, _ []byte) ([]byte, error) {
	return ciphertext, nil
}

func newMintRig(t *testing.T) *mintRig {
	t.Helper()
	r := &mintRig{st: storetest.Open(t), tokenFile: filepath.Join(t.TempDir(), "absent-projected-token")}
	r.local = memory.New(
		policytest.TypeSecret("APP_KEY", checkOperator, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)),
		policytest.TypeSecret("KMS_APP_KEY", checkOperator, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS)),
		policytest.TypeSecret("INSTALLED_KEY", checkOperator, policy.TierAgent, policy.TypeGitHubInstallations, policytest.TypeValue(policy.TypeGitHubInstallations)),
		policytest.Proxied(policytest.TypeSecret("LOGIN_KEY", checkOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)), "example"),
		policytest.Proxied(policytest.TypeSecret("SA_KEY", checkOperator, policy.TierAgent, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount)), "example"),
		policytest.Proxied(policytest.TypeSecret("SESSION_KEY", checkOperator, policy.TierAgent, policy.TypeGoogleSession, policytest.TypeValue(policy.TypeGoogleSession)), "example"),
		policytest.Proxied(policytest.TypeSecret("DATA_KEY", checkOperator, policy.TierAgent, policy.TypeUserData, policytest.TypeValue(policy.TypeUserData)), "example"),
		policytest.Proxied(policytest.TypeSecret("FED_KEY", checkOperator, policy.TierHuman, policy.TypeAnthropicFederation, policytest.TypeValue(policy.TypeAnthropicFederation)), "example"),
		policytest.Proxied(policytest.TypeSecret("SLACK_KEY", checkOperator, policy.TierAgent, policy.TypeSlackLogin, policytest.TypeValue(policy.TypeSlackLogin)), "example"),
		policytest.Proxied(policytest.TypeSecret("AZURE_KEY", checkOperator, policy.TierHuman, policy.TypeAzureLogin, policytest.TypeValue(policy.TypeAzureLogin)), "example"),
		policytest.Proxied(policytest.Secret("AWS_PAIR", checkOperator, policy.TierAgent, mintRigPair), "aws"),
	)
	loader := policytest.Loader(r.local)
	loader.Profiles = policytest.Profiles(t, mintRigProfiles)
	loader.Configuration.ServiceAccounts = map[string]string{"SA_KEY": boundServiceAccount, "FED_KEY": boundServiceAccount, "DATA_KEY": boundServiceAccount}
	loader.Configuration.AzureLoginSecret = "AZURE_KEY"
	r.policy = policytest.Bound(t, loader, r.st, nil)
	r.enrollmentID, r.key = newEnrollment(t, r.st)
	appKey := mintRigAppKey(t)
	r.kms = kmssigntest.Start(t)
	r.kms.AddVersion(policytest.FixtureKMSKeyVersion, appKey)
	r.kms.AddVersion(policytest.FixtureGoogleSessionKeyVersion, appKey)

	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{githubname.APIHost, "127.0.0.1"}})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	r.stand = &gitHubStand{
		GitHubStand: proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
			Installations:  map[string]int64{otherOwner: mintRigInstallationAcme, standInOwner: mintRigInstallationAda},
			DistinctTokens: true,
			AppKey:         &appKey.PublicKey,
		}),
		service: service,
	}
	service.AnswerWith(r.answer)
	r.standClient = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: service.Authority().Pool()}}}

	r.elsewhere = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r.elsewhered.Add(1)
		http.Error(w, "this stand-in mints nothing", http.StatusInternalServerError)
	}))
	t.Cleanup(r.elsewhere.Close)

	authority, err := proxyrulestest.NewAuthority("airlock mint test authority")
	if err != nil {
		t.Fatal(err)
	}
	if r.caCert, r.caKey, err = authority.WriteFiles(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	r.caPEM, r.trust = string(authority.CertificatePEM()), authority.Pool()
	return r
}

// mintRigAppKey is the App's key that APP_KEY's stored value holds (policytest.TypeValue), which the
// Cloud KMS stand-in signs with for KMS_APP_KEY and the GitHub stand-in checks the App's JSON Web
// Tokens against.
func mintRigAppKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	var value struct {
		PrivateKey string `json:"private_key"`
	}
	if err := json.Unmarshal([]byte(policytest.TypeValue(policy.TypeGitHubApp)), &value); err != nil {
		t.Fatalf("read the fixture's github-app value: %v", err)
	}
	block, _ := pem.Decode([]byte(value.PrivateKey))
	if block == nil {
		t.Fatal("the fixture's github-app value holds no PEM key")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		t.Fatalf("read the fixture's App key: %v", err)
	}
	return key
}

// answer is the GitHub stand-in's answer, with the listing trouble the row set. GET /app, which the
// stand-in answers with no body once the App's JSON Web Token checks, names the App, as GitHub's
// does and as the check of a github-app-kms binding reads it, which signing a first token with
// Cloud KMS makes (secrets' checkApp).
func (r *mintRig) answer(w http.ResponseWriter, req *http.Request, seen proxyrulestest.Request) bool {
	if seen.Method == http.MethodGet && seen.Path == "/app" {
		checked := httptest.NewRecorder()
		r.stand.answer(checked, req, seen)
		if checked.Code != http.StatusOK {
			w.WriteHeader(checked.Code)
			_, _ = w.Write(checked.Body.Bytes())
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]int64{"id": mintRigAppID})
		return true
	}
	if seen.Method == http.MethodGet && seen.Path == "/app/installations" {
		r.mu.Lock()
		trouble := r.trouble
		r.mu.Unlock()
		switch trouble {
		case listingUnavailable:
			http.Error(w, `{"message": "Service Unavailable"}`, http.StatusServiceUnavailable)
			return true
		case listingMalformed:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "installations": []any{}})
			return true
		}
	}
	return r.stand.answer(w, req, seen)
}

// listsWith sets how the stand-in answers the App's installations listing from here on.
func (r *mintRig) listsWith(trouble listingTrouble) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trouble = trouble
}

// identitySource is the broker's own Google credential as the rig's userdata minter reads it: each
// read is counted with the identity tokens (identities) and gives no token, so a release that
// reaches past the userdata metadata to a mint is counted as a call even where it then fails.
type identitySource struct{ reads *atomic.Int64 }

func (s identitySource) Token() (*oauth2.Token, error) {
	s.reads.Add(1)
	return nil, errors.New("this rig holds no Google credential")
}

// machine is one pod's broker, as cmd/cipherd wires one: the production minter and metadata reader
// of every type, each aimed at the rig's stand-ins, and the two GitHub App give-backs. Its
// installations listing and its Cloud KMS client's held App token are its own, as each broker
// process holds its own. It has no airlock proxy of its own: pod gives it one.
func (r *mintRig) machine() *requests.Machine {
	app := secrets.GitHubApp{
		Base: r.stand.service.URL(), HTTP: r.standClient, Listings: &secrets.InstallationListings{},
		KMS: &secrets.KMS{Signers: r.kms.Client()}, KMSKeyVersions: map[string]string{"KMS_APP_KEY": policytest.FixtureKMSKeyVersion},
	}
	installations := secrets.GitHubInstallations{}
	login := secrets.GoogleLogin{TokenURL: r.elsewhere.URL}
	session := secrets.GoogleSession{
		Signers: r.kms.Client(), PersonDomain: "example.com",
		KeyVersions: map[string]string{"SESSION_KEY": policytest.FixtureGoogleSessionKeyVersion},
	}
	serviceAccount := &secrets.GoogleServiceAccount{BaseURL: r.elsewhere.URL}
	federation := &secrets.AnthropicFederation{
		IdentityToken: func(string) (string, error) {
			r.identities.Add(1)
			return "", errors.New("this rig mints no identity token")
		},
		TokenURL: r.elsewhere.URL,
	}
	userData := &secrets.UserData{
		IAMBaseURL: r.elsewhere.URL, STSURL: r.elsewhere.URL, Source: identitySource{&r.identities},
	}
	slack := &secrets.SlackLogin{Chains: r.st.SecretStoreDatabase(), Sealer: openSealer{}}
	azure := secrets.AzureLogin{TokenFile: r.tokenFile}
	tailscale := secrets.TailscaleFederation{TokenFile: r.tokenFile, TokenURL: r.elsewhere.URL}
	m := &requests.Machine{
		Store: r.st, Policy: r.policy, Secrets: r.local,
		PendingTTL: 12 * time.Hour, Audience: checkAudience, Skew: time.Minute,
		Replay: replayer(r.st), Log: slog.New(slog.DiscardHandler),
		Minters: map[string]requests.TypeMinter{
			policy.TypeGitHubApp:            {Mint: app.Mint, Metadata: app.Metadata},
			policy.TypeGitHubAppKMS:         {Mint: app.MintKMS, Metadata: app.MetadataKMS},
			policy.TypeGitHubInstallations:  {Mint: installations.Mint, Metadata: installations.Metadata},
			policy.TypeGoogleLogin:          {Mint: login.Mint, Metadata: login.Metadata},
			policy.TypeGoogleSession:        {Mint: session.Mint, Metadata: session.Metadata},
			policy.TypeGoogleServiceAccount: {Mint: serviceAccount.Mint, Metadata: serviceAccount.Metadata},
			policy.TypeAnthropicFederation:  {Mint: federation.Mint, Metadata: federation.Metadata},
			policy.TypeSlackLogin:           {Mint: slack.Mint, Metadata: slack.Metadata},
			policy.TypeUserData:             {Mint: userData.Mint, Metadata: userData.Metadata},
			policy.TypeAzureLogin:           {Mint: azure.Mint, Metadata: azure.Metadata},
			policy.TypeTailscaleFederation:  {Mint: tailscale.Mint, Metadata: tailscale.Metadata},
		},
		GiveBacks:       map[string]requests.GiveBack{policy.TypeGitHubApp: app.GiveBack, policy.TypeGitHubAppKMS: app.GiveBackKMS},
		AirlockProxyURL: "http://127.0.0.1:13381",
		ProxyRoots:      func() string { return r.caPEM },
	}
	m.Chain = requests.NewChainVerifier(r.st, checkAudience, time.Minute, m.Policy)
	r.mu.Lock()
	r.machines = append(r.machines, m)
	r.mu.Unlock()
	return m
}

func (r *mintRig) verifyVM(t *testing.T, m *requests.Machine) {
	t.Helper()
	const account = "fleet@acme-dev.iam.gserviceaccount.com"
	fleet, err := google.New(google.Config{Machines: []google.GoogleEntry{{Account: account, Service: "fleet"}}})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := identity.NewRegistry([]identity.Provider{fleet}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Pool.Exec(t.Context(), `update launcher_credentials set service='fleet', subject=$2, host='acme-dev/us-central1-a/test-box'
		where id = (select launcher_credential_id from enrollments where id=$1)`,
		r.enrollmentID, google.PersonSubject(checkOperator, account, "fixture-key")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Pool.Exec(t.Context(), `update enrollments set session_id='Airlock-Session' where id=$1`, r.enrollmentID); err != nil {
		t.Fatal(err)
	}
	m.Subjects, m.Exchange = registry, registry.Policy()
}

// mintPod is one pod of the broker: its Machine, and the airlock proxy beside it, which reads its
// grants through that Machine.
type mintPod struct {
	*requests.Machine
	proxy *proxy.Server
	addr  string
}

// pod starts one, its proxy dialing the GitHub stand-in for api.github.com and trusting the
// stand-in's authority alone, and stops it when t ends.
func (r *mintRig) pod(t *testing.T) *mintPod {
	t.Helper()
	return r.podAt(t, nil)
}

// podAt is pod with its proxy on clk, nil for the machine's own clock.
func (r *mintRig) podAt(t *testing.T, clk clock.Clock) *mintPod {
	t.Helper()
	m := r.machine()
	generation := m.Policy.Get().Head.ProfileGeneration
	ca, err := proxy.NewAuthorities(map[int64]proxy.MountedPair{generation: {CertFile: r.caCert, KeyFile: r.caKey}}, proxy.AuthorityOptions{}, map[int64][]string{generation: {githubname.APIHost}})
	if err != nil {
		t.Fatal(err)
	}
	server := proxy.New(proxy.Options{
		Grants: m, CA: ca, Log: slog.New(slog.DiscardHandler), Clock: clk,
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			if host != githubname.APIHost {
				return nil, fmt.Errorf("this test resolves %s alone, and the proxy asked for %s", githubname.APIHost, host)
			}
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, r.stand.service.Addr())
		},
		UpstreamRoots: r.stand.service.Authority().Pool(),
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("bind the proxy port: %v", err)
	}
	p := &mintPod{Machine: m, proxy: server, addr: listener.Addr().String()}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("the proxy stopped serving: %v", err)
		}
	}()
	t.Cleanup(func() {
		if err := server.Shutdown(testwait.Context(t)); err != nil {
			t.Errorf("shut the proxy down: %v", err)
		}
	})
	m.AirlockProxyURL = "http://" + p.addr
	return p
}

// ask requests name as the rig's session, for grantedSeconds, on m, and answers the grant: at once
// where the policy grants it, and once its owner approves it where the policy asks them.
func (r *mintRig) ask(t *testing.T, m *requests.Machine, name string) string {
	t.Helper()
	lifetime := grantedSeconds
	compact, err := record.Sign(r.key, checkAudience, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}},
	}, "call the API through the airlock", "", &lifetime, time.Now())
	if err != nil {
		t.Fatalf("sign the request object: %v", err)
	}
	request, err := m.Create(t.Context(), fixturePrincipal(t, m, r.enrollmentID), compact, "")
	if err != nil {
		t.Fatalf("Create(%s): %v", name, err)
	}
	if request.GrantID != nil {
		return *request.GrantID
	}
	if request.State != "pending" || request.RecordID == nil {
		t.Fatalf("Create(%s) = %+v; want a grant, or a request pending on its owner", name, request)
	}
	decision, err := m.ApplyDecision(t.Context(), *request.RecordID, true, checkOperator)
	if err != nil || decision.GrantID == "" {
		t.Fatalf("the owner's approval of %s = %+v, %v; want the grant it makes", name, decision, err)
	}
	return decision.GrantID
}

// release is the session's release of grantID on m, which holds name behind the airlock: its
// airlock answer, failing t on anything else.
func (r *mintRig) release(t *testing.T, m *requests.Machine, grantID, name string) *requests.AirlockRelease {
	t.Helper()
	release, err := m.Values(t.Context(), grantID, r.enrollmentID, requests.ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("Values(%s) = %+v, %v; want %s behind the airlock", name, release, err, name)
	}
	if _, inline := release.Values[name]; inline {
		t.Fatalf("the release of %s hands its value over; want it behind the airlock alone", name)
	}
	if _, held := release.Airlock.Names[name]; !held {
		t.Fatalf("the release names %v behind the airlock; want %s among them", slices.Sorted(maps.Keys(release.Airlock.Names)), name)
	}
	return release.Airlock
}

// mintCount is what the rig's upstreams were asked so far: the token requests the GitHub
// stand-in was sent, refused ones among them, the tokens given back to it, its installations
// listings, and the calls every other type's minter made.
type mintCount struct {
	tokens, revokes, listings, elsewhere int
}

func (r *mintRig) count() mintCount {
	r.mu.Lock()
	machines := slices.Clone(r.machines)
	r.mu.Unlock()
	for _, m := range machines {
		m.WaitGiveBacks()
	}
	c := mintCount{tokens: len(r.stand.tokenRequests()), revokes: len(r.stand.revokedTokens())}
	for _, seen := range r.stand.service.Requests() {
		if seen.Method == http.MethodGet && seen.Path == "/app/installations" {
			c.listings++
		}
	}
	c.elsewhere = int(r.elsewhered.Load() + r.identities.Load())
	return c
}

// since is what was asked between before and c.
func (c mintCount) since(before mintCount) mintCount {
	return mintCount{c.tokens - before.tokens, c.revokes - before.revokes, c.listings - before.listings, c.elsewhere - before.elsewhere}
}

// requireMints fails t unless the GitHub stand-in was sent tokens token requests and revokes
// revokes since before, and no other type's upstream was called.
func (r *mintRig) requireMints(t *testing.T, before mintCount, tokens, revokes int, when string) {
	t.Helper()
	if got := r.count().since(before); got.tokens != tokens || got.revokes != revokes || got.elsewhere != 0 {
		t.Fatalf("%s, the upstreams counted %d token requests, %d revokes and %d other calls; want %d, %d and none", when, got.tokens, got.revokes, got.elsewhere, tokens, revokes)
	}
}

// grantUses is how many grant.used rows grantID has: one for each release, the session's or a
// proxy's, that handed a value or a placeholder of it over.
func grantUses(t *testing.T, st *store.Store, grantID string) int {
	t.Helper()
	var uses int
	if err := st.Pool.QueryRow(t.Context(), `select count(*) from audit where kind='grant.used' and grant_id=$1`, grantID).Scan(&uses); err != nil {
		t.Fatalf("count the grant.used rows: %v", err)
	}
	return uses
}

// call is one GET of standInOwner's standInRepository through the pod's proxy, as a command makes
// it: a connection of its own, with password as its proxy password and placeholder in its
// Authorization header. It answers the status the stand-in's answer reached the command with, or
// the error that ended the call, which is how the client reports a refused CONNECT.
func (p *mintPod) call(ctx context.Context, trust *x509.CertPool, password, placeholder string) (int, error) {
	transport := &http.Transport{
		Proxy:           http.ProxyURL(&url.URL{Scheme: "http", Host: p.addr, User: url.UserPassword("agent", password)}),
		TLSClientConfig: &tls.Config{RootCAs: trust},
	}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+githubname.APIHost+"/repos/"+standInOwner+"/"+standInRepository, nil)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", "Bearer "+placeholder)
	answer, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		return 0, err
	}
	defer answer.Body.Close()
	_, _ = io.Copy(io.Discard, answer.Body)
	return answer.StatusCode, nil
}

// callsAtOnce makes n calls through the pod's proxy at the same moment, each on a connection of its
// own, as the first commands of a session do, and fails t unless each reached the repository.
func (p *mintPod) callsAtOnce(t *testing.T, trust *x509.CertPool, released *requests.AirlockRelease, name string, n int) {
	t.Helper()
	ctx := testwait.Context(t)
	placeholder := released.Names[name].Slots[requests.SlotValue]
	type outcome struct {
		status int
		err    error
	}
	start, done := make(chan struct{}), make(chan outcome, n)
	for range n {
		go func() {
			<-start
			status, err := p.call(ctx, trust, released.ProxyPassword, placeholder)
			done <- outcome{status, err}
		}()
	}
	close(start)
	for range n {
		select {
		case got := <-done:
			if got.err != nil || got.status != http.StatusOK {
				t.Fatalf("a call of %s through the proxy = %d, %v; want 200 from the repository", name, got.status, got.err)
			}
		case <-ctx.Done():
			t.Fatalf("the %d calls of %s through the proxy did not all answer before the shared wait gave up", n, name)
		}
	}
}

// metadataRow is one kind of value a name behind the airlock can be: the name the rig's session
// asks for, its type ("" for a stored object), the slots its release hands placeholders for, and
// what the document the session holds says beside them (document, nil for a value that is its
// one slot's placeholder alone). installations is the identity of each slot's installation the
// proxy's read answers beside the value (requests.AirlockSecret.Installations), and proxyRead
// whether this rig's upstreams answer that read at all: a Google, Anthropic or Azure value is
// minted at an upstream the rig stands in for with a refusal.
type metadataRow struct {
	name          string
	secretType    string
	slots         []string
	document      func(t *testing.T, held requests.AirlockName)
	proxyRead     bool
	installations map[string]secrets.Installation
}

// metadataRows is a row for every type a kind can take (policy.WayOf) and for a stored object. AUTO_KMS_READ is
// first: its App is APP_KEY's, so after a github-app row its release would answer from the listing
// that row left held, and sign nothing with Cloud KMS.
var metadataRows = []metadataRow{
	{
		name: "AUTO_KMS_READ", secretType: policy.TypeGitHubAppKMS, slots: []string{requests.SlotValue},
		proxyRead: true, installations: map[string]secrets.Installation{requests.SlotValue: {Account: standInOwner, ID: mintRigInstallationAda}},
	},
	{
		name: "AUTO_INSTALLATIONS", secretType: policy.TypeGitHubApp,
		slots:     []string{requests.GitHubSlot(otherOwner), requests.GitHubSlot(standInOwner)},
		document:  installationsDocument(map[string]int64{otherOwner: mintRigInstallationAcme, standInOwner: mintRigInstallationAda}),
		proxyRead: true, installations: map[string]secrets.Installation{
			requests.GitHubSlot(otherOwner):   {Account: otherOwner, ID: mintRigInstallationAcme},
			requests.GitHubSlot(standInOwner): {Account: standInOwner, ID: mintRigInstallationAda},
		},
	},
	{
		name: "AUTO_READ", secretType: policy.TypeGitHubApp, slots: []string{requests.SlotValue},
		proxyRead: true, installations: map[string]secrets.Installation{requests.SlotValue: {Account: standInOwner, ID: mintRigInstallationAda}},
	},
	{name: "AUTO_JWT", secretType: policy.TypeGitHubApp, slots: []string{requests.SlotValue}, proxyRead: true},
	{
		name: "INSTALLED_READ", secretType: policy.TypeGitHubInstallations,
		slots:     []string{requests.GitHubSlot(otherOwner), requests.GitHubSlot(standInOwner)},
		document:  installationsDocument(map[string]int64{otherOwner: 41, standInOwner: 42}),
		proxyRead: true, installations: map[string]secrets.Installation{
			requests.GitHubSlot(otherOwner):   {Account: otherOwner, ID: 41},
			requests.GitHubSlot(standInOwner): {Account: standInOwner, ID: 42},
		},
	},
	{name: "LOGIN_KEY", secretType: policy.TypeGoogleLogin, slots: []string{requests.SlotValue}},
	{name: "SA_KEY", secretType: policy.TypeGoogleServiceAccount, slots: []string{requests.SlotValue}},
	{name: "SESSION_KEY", secretType: policy.TypeGoogleSession, slots: []string{requests.SlotValue}, proxyRead: true},
	{name: "FED_KEY", secretType: policy.TypeAnthropicFederation, slots: []string{requests.SlotValue}},
	{name: "SLACK_KEY", secretType: policy.TypeSlackLogin, slots: []string{requests.SlotValue}},
	{name: "DATA_KEY", secretType: policy.TypeUserData, slots: []string{requests.SlotValue}},
	{name: "AZURE_KEY", secretType: policy.TypeAzureLogin, slots: []string{requests.SlotAzureFederated}, document: azureDocument},
	{
		name: "AWS_PAIR", slots: []string{requests.SlotAWSAccessKeyID, requests.SlotAWSSecretAccessKey},
		document: pairDocument, proxyRead: true,
	},
}

// installationsDocument checks an installations document a release built from metadata: each
// account's installation_id, its slot's placeholder as its token, and an expires_at.
func installationsDocument(ids map[string]int64) func(t *testing.T, held requests.AirlockName) {
	return func(t *testing.T, held requests.AirlockName) {
		t.Helper()
		var document struct {
			Installations map[string]struct {
				InstallationID int64     `json:"installation_id"`
				Token          string    `json:"token"`
				ExpiresAt      time.Time `json:"expires_at"`
			} `json:"installations"`
		}
		if err := json.Unmarshal([]byte(held.Value), &document); err != nil {
			t.Fatalf("the released installations document does not decode: %v", err)
		}
		if got := slices.Sorted(maps.Keys(document.Installations)); !slices.Equal(got, slices.Sorted(maps.Keys(ids))) {
			t.Fatalf("the released document names the installations of %v; want %v", got, slices.Sorted(maps.Keys(ids)))
		}
		for account, id := range ids {
			installation := document.Installations[account]
			if installation.InstallationID != id || installation.Token != held.Slots[requests.GitHubSlot(account)] || installation.ExpiresAt.IsZero() {
				t.Errorf("the released document's installation of %s is id %d, a token that is its slot's placeholder: %v, expiring %v; want id %d", account,
					installation.InstallationID, installation.Token == held.Slots[requests.GitHubSlot(account)], installation.ExpiresAt, id)
			}
		}
	}
}

// azureDocument checks an azure-login document a release built from metadata: the stored value's
// tenant and client ids (policytest.TypeValue's), the federated slot's placeholder, and an
// expires_at.
func azureDocument(t *testing.T, held requests.AirlockName) {
	t.Helper()
	var document struct {
		TenantID       string    `json:"tenant_id"`
		ClientID       string    `json:"client_id"`
		FederatedToken string    `json:"federated_token"`
		ExpiresAt      time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal([]byte(held.Value), &document); err != nil {
		t.Fatalf("the released azure-login document does not decode: %v", err)
	}
	if document.TenantID != "tenant" || document.ClientID != "client" || document.FederatedToken != held.Slots[requests.SlotAzureFederated] || document.ExpiresAt.IsZero() {
		t.Errorf("the released azure-login document names tenant %q and client %q, a federated token that is its slot's placeholder: %v, expiring %v; want tenant and client",
			document.TenantID, document.ClientID, document.FederatedToken == held.Slots[requests.SlotAzureFederated], document.ExpiresAt)
	}
}

// pairDocument checks AWS_PAIR's released document: its stored fields, the two that are secrets
// each its slot's placeholder, and the region as it is stored.
func pairDocument(t *testing.T, held requests.AirlockName) {
	t.Helper()
	var document map[string]string
	if err := json.Unmarshal([]byte(held.Value), &document); err != nil {
		t.Fatalf("the released key pair document does not decode: %v", err)
	}
	want := map[string]string{
		"access_key_id":     held.Slots[requests.SlotAWSAccessKeyID],
		"secret_access_key": held.Slots[requests.SlotAWSSecretAccessKey],
		"region":            "us-west-2",
	}
	if !maps.Equal(document, want) {
		t.Errorf("the released key pair document has the fields %v; want the stored ones, the two secrets each its slot's placeholder", slices.Sorted(maps.Keys(document)))
	}
}

// TestEveryAirlockValueKindHasAMetadataRow: every type a kind can take, and a stored object, has a
// row of metadataRows, so TestSlotsComeFromEachTypesMetadata holds the slots of each; the rig's
// broker has a minter and a metadata reader of each type, as cmd/cipherd's typeMinters does
// (TestTheRequestMachineCarriesTheServicesByAccount); and the session's release of each row's name behind the airlock answers its
// placeholders with no upstream asked for a credential: no token request, no revoke and no call
// at any other type's upstream. Only a row of a GitHub App type, github-app or github-app-kms,
// reads its App's installations listing, at most once, which mints nothing: the broker holds the
// listing for the rows after it.
func TestEveryAirlockValueKindHasAMetadataRow(t *testing.T) {
	t.Parallel()
	covered := map[string]bool{}
	for _, row := range metadataRows {
		covered[row.secretType] = true
	}
	for _, secretType := range append([]string{""}, policy.Types...) {
		if _, proxied := policy.WayOf(proxyrules.Kind{Ways: proxyrules.Ways}, secretType); covered[secretType] != proxied {
			t.Errorf("metadataRows has a row of type %q: %t; want one of every type a kind can take, and of a stored object", secretType, covered[secretType])
		}
	}
	r := newMintRig(t)
	m := r.machine()
	r.verifyVM(t, m)
	for _, secretType := range policy.Types {
		if m.Minters[secretType].Mint == nil || m.Minters[secretType].Metadata == nil {
			t.Errorf("the rig's broker has no minter or no metadata reader of %s", secretType)
		}
	}
	for _, row := range metadataRows {
		t.Run(row.name, func(t *testing.T) {
			grantID := r.ask(t, m, row.name)
			before, signed := r.count(), len(r.kms.Asked())
			released := r.release(t, m, grantID, row.name)
			if len(released.Names[row.name].Slots) == 0 || released.Names[row.name].Value == "" {
				t.Fatalf("the release of %s holds %+v; want its placeholders", row.name, released.Names[row.name])
			}
			r.requireMints(t, before, 0, 0, "after the session's release of "+row.name)
			if listed := r.count().since(before).listings; listed > 1 || (listed == 1 && row.secretType != policy.TypeGitHubApp && row.secretType != policy.TypeGitHubAppKMS) {
				t.Fatalf("the release of %s listed the App's installations %d times; want at most once, and only for a GitHub App type", row.name, listed)
			}
			if row.secretType == policy.TypeGitHubAppKMS && len(r.kms.Asked()) == signed {
				t.Fatalf("the release of %s had Cloud KMS sign nothing; want its first metadata read to sign the App's token, which this row's place first in metadataRows gives it", row.name)
			}
			if row.secretType == policy.TypeGoogleSession && len(r.kms.Asked()) != signed {
				t.Fatal("the Google session metadata read asked Cloud KMS to sign")
			}
		})
	}
}

// TestASlackLoginReleaseItsMetadataRefusesHandsNothing: the session's release of a slack-login
// name behind the airlock whose chain Mint refuses before it asks Slack - a seed a newer seed's
// chain retired, or a refresh a broker claimed and never finished - is refused with Mint's class
// of refusal, hands no placeholder, writes no grant.used row and leaves the chain as it was.
func TestASlackLoginReleaseItsMetadataRefusesHandsNothing(t *testing.T) {
	t.Parallel()
	r := newMintRig(t)
	m := r.machine()
	seed := fmt.Sprintf("%x", sha256.Sum256([]byte("xoxe-1-fixture")))
	chainState := func(t *testing.T) string {
		t.Helper()
		var state string
		if err := r.st.Pool.QueryRow(t.Context(), `select
			coalesce((select json_agg(c order by c.created_at)::text from slack_login_chains c where c.source='SLACK_KEY'), '')
			|| coalesce((select json_agg(s order by s.seed_digest)::text from slack_login_retired_seeds s where s.source='SLACK_KEY'), '')`).Scan(&state); err != nil {
			t.Fatalf("read the Slack login chain: %v", err)
		}
		return state
	}
	for _, tc := range []struct {
		name, chain, class string
	}{
		{"a seed a newer seed's chain retired", `insert into slack_login_retired_seeds (source, seed_digest) values ('SLACK_KEY', $1)`, "upstream"},
		{"a refresh a broker claimed and never finished", `insert into slack_login_chains (source, seed_digest, refresh_digest, created_at,
			refresh_sent_at, refresh_sent_from, refresh_claim_id) values ('SLACK_KEY', $1, $1, now(), now() - interval '3 minutes', $1, gen_random_uuid())`, "refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := r.st.Pool.Exec(t.Context(), `delete from slack_login_chains where source='SLACK_KEY'; delete from slack_login_retired_seeds where source='SLACK_KEY'`); err != nil {
				t.Fatalf("clear the Slack login chain: %v", err)
			}
			if _, err := r.st.Pool.Exec(t.Context(), tc.chain, seed); err != nil {
				t.Fatalf("store the chain: %v", err)
			}
			grantID := r.ask(t, m, "SLACK_KEY")
			uses, state := grantUses(t, r.st, grantID), chainState(t)
			release, err := m.Values(t.Context(), grantID, r.enrollmentID, requests.ReleaseCall{})
			if err == nil || release.Airlock != nil || secrets.MintErrorClass(err) != tc.class {
				t.Fatalf("the release of SLACK_KEY = %+v, %v; want refused as %s with no placeholder", release, err, tc.class)
			}
			if got := grantUses(t, r.st, grantID); got != uses {
				t.Fatalf("the refused release wrote %d grant.used rows; want none", got-uses)
			}
			if chainState(t) != state {
				t.Fatal("the refused release changed the Slack login chain; want nothing written")
			}
		})
	}
}

// TestSlotsComeFromEachTypesMetadata: the session's release of a name behind the airlock hands a
// placeholder for each slot the value of its type would fill, read from the type's metadata - the
// App's installations listing, the stored tokens of a github-installations secret, an
// azure-login value's tenant and client ids, and a stored object's own fields - and a document of
// the shape a minter writes, with each placeholder where the value's token would be. Where the
// rig's upstreams answer the proxy's read (AirlockValues), that read's slots are the release's,
// and it carries the installation identity of each slot for the installations and the bare-token
// forms, in both forms the proxy reads when it spends the slot (Installations and GitHubScopes).
func TestSlotsComeFromEachTypesMetadata(t *testing.T) {
	t.Parallel()
	r := newMintRig(t)
	m := r.machine()
	r.verifyVM(t, m)
	for _, row := range metadataRows {
		t.Run(row.name, func(t *testing.T) {
			grantID := r.ask(t, m, row.name)
			held := r.release(t, m, grantID, row.name).Names[row.name]
			if got := slices.Sorted(maps.Keys(held.Slots)); !slices.Equal(got, slices.Sorted(slices.Values(row.slots))) {
				t.Fatalf("the release of %s hands placeholders for the slots %v; want %v", row.name, got, row.slots)
			}
			for slot, placeholder := range held.Slots {
				if placeholder == "" {
					t.Fatalf("the release of %s holds no placeholder for its slot %s", row.name, slot)
				}
			}
			if row.document != nil {
				row.document(t, held)
			} else if held.Value != held.Slots[requests.SlotValue] {
				t.Errorf("the release of %s holds a value other than its one slot's placeholder", row.name)
			}
			if !row.proxyRead {
				return
			}
			values, _, err := m.AirlockValues(t.Context(), grantID)
			if err != nil {
				t.Fatalf("AirlockValues(%s): %v", row.name, err)
			}
			read := values[row.name]
			if got := slices.Sorted(maps.Keys(read.Slots)); !slices.Equal(got, slices.Sorted(slices.Values(row.slots))) {
				t.Fatalf("the proxy's read of %s fills the slots %v; want the release's %v", row.name, got, row.slots)
			}
			if !maps.Equal(read.Installations, row.installations) {
				t.Fatalf("the proxy's read of %s carries the installations %v; want %v", row.name, read.Installations, row.installations)
			}
			if want := tokenScopesOf(row.installations); !maps.Equal(read.GitHubScopes, want) {
				t.Fatalf("the proxy's read of %s carries the GitHub scopes %v; want %v", row.name, read.GitHubScopes, want)
			}
		})
	}
}

// TestAReleaseOfAnAirlockNameCallsNoMinter: a session's release of a github-app name behind the
// airlock reads the App's installations listing once and the second release hands the same
// placeholders from it. The first proxy call lists afresh and mints once. A listing
// GitHub does not answer, or answers in a form the parser cannot read, fails the release with
// nothing minted, no placeholder and no grant.used row, and the grant releases again once GitHub
// answers.
func TestAReleaseOfAnAirlockNameCallsNoMinter(t *testing.T) {
	t.Parallel()
	r := newMintRig(t)
	pod := r.pod(t)
	grantID := r.ask(t, pod.Machine, "AUTO_READ")
	before := r.count()
	first := r.release(t, pod.Machine, grantID, "AUTO_READ")
	afterFirst := r.count()
	if got, want := afterFirst.since(before), (mintCount{listings: 1}); got != want {
		t.Fatalf("the first release sent %+v; want %+v (one listing)", got, want)
	}
	second := r.release(t, pod.Machine, grantID, "AUTO_READ")
	afterSecond := r.count()
	if got := afterSecond.since(afterFirst); got != (mintCount{}) {
		t.Fatalf("the second release sent %+v; want no provider calls", got)
	}
	if !maps.Equal(first.Names["AUTO_READ"].Slots, second.Names["AUTO_READ"].Slots) {
		t.Fatal("the second release handed placeholders other than the first's")
	}
	pod.callsAtOnce(t, r.trust, second, "AUTO_READ", 1)
	if got, want := r.count().since(afterSecond), (mintCount{tokens: 1, listings: 1}); got != want {
		t.Fatalf("the first proxy call sent %+v; want %+v (one fresh listing and one token request)", got, want)
	}

	other := r.pod(t)
	for _, trouble := range []listingTrouble{listingUnavailable, listingMalformed} {
		r.listsWith(trouble)
		uses, before := grantUses(t, r.st, grantID), r.count()
		release, err := other.Values(t.Context(), grantID, r.enrollmentID, requests.ReleaseCall{})
		if err == nil || release.Airlock != nil || secrets.MintErrorClass(err) != "upstream" {
			t.Fatalf("a release whose listing failed (%d) = %+v, %v; want the upstream's failure and no placeholder", trouble, release, err)
		}
		r.requireMints(t, before, 0, 0, "after a release whose listing failed")
		if got := grantUses(t, r.st, grantID); got != uses {
			t.Fatalf("a release whose listing failed wrote %d grant.used rows; want none", got-uses)
		}
	}
	r.listsWith(listingOrdinary)
	before = r.count()
	r.release(t, other.Machine, grantID, "AUTO_READ")
	r.requireMints(t, before, 0, 0, "after the release once GitHub lists again")
}

// tokenScopesOf is each slot's installation of installations as a minter names it in
// secrets.Minted.Scopes, its account lowercased, which the proxy's read answers by slot
// (requests.AirlockSecret.GitHubScopes); nil for nil.
func tokenScopesOf(installations map[string]secrets.Installation) map[string]secrets.TokenScope {
	if installations == nil {
		return nil
	}
	scopes := make(map[string]secrets.TokenScope, len(installations))
	for slot, installation := range installations {
		scopes[slot] = secrets.TokenScope{Account: strings.ToLower(installation.Account), InstallationID: installation.ID}
	}
	return scopes
}

// TestAnAirlockGrantMintsOnceForEachPodAndGeneration: a grant costs one mint for each pod and value
// generation of it. A release mints nothing; the first calls of the grant through a pod's proxy,
// eight of them at once, cost one token request, and the calls after them none; another pod's
// first calls cost one of its own, since no pod's values reach another pod; a reread of the name
// on the first pod (proxy.Server.DropName and requests.Machine.DropScopeTokens, which the broker
// calls together for a reread that moved the value) begins that pod's next generation, which mints
// once however many calls arrive at once, and leaves the other pod's alone. Nothing is revoked: a
// token a generation stops spending lapses. A grant that ends before its first call costs no mint.
// A grant a person approved costs one mint for its calls too, after the mint and the revoke of
// Create's check before the person is asked (profile_check.go).
//
// The negative control is readRelease's mint and discard restored: the release then mints a token
// itself and gives it back, so the first count fails at one token request and one revoke where it
// wants none.
func TestAnAirlockGrantMintsOnceForEachPodAndGeneration(t *testing.T) {
	t.Parallel()
	r := newMintRig(t)
	podA, podB := r.pod(t), r.pod(t)

	before := r.count()
	grantID := r.ask(t, podA.Machine, "AUTO_READ")
	released := r.release(t, podA.Machine, grantID, "AUTO_READ")
	r.requireMints(t, before, 0, 0, "after the session's release")
	podA.callsAtOnce(t, r.trust, released, "AUTO_READ", 8)
	r.requireMints(t, before, 1, 0, "after eight first calls at once through the first pod")
	podA.callsAtOnce(t, r.trust, released, "AUTO_READ", 8)
	r.requireMints(t, before, 1, 0, "after eight more calls through the first pod")
	podB.callsAtOnce(t, r.trust, released, "AUTO_READ", 8)
	r.requireMints(t, before, 2, 0, "after eight first calls at once through the second pod")

	podA.proxy.DropName("AUTO_READ")
	podA.DropScopeTokens("AUTO_READ")
	podA.callsAtOnce(t, r.trust, released, "AUTO_READ", 8)
	r.requireMints(t, before, 3, 0, "after the first pod's next generation began and eight calls arrived at once")
	podB.callsAtOnce(t, r.trust, released, "AUTO_READ", 8)
	r.requireMints(t, before, 3, 0, "after eight more calls through the second pod, whose generation the reread on the first did not touch")

	t.Run("a grant that ends before its first call", func(t *testing.T) {
		before := r.count()
		grantID := r.ask(t, podA.Machine, "AUTO_PROOFS")
		released := r.release(t, podA.Machine, grantID, "AUTO_PROOFS")
		if err := podA.RevokeGrant(t.Context(), grantID, r.enrollmentID, nil); err != nil {
			t.Fatalf("RevokeGrant: %v", err)
		}
		_, err := podA.call(testwait.Context(t), r.trust, released.ProxyPassword, released.Names["AUTO_PROOFS"].Slots[requests.SlotValue])
		if err == nil || !strings.Contains(err.Error(), http.StatusText(http.StatusProxyAuthRequired)) {
			t.Fatalf("a call of the ended grant answered %v; want its CONNECT refused 407", err)
		}
		r.requireMints(t, before, 0, 0, "after the ended grant's release and first call")
	})

	t.Run("a request a person approves", func(t *testing.T) {
		before := r.count()
		grantID := r.ask(t, podA.Machine, "APP_PROOFS")
		r.requireMints(t, before, 1, 1, "after Create's check and the approval")
		before = r.count()
		released := r.release(t, podA.Machine, grantID, "APP_PROOFS")
		r.requireMints(t, before, 0, 0, "after the approved grant's release")
		podA.callsAtOnce(t, r.trust, released, "APP_PROOFS", 1)
		r.requireMints(t, before, 1, 0, "after the approved grant's first call")
	})
}

// TestAnAirlockCheckSendsGitHubNothing: the proxy's check of a github-app grant with no value read
// (AirlockCheck), which the watch of carried calls runs where the token it holds is spent by its
// time alone, answers the live policy version and sends GitHub nothing - no installations listing,
// no token request, no revoke - and writes no grant.used row. AirlockValues, the control, then
// mints the grant's token: one token request, so this count sees one where a check makes it.
func TestAnAirlockCheckSendsGitHubNothing(t *testing.T) {
	t.Parallel()
	r := newMintRig(t)
	pod := r.pod(t)
	grantID := r.ask(t, pod.Machine, "AUTO_READ")
	r.release(t, pod.Machine, grantID, "AUTO_READ")
	before, uses := r.count(), grantUses(t, r.st, grantID)
	for range 3 {
		if version, err := pod.AirlockCheck(t.Context(), grantID); err != nil || version != pod.PolicyVersion() {
			t.Fatalf("AirlockCheck = %q, %v; want the live policy version %q", version, err, pod.PolicyVersion())
		}
	}
	if got := r.count().since(before); got != (mintCount{}) {
		t.Fatalf("three checks sent GitHub %+v; want nothing", got)
	}
	if got := grantUses(t, r.st, grantID); got != uses {
		t.Fatalf("three checks wrote %d grant.used rows; want none", got-uses)
	}
	if _, _, err := pod.AirlockValues(t.Context(), grantID); err != nil {
		t.Fatalf("AirlockValues: %v", err)
	}
	r.requireMints(t, before, 1, 0, "after AirlockValues, the control")
}

// TestAGrantOfNamedRepositoriesMintsAtItsFirstCallAndRevokesNothing: a grant whose profile names
// repositories costs one token of each installation, in either value form, whether its first call
// comes at once or once the proxy's clock is two minutes past its release. Nothing is minted before
// that call, the next call mints nothing, and nothing is revoked at any of them. Each row has a pod
// of its own, which holds no token of the grant's scope.
func TestAGrantOfNamedRepositoriesMintsAtItsFirstCallAndRevokesNothing(t *testing.T) {
	t.Parallel()
	r := newMintRig(t)
	for _, row := range []struct {
		name, slot string
		mints      int
	}{
		{"BOTH_PROOFS", requests.GitHubSlot(standInOwner), 2},
		{"AUTO_PROOFS", requests.SlotValue, 1},
	} {
		for _, wait := range []time.Duration{0, 2 * time.Minute} {
			t.Run(row.name+", first call after "+wait.String(), func(t *testing.T) {
				fake := clocktest.New(time.Now())
				pod, before := r.podAt(t, fake), r.count()
				released := r.release(t, pod.Machine, r.ask(t, pod.Machine, row.name), row.name)
				r.requireMints(t, before, 0, 0, "after the session's release")
				fake.Set(fake.Now().Add(wait))
				r.requireMints(t, before, 0, 0, "after the wait")
				for _, call := range []string{"first", "second"} {
					status, err := pod.call(testwait.Context(t), r.trust, released.ProxyPassword, released.Names[row.name].Slots[row.slot])
					if err != nil || status != http.StatusOK {
						t.Fatalf("the %s call = %d, %v; want 200", call, status, err)
					}
					r.requireMints(t, before, row.mints, 0, "after the "+call+" call")
				}
			})
		}
	}
}

func TestAFirstCallOfNamedRepositoriesNeedsTheCommittedGeneration(t *testing.T) {
	t.Parallel()
	r := newMintRig(t)
	pod := r.pod(t)
	const name = "AUTO_PROOFS"
	grantID := r.ask(t, pod.Machine, name)
	before := r.count()
	released := r.release(t, pod.Machine, grantID, name)
	r.requireMints(t, before, 0, 0, "after the session's release")
	used := grantUses(t, r.st, grantID)
	if used != 1 {
		t.Fatalf("the session's release wrote %d grant.used rows; want one", used)
	}
	old := pod.Policy.Get()
	loader := policytest.Loader(r.local)
	loader.Configuration = *old.Configuration()
	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, pod.Policy, mintRigProfiles))
	next := policytest.Bound(t, loader, r.st, nil)
	if got, want := next.Get().Head.ProfileGeneration, old.Head.ProfileGeneration+1; got != want {
		t.Fatalf("the next policy serves generation %d; want %d", got, want)
	}
	status, err := pod.call(testwait.Context(t), r.trust, released.ProxyPassword, released.Names[name].Slots[requests.SlotValue])
	if err == nil || !strings.Contains(err.Error(), http.StatusText(http.StatusServiceUnavailable)) {
		t.Fatalf("the first call on the stale pod answered %d, %v; want its CONNECT refused 503", status, err)
	}
	r.requireMints(t, before, 0, 0, "after the stale pod refused the first call")
	if got := grantUses(t, r.st, grantID); got != used {
		t.Fatalf("the stale pod wrote %d grant.used rows; want none", got-used)
	}
	live := r.machine()
	live.Policy = next
	live.Chain = requests.NewChainVerifier(r.st, checkAudience, time.Minute, next)
	values, version, err := live.AirlockValues(t.Context(), grantID)
	if err != nil || version != next.Get().ValuesVersion() || version == old.ValuesVersion() {
		t.Fatalf("AirlockValues at the head returned version %q, %v; want %q, distinct from the old version %q", version, err, next.Get().ValuesVersion(), old.ValuesVersion())
	}
	want := map[string]secrets.Installation{requests.SlotValue: {Account: standInOwner, ID: mintRigInstallationAda}}
	value := values[name]
	if !maps.Equal(value.Installations, want) || !maps.Equal(value.GitHubScopes, tokenScopesOf(want)) {
		t.Fatalf("the first read at the head returned installations %v and scopes %v; want slot for %v", value.Installations, value.GitHubScopes, want)
	}
	r.requireMints(t, before, 1, 0, "after the first value read on a pod at the head")
	if got := grantUses(t, r.st, grantID); got != used+1 {
		t.Fatalf("the live read wrote %d more grant.used rows; want one", got-used)
	}
}
