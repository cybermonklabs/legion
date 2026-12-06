package api_test

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/projectrepos"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	preserveService         = "legion-acme-session-preserve"
	preserveOtherService    = "legion-other-session-preserve"
	preserveOrdinaryService = "ordinary-worker"
	preservePublicJob       = "system:serviceaccount:agent-sessions:session-preserve"
	preservePrivateJob      = "system:serviceaccount:legion-acme-sessions:session-preserve"
	preserveOtherJob        = "system:serviceaccount:legion-other-sessions:session-preserve"
	preserveOrdinaryJob     = "system:serviceaccount:agents:ordinary-worker"
	preservePattern         = "legion-{key}-session-preserve"
	preserveApp             = "PRESERVE_APP"
	preservePush            = "PRESERVE_PUSH"
	preserveProxy           = "PRESERVE_PUSH_PROXY"
	preserveOne             = "PRESERVE_ONE"
	preserveStored          = "PRESERVE_STORED"
)

var preservationProfiles = policytest.KindsFile(
	`{"name":"PRESERVE_PUSH","source":"PRESERVE_APP","tier":"agent","github":{"accounts":["acme","ada"],"permissions":{"contents":"write","metadata":"read"}}}`,
	`{"name":"PRESERVE_PUSH_PROXY","source":"PRESERVE_APP","tier":"agent","github":{"accounts":["acme","ada"],"permissions":{"contents":"write","metadata":"read"}},"proxy":"github"}`,
	`{"name":"PRESERVE_ONE","source":"PRESERVE_APP","tier":"agent","github":{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"contents":"write","metadata":"read"}}}`,
	`{"name":"PRESERVE_STORED","source":"PRESERVE_INSTALLATIONS","tier":"agent","github":{"accounts":["acme","ada"],"permissions":{"contents":"read","metadata":"read"}}}`,
)

// preservationConfig loads the real service bindings, including two different Job subjects bound
// to the same service. The issuer is only parsed here; newTestServerWith supplies its own verified
// issuer for the actual login/enrollment HTTP calls.
func preservationConfig(t *testing.T, setting string) (config.Config, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "signin-secret")
	if err := os.WriteFile(file, []byte("test-signin-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	bindings := strings.Join([]string{
		preserveService + "=" + preservePublicJob, preserveService + "=" + preservePrivateJob,
		preserveOtherService + "=" + preserveOtherJob, preserveOrdinaryService + "=" + preserveOrdinaryJob,
	}, " ")
	env := map[string]string{
		"BROKER_DATABASE_URL": "postgres://x", "BROKER_PUBLIC_URL": "https://broker.example",
		"BROKER_SECRETS_PREFIX":      policytest.Prefix,
		"BROKER_SECRETS_KMS_KEY_ARN": "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab",
		"BROKER_SIGNIN_ISSUER":       "https://accounts.example.com", "BROKER_SIGNIN_CLIENT_ID": "broker-client",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE": file, "BROKER_SIGNIN_DOMAIN": "example.com",
		"BROKER_K8S_OIDC_ISSUER": "https://issuer.example", "BROKER_K8S_OIDC_AUDIENCE": podAudience,
		"BROKER_SERVICES": bindings, "BROKER_SERVICE_LOGINS": bindings,
		"BROKER_SESSION_PRESERVE_SERVICES": setting,
	}
	return config.Load(func(name string) string { return env[name] })
}

type preservationRig struct {
	*testServer
	dispatch          *projectaccesstest.Server
	minting, upstream *proxyrulestest.Service
	proxyURL          string
	roots             *proxyrulestest.Authority
}

// newPreservationRig uses the actual HTTP API, verified pod accounts, real request machine and
// production GitHub minters. Only Dispatch's access answers and GitHub are stand-ins. Sources and
// profiles are untagged and broadly allowed, so the existing project/profile rules do not conceal
// a missing preservation check. Each rig has storetest's isolated database schema.
func newPreservationRig(t *testing.T, setting string) *preservationRig {
	t.Helper()
	return newPreservationRigOf(t, setting, preservationProfiles, nil)
}

// newPreservationRigOf is newPreservationRig with a particular profiles file and, optionally,
// proxy options adjusted before the proxy starts. The legacy-form test selects one token profile;
// the carried-call test supplies the proxy's clock and observes its real grant reads.
func newPreservationRigOf(t *testing.T, setting, profiles string, adjust func(*proxy.Options)) *preservationRig {
	t.Helper()
	cfg, err := preservationConfig(t, setting)
	if err != nil {
		t.Fatal(err)
	}
	r := &preservationRig{dispatch: projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"ACME":  {Visibility: "public", Resolved: []string{"acme/gadgets", "acme/joining", "acme/widgets"}, Admitted: []string{"acme/gadgets", "acme/widgets"}},
		"OTHER": {Visibility: "private", Resolved: []string{"ada/proofs"}, Admitted: []string{"ada/proofs"}},
	}, nil)}
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme": 41, "ada": 42}, DistinctTokens: true})
	r.minting, err = proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.minting.Close)
	r.minting.AnswerWith(stand.Answer)
	r.upstream, err = proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{"api.github.com"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.upstream.Close)
	r.upstream.AnswerWith(stand.Answer)
	r.roots, err = proxyrulestest.NewAuthority("preservation proxy test authority")
	if err != nil {
		t.Fatal(err)
	}
	cert, key, err := r.roots.WriteFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ca, err := proxy.NewAuthority(cert, key, proxy.AuthorityOptions{})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	r.proxyURL = "http://" + listener.Addr().String()
	var airlock atomic.Pointer[proxy.Server]
	r.testServer = newTestServerWith(t, func(d *api.Deps) {
		local := d.Machine.Secrets.(*memory.Store)
		local.Put(policytest.TypeSecret(preserveApp, policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		local.Put(policytest.TypeSecret("PRESERVE_INSTALLATIONS", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubInstallations, policytest.TypeValue(policy.TypeGitHubInstallations)))
		cur := policytest.ProfiledCurrent(t, local, profiles, preserveService, preserveOtherService, preserveOrdinaryService)
		d.Policy, d.Machine.Policy, d.MachineLogin.Policy = cur, cur, cur
		d.Enroll.ServiceLogins, d.Enroll.ServicesByAccount = cfg.ServiceLogins, cfg.ServicesByAccount
		d.Machine.ServicesByAccount = cfg.ServicesByAccount
		d.Machine.SessionPreserve = cfg.SessionPreserveServices
		d.Machine.Admitted = projectrepos.New(r.dispatch.URL, r.dispatch.Account, nil)
		d.NotifyReread = func(_ context.Context, _ string, moved []string) {
			if port := airlock.Load(); port != nil {
				for _, name := range moved {
					port.DropName(name)
				}
			}
		}
		minter := secrets.GitHubApp{Base: r.minting.URL()}
		d.Machine.Minters = map[string]requests.Minter{policy.TypeGitHubApp: minter.Mint, policy.TypeGitHubInstallations: secrets.GitHubInstallations{}.Mint}
		d.Machine.GiveBacks = map[string]requests.GiveBack{policy.TypeGitHubApp: minter.GiveBack}
		d.Machine.AirlockProxyURL, d.Machine.ProxyRoots = r.proxyURL, ca.ReleaseRoots
		d.Machine.GitHubAppFieldRequesters = strings.Join([]string{preserveService, preserveOtherService, preserveOrdinaryService}, ",")
		d.Machine.GitHubAppFieldSecrets = preserveApp
		d.LauncherLimits = &api.LauncherLimits{PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 200}, PerLogin: ratelimit.Limit{Every: time.Hour, Burst: 200}}
	})
	options := proxy.Options{Grants: r.machine, CA: ca, UpstreamRoots: r.upstream.Authority().Pool(),
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			if host != "api.github.com" {
				return nil, fmt.Errorf("this fixture resolves api.github.com alone, not %s", host)
			}
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, r.upstream.Addr())
		},
	}
	if adjust != nil {
		adjust(&options)
	}
	port := proxy.New(options)
	airlock.Store(port)
	go func() {
		if err := port.Serve(listener); err != nil && err != http.ErrServerClosed {
			t.Errorf("serve preservation proxy: %v", err)
		}
	}()
	t.Cleanup(func() { _ = port.Shutdown(testwait.Context(t)) })
	return r
}

// job logs in and self-enrolls the actual Job subject with its pod-bound projected token. No
// enrollment is inserted or service claim forged. The current account mapping must resolve the
// service, and the stored enrollment must have no person or projects.
func (r *preservationRig) job(t *testing.T, account, service string) caller {
	t.Helper()
	pod := uuid.NewString()
	launcherKey, podKey := newSigningKey(t), newSigningKey(t)
	status, body := r.tokenLogin(t, r.accountToken(t, account, pod, time.Hour), signMachineLoginRequest(t, launcherKey, r.URL, "", "preserve-job", service))
	if status != http.StatusOK {
		t.Fatalf("Job token login = %d %s", status, body)
	}
	credential := decode[wireTokenLogin](t, body).CredentialID
	status, body = r.launcher(t, launcherKey, credential, http.MethodPost, "/v1/enrollments", map[string]any{"kind": "pod", "runtime_id": pod, "thumbprint": thumbprintOf(t, podKey), "pod_token": r.podToken(t, account, pod)})
	if status != http.StatusCreated {
		t.Fatalf("Job self-enrollment = %d %s", status, body)
	}
	id := decode[wireEnrolled](t, body).EnrollmentID
	got := r.column(t, `select e.subject || ' ' || c.service || ' ' || coalesce(e.operator,'') || ' ' || cardinality(e.projects)::text from enrollments e join launcher_credentials c on c.id=e.launcher_credential_id where e.id=$1`, id)
	if !slices.Equal(got, []string{account + " " + service + "  0"}) {
		t.Fatalf("enrolled Job = %q; want verified subject %s, actual service %s, no operator or projects", got, account, service)
	}
	return caller{id, podKey}
}

func (r *preservationRig) ask(t *testing.T, c caller, name string, targets ...string) string {
	t.Helper()
	locations := make([]string, len(targets))
	for i, target := range targets {
		locations[i] = "https://github.com/" + target
	}
	signed, err := record.Sign(c.key, r.URL, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}, Locations: locations}}, "save the stopped session", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, body := r.session(t, c.key, c.id, http.MethodPost, "/v1/requests", map[string]any{"request": signed})
	answer := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || answer.State != "granted" || answer.GrantID == nil {
		t.Fatalf("request %s %v = %d %s; want an immediate grant before preservation release checks", name, targets, status, body)
	}
	return *answer.GrantID
}

func (r *preservationRig) release(t *testing.T, c caller, grant string, body any) (int, []byte) {
	t.Helper()
	return r.session(t, c.key, c.id, http.MethodPost, "/v1/grants/"+grant+"/values", body)
}

func (r *preservationRig) live(t *testing.T, grant string) {
	t.Helper()
	if got := r.column(t, `select (revoked_at is null)::text from grants where id=$1`, grant); !slices.Equal(got, []string{"true"}) {
		t.Fatalf("grant %s live = %q; a preservation refusal must leave it retryable", grant, got)
	}
}

func (r *preservationRig) refused(t *testing.T, c caller, grant, code string, status int, body any) {
	t.Helper()
	before := len(r.mints(t))
	got, raw := r.release(t, c, grant, body)
	if minted := r.mints(t)[before:]; len(minted) != 0 {
		t.Fatalf("refused preservation release made %d actual installation-token mints: %+v; response status %d; want none", len(minted), minted, got)
	}
	if answer := decode[wireError](t, raw); got != status || answer.Code != code || strings.Contains(string(raw), `"values"`) || strings.Contains(string(raw), `"airlock"`) {
		t.Fatalf("release status=%d code=%q contains_values=%t contains_airlock=%t; want %d %s with no value or placeholder", got, answer.Code, strings.Contains(string(raw), `"values"`), strings.Contains(string(raw), `"airlock"`), status, code)
	}
	r.live(t, grant)
}

func (r *preservationRig) served(t *testing.T, c caller, grant, name string, body any) wireAirlockValues {
	t.Helper()
	status, raw := r.release(t, c, grant, body)
	if status != http.StatusOK {
		t.Fatalf("release = %d %s; want 200", status, raw)
	}
	answer := decode[wireAirlockValues](t, raw)
	if name == preserveProxy {
		if answer.Airlock == nil || answer.Airlock.ProxyPassword == "" {
			t.Fatalf("no airlock in %s", raw)
		}
	} else if answer.Values[name] == "" {
		t.Fatalf("no %s value in %s", name, raw)
	}
	return answer
}

// preserveForward is an actual upstream request without its bearer value.
type preserveForward struct {
	Method, Path, AuthorizationSHA256 string
	HeldCredential                    bool
}

// preservationForwards hashes each received credential and compares it with the held one, so a
// control can report its actual forwarding observation without publishing a bearer.
func preservationForwards(seen []proxyrulestest.Request, held string) []preserveForward {
	result := make([]preserveForward, len(seen))
	for i, request := range seen {
		result[i].Method, result[i].Path = request.Method, request.Path
		authorization := request.Header.Get("Authorization")
		result[i].AuthorizationSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(authorization)))
		result[i].HeldCredential = held != "" && authorization == held
	}
	return result
}

type preserveMint struct {
	Repositories []string          `json:"repositories"`
	Permissions  map[string]string `json:"permissions"`
	path         string
}

func (r *preservationRig) mints(t *testing.T) []preserveMint {
	t.Helper()
	var result []preserveMint
	for _, seen := range r.minting.Requests() {
		if seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/access_tokens") {
			var m preserveMint
			if err := json.Unmarshal([]byte(seen.Body), &m); err != nil {
				t.Fatal(err)
			}
			m.path = seen.Path
			result = append(result, m)
		}
	}
	return result
}

func (r *preservationRig) proxyClient(t *testing.T, password string) *http.Client {
	t.Helper()
	address, err := url.Parse(r.proxyURL)
	if err != nil {
		t.Fatal(err)
	}
	address.User = url.UserPassword("job", password)
	transport := &http.Transport{Proxy: http.ProxyURL(address), TLSClientConfig: &tls.Config{RootCAs: r.roots.Pool()}}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

func (r *preservationRig) call(t *testing.T, client *http.Client, placeholder, repository string) (*http.Response, bool) {
	t.Helper()
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "https://api.github.com/repos/"+repository, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+placeholder)
	reused := false
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused }}))
	answer, err := client.Do(req)
	if err != nil {
		t.Fatalf("proxy request: %v", err)
	}
	defer answer.Body.Close()
	if _, err := io.Copy(io.Discard, answer.Body); err != nil {
		t.Fatal(err)
	}
	return answer, reused
}

func (r *preservationRig) proxyRefused(t *testing.T, client *http.Client, placeholder, repository, code string, status int) {
	t.Helper()
	before, mints := len(r.upstream.Requests()), len(r.mints(t))
	answer, _ := r.call(t, client, placeholder, repository)
	if seen := r.upstream.Requests(); len(seen) != before {
		t.Fatalf("refused preservation use started %d actual upstream requests: %+v", len(seen)-before, preservationForwards(seen[before:], ""))
	}
	if answer.StatusCode != status || answer.Header.Get("Cipher-Proxy-Code") != code || answer.Header.Get("Cipher-Proxy-Forwarded") != "false" {
		t.Fatalf("proxy = %d %v; want %d %s, not forwarded", answer.StatusCode, answer.Header, status, code)
	}
	if got := len(r.mints(t)); got != mints {
		t.Fatalf("refused preservation use minted %d tokens", got-mints)
	}
}

func preservationSlot(t *testing.T, answer wireAirlockValues) string {
	t.Helper()
	slots := answer.Airlock.Names[preserveProxy].Slots
	if len(slots) != 1 || slots[requests.SlotGitHubPrefix+"acme"] == "" {
		t.Fatalf("held slots = %v; want acme alone", slots)
	}
	return slots[requests.SlotGitHubPrefix+"acme"]
}

func (r *preservationRig) legacy(t *testing.T, c caller, repository string) (string, map[string]any) {
	t.Helper()
	return r.legacyWith(t, c, false, repository)
}

func (r *preservationRig) legacyWith(t *testing.T, c caller, readOnly bool, repositories ...string) (string, map[string]any) {
	t.Helper()
	github := map[string]any{"owner": "acme", "repositories": repositories, "read_only": readOnly}
	status, body := r.session(t, c.key, c.id, http.MethodPost, "/v1/requests", map[string]any{"request": signAgentSecretRequest(t, c.key, r.URL, "save the stopped session", preserveApp), "github_app": github})
	answer := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || answer.State != "granted" || answer.GrantID == nil {
		t.Fatalf("legacy request = %d %s; want immediate grant", status, body)
	}
	return *answer.GrantID, map[string]any{"github_app": github}
}
