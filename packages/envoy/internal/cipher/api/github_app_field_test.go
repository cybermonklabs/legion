package api_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

type oldClientBody struct {
	client, run, name string
	request, release  string
}

const signedRequestObject = "SIGNED_REQUEST_OBJECT"

var oldClientBodies = func() []oldClientBody {
	podRun := func(client, run, github string) oldClientBody {
		return oldClientBody{client, run, "LEGION_IMPLEMENT_APP",
			`{"request":"SIGNED_REQUEST_OBJECT","session_id":"example-session","github_app":` + github + `}`,
			`{"github_app":` + github + `,"command":["sh","-c","printf %s \"$LEGION_IMPLEMENT_APP\""]}`}
	}
	const readOnly, write = `{"owner":"acme","repositories":["widgets"],"read_only":true}`, `{"owner":"acme","repositories":["widgets"]}`
	var bodies []oldClientBody
	for _, client := range []string{"legion-v20.42.5", "legion-v22.16.2", "legion-envoy-v32.28.1"} {
		bodies = append(bodies, podRun(client, "pod read-only", readOnly), podRun(client, "pod write", write))
	}
	for _, box := range []struct{ run, github string }{{"box read-only", readOnly}, {"box write", write}} {
		bodies = append(bodies, oldClientBody{"legion-envoy-v32.28.1", box.run, "GITHUB_APP_ADA",
			`{"request":"SIGNED_REQUEST_OBJECT","session_id":"example-session","github_app":` + box.github + `}`,
			`{"github_app":` + box.github + `,"command":["sh","-c","printf %s \"$GITHUB_APP_ADA\""]}`})
	}
	return bodies
}()

const (
	readPermissions  = `{"actions": "read", "attestations": "read", "checks": "read", "contents": "read", "issues": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"}`
	writePermissions = `{"actions": "write", "attestations": "read", "checks": "read", "contents": "write", "issues": "write", "metadata": "read", "pull_requests": "write", "security_events": "read", "statuses": "write", "workflows": "write"}`
	adaPermissions   = `{"contents": "write", "issues": "write", "metadata": "read", "pull_requests": "write", "workflows": "write"}`
	proxyBlock       = `"proxy": "github"`
)

const (
	oldClientService = "legion-daemon"
	otherService     = "example-worker"
)

const boxPerson = "ada@example.com"

var oldClientProfiles = policytest.KindsFile(
	`{"name": "GITHUB_READ", "source": "LEGION_IMPLEMENT_APP", "tier": "agent", "github": {"accounts": ["acme", "ada", "cybermonklabs"], "permissions": `+readPermissions+`, "value": "token"}, `+proxyBlock+`}`,
	`{"name": "GITHUB_WRITE", "source": "LEGION_IMPLEMENT_APP", "tier": "agent", "requesters": ["legion-daemon", "ada@example.com"], "github": {"accounts": ["acme", "ada", "cybermonklabs"], "permissions": `+writePermissions+`, "value": "token"}, `+proxyBlock+`}`,
	`{"name": "LEGION_IMPLEMENT_APP", "requesters": ["ada@example.com"], "github": {"accounts": ["acme", "ada", "cybermonklabs"], "permissions": `+writePermissions+`, "value": "installations"}}`,
	`{"name": "LEGION_IMPLEMENT_APP_READ", "source": "LEGION_IMPLEMENT_APP", "requesters": ["ada@example.com"], "github": {"accounts": ["acme", "ada", "cybermonklabs"], "permissions": `+readPermissions+`, "value": "installations"}}`,
	`{"name": "GITHUB_APP_ADA", "requesters": ["ada@example.com"], "github": {"accounts": ["acme", "ada"], "permissions": `+adaPermissions+`, "value": "installations"}}`,
	`{"name": "GITHUB_APP_ADA_READ", "source": "GITHUB_APP_ADA", "requesters": ["ada@example.com"], "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "read", "metadata": "read"}, "value": "installations"}}`,
	`{"name": "GITHUB_APP_ADA_AGENT", "source": "GITHUB_APP_ADA", "tier": "agent", "github": {"accounts": ["acme", "ada"], "permissions": `+adaPermissions+`, "value": "token"}, `+proxyBlock+`}`,
	`{"name": "GITHUB_APPROVED", "source": "LEGION_IMPLEMENT_APP", "tier": "human", "github": {"accounts": ["acme", "ada", "cybermonklabs"], "permissions": `+writePermissions+`, "value": "token"}, `+proxyBlock+`}`,
)

// convertedAppID is the App id policytest's github-app value names, which the conversion reads
// from the stored value (policytest.TypeValue).
const convertedAppID = "123456"

// convertedSource is the policy store of a deployment that has converted, and nothing left to
// convert. Its rows are a pointer, so a test can put the rows of a later revision there and
// refresh the policy, which is the shape a person's policy change leaves.
type convertedSource struct{ rows *policyrev.Rows }

func (s convertedSource) At(context.Context, int64) (policy.CredentialPolicies, error) {
	return s.Of(1, *s.rows)
}

func (s convertedSource) Of(revision int64, _ policyrev.Rows) (policy.CredentialPolicies, error) {
	snapshot, err := cedarpolicy.NewSnapshot(revision, *s.rows)
	if err != nil {
		return nil, err
	}
	return snapshot, nil
}

func (s convertedSource) Convert(context.Context, *policy.Set) (*policyrev.PolicyChange, error) {
	return nil, nil
}

// convertedRows is the rows this deployment's one conversion writes: the real converter over the
// loader's own policy and over the two settings the github_app field used to be answered from,
// BROKER_GITHUB_APP_FIELD_REQUESTERS and BROKER_GITHUB_APP_FIELD_SECRETS, which are inputs of the
// conversion and, on a converted store, of nothing else. Each App whose owner tag names no person
// or group takes boxPerson as the owner the approved owner table gives it.
func convertedRows(t *testing.T, loader policy.Loader, requesters, secrets []string) policyrev.Rows {
	t.Helper()
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatalf("read the policy the conversion reads: %v", err)
	}
	applied := loader.ApplyProfiles(raw)
	sources, unserved := raw.GitHubAppConversionSources(loader.Configuration.Prefix, applied)
	owners, appIDs := make(map[string]string, len(sources)), make(map[string]string, len(sources))
	for name, source := range sources {
		owners[name] = source.Owner
		if policy.ConversionOwnerProblem(policy.CanonicalConversionOwner(source.Owner)) != "" {
			owners[name] = boxPerson
		}
		if unserved[name] == "" {
			appIDs[name] = convertedAppID
		}
	}
	change, err := cedarconvert.Convert(cedarconvert.Inputs{
		Set: applied, Profiles: loader.Profiles, Sources: sources, Owners: owners, Unserved: unserved, AppIDs: appIDs,
		Legacy: config.LegacyGitHubInputs{FieldRequesters: requesters, FieldSecrets: secrets},
	})
	if err != nil {
		t.Fatalf("convert this deployment's GitHub Apps: %v", err)
	}
	return change.Put
}

type gitHubAppFieldServer struct {
	*testServer
	mu     sync.Mutex
	minted []secrets.MintRequest
	// loader and rows are this deployment's policy and the rows its conversion left, which
	// TestTakingAnAppsFieldPermitAwayRefusesItsReleases converts again without them
	// (convertedWithout). A deployment before its conversion (newUnconvertedGitHubAppFieldServer)
	// has neither.
	loader policy.Loader
	rows   *policyrev.Rows
}

// rollPolicy gives d a policy of the next profile generation: file over the server's own secrets,
// services registered, with change made to its configuration.
func rollPolicy(t *testing.T, d *api.Deps, file string, change func(*policy.Configuration), services ...string) {
	t.Helper()
	loader := policytest.Loader(d.Machine.Secrets.(*memory.Store), services...)
	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, d.Machine.Policy, file), services...)
	change(&loader.Configuration)
	cur := policytest.Bound(t, loader, d.Machine.Store, nil)
	d.Policy, d.Machine.Policy, d.MachineLogin.Policy = cur, cur, cur
}

// newGitHubAppFieldServer is the deployment whose earlier broker answered the field for the
// service whose pods run a released client and for the person whose box runs one
// (BROKER_GITHUB_APP_FIELD_REQUESTERS), over the two stored Apps it handed over raw
// (BROKER_GITHUB_APP_FIELD_SECRETS), and whose conversion turned both lists into app-field
// permits. A caller no permit admits is answered no field but for its own App, which
// TestTheOldBodyIsAnsweredForNoRequesterTheDeploymentDoesNotName holds, and an App no permit
// names is refused, which TestAnAppTheDeploymentDoesNotNameIsRefused holds.
func newGitHubAppFieldServer(t *testing.T, off bool) *gitHubAppFieldServer {
	t.Helper()
	return newGitHubAppFieldServerOf(t, off, []string{oldClientService, boxPerson}, []string{"LEGION_IMPLEMENT_APP", "GITHUB_APP_ADA"})
}

func newGitHubAppFieldServerOf(t *testing.T, off bool, requesters, secrets []string) *gitHubAppFieldServer {
	t.Helper()
	s := &gitHubAppFieldServer{rows: &policyrev.Rows{}}
	s.testServer = newTestServerWith(t, func(d *api.Deps) {
		local := d.Machine.Secrets.(*memory.Store)
		shared := policytest.TypeSecret("LEGION_IMPLEMENT_APP", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		shared.Tags[policy.TagGitHubOwners] = policytest.FixtureGitHubOwners + " cybermonklabs"
		local.Put(shared)
		local.Put(policytest.TypeSecret("GITHUB_APP_ADA", boxPerson, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		s.loader = policytest.Loader(local, oldClientService, otherService)
		s.loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, d.Machine.Policy, oldClientProfiles), oldClientService, otherService)
		s.loader.Configuration.GitHubAppFieldOff = off
		*s.rows = convertedRows(t, s.loader, requesters, secrets)
		s.loader.Policies = convertedSource{rows: s.rows}
		cur := policytest.Bound(t, s.loader, d.Machine.Store, nil)
		d.Policy, d.Machine.Policy, d.MachineLogin.Policy = cur, cur, cur
		d.Machine.ServicesByAccount = map[string]string{workerAccount: oldClientService, otherAccount: otherService}
		d.Machine.AirlockProxyURL = "http://airlock.example:3128"
		d.Machine.ProxyRoots = func() string { return "the airlock's authority" }
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: s.mint, Metadata: s.metadata}}
	})
	return s
}

// newUnconvertedGitHubAppFieldServer is newGitHubAppFieldServer's deployment before its
// conversion, as the release before this one served it: it reads no policy store, so the set it
// serves is unconverted, and the field is answered from the two settings alone. It fails t unless
// that set is unconverted.
func newUnconvertedGitHubAppFieldServer(t *testing.T, off bool) *gitHubAppFieldServer {
	t.Helper()
	// BROKER_GITHUB_APP_FIELD_REQUESTERS: the deployment's own list, the service whose pods
	// run a released client and the person whose box runs one. A caller it does not name is
	// answered no field but for their own App, which
	// TestTheOldBodyIsAnsweredForNoRequesterTheDeploymentDoesNotName holds; with no list at
	// all the broker answers no service.
	// BROKER_GITHUB_APP_FIELD_SECRETS: the stored Apps this deployment's earlier broker
	// handed over raw. An App outside it is refused, which
	// TestAnAppTheDeploymentDoesNotNameIsRefused holds.
	return newUnconvertedGitHubAppFieldServerOf(t, off, []string{oldClientService, boxPerson}, []string{"LEGION_IMPLEMENT_APP", "GITHUB_APP_ADA"})
}

func newUnconvertedGitHubAppFieldServerOf(t *testing.T, off bool, requesters, secrets []string) *gitHubAppFieldServer {
	t.Helper()
	s := &gitHubAppFieldServer{}
	s.testServer = newTestServerWith(t, func(d *api.Deps) {
		local := d.Machine.Secrets.(*memory.Store)
		shared := policytest.TypeSecret("LEGION_IMPLEMENT_APP", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		shared.Tags[policy.TagGitHubOwners] = policytest.FixtureGitHubOwners + " cybermonklabs"
		local.Put(shared)
		local.Put(policytest.TypeSecret("GITHUB_APP_ADA", boxPerson, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		rollPolicy(t, d, oldClientProfiles, func(c *policy.Configuration) {
			c.GitHubAppFieldOff = off
			c.GitHubAppFieldRequesters = requesters
			c.GitHubAppFieldSecrets = secrets
		}, oldClientService, otherService)
		d.Machine.ServicesByAccount = map[string]string{workerAccount: oldClientService, otherAccount: otherService}
		d.Machine.AirlockProxyURL = "http://airlock.example:3128"
		d.Machine.ProxyRoots = func() string { return "the airlock's authority" }
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: s.mint, Metadata: s.metadata}}
	})
	if !s.machine.Policy.Get().Unconverted() {
		t.Fatal("the deployment serves a converted set; want the unconverted one, whose field the two settings answer")
	}
	return s
}

// handOver moves the server's Machine to the next profile generation, whose
// BROKER_GITHUB_APP_FIELD_SECRETS is names and nothing else of whose policy changes.
func (s *gitHubAppFieldServer) handOver(t *testing.T, names ...string) {
	t.Helper()
	loader := policytest.Loader(s.Secrets)
	loader.Configuration = *s.machine.Policy.Get().Configuration()
	loader.Configuration.GitHubAppFieldSecrets = names
	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, s.machine.Policy, oldClientProfiles), loader.Configuration.RegisteredServices...)
	s.machine.Policy = policytest.Bound(t, loader, s.Store, nil)
}

// fieldSide is one side of this deployment's conversion that a test of the field runs on. On the
// converted side its app-field permits answer the field. On the unconverted side the broker answers
// it from BROKER_GITHUB_APP_FIELD_REQUESTERS and BROKER_GITHUB_APP_FIELD_SECRETS, and must answer
// exactly as the release before this one did.
type fieldSide struct {
	name      string
	converted bool
	server    func(t *testing.T, off bool) *gitHubAppFieldServer
	serverOf  func(t *testing.T, off bool, requesters, secrets []string) *gitHubAppFieldServer
}

var fieldSides = []fieldSide{
	{"converted", true, newGitHubAppFieldServer, newGitHubAppFieldServerOf},
	{"unconverted", false, newUnconvertedGitHubAppFieldServer, newUnconvertedGitHubAppFieldServerOf},
}

// onBothSides runs test once on each side, in parallel.
func onBothSides(t *testing.T, test func(t *testing.T, side fieldSide)) {
	t.Helper()
	for _, side := range fieldSides {
		t.Run(side.name, func(t *testing.T) {
			t.Parallel()
			test(t, side)
		})
	}
}

// refuses reports whether message is this side's refusal of the field for why: on the converted
// side a refusal that names why, and on the unconverted side the whole refusal of the release
// before this one, ErrGitHubAppFieldRefused's text with why after it.
func (side fieldSide) refuses(message, why string) bool {
	if side.converted {
		return strings.Contains(message, why)
	}
	return message == gitHubAppFieldRemoved+" ("+why+")"
}

// refusesRequester reports whether message is this side's refusal of the field for a caller the
// deployment does not answer it for, asking for app: the app-field policy the caller has none of
// once converted, and BROKER_GITHUB_APP_FIELD_REQUESTERS before.
func (side fieldSide) refusesRequester(message, app string) bool {
	if side.converted {
		return side.refuses(message, "no app-field policy of "+app)
	}
	return side.refuses(message, "this requester is served no github_app field: BROKER_GITHUB_APP_FIELD_REQUESTERS does not name it and it does not own "+app)
}

// refusesApp reports whether message is this side's refusal of the field for app, an App the
// deployment does not let leave the airlock: the app-field policy the conversion wrote none of
// once converted, and BROKER_GITHUB_APP_FIELD_SECRETS before.
func (side fieldSide) refusesApp(message, app string) bool {
	if side.converted {
		return side.refuses(message, "no app-field policy of "+app)
	}
	return side.refuses(message, "BROKER_GITHUB_APP_FIELD_SECRETS does not name "+app+", so no release of it is handed over outside the airlock")
}

func (s *gitHubAppFieldServer) mint(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
	s.mu.Lock()
	s.minted = append(s.minted, req)
	s.mu.Unlock()
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if req.GitHub.Value == githubname.ValueToken {
		return secrets.Minted{Value: "ghs_fixture_" + req.GitHub.Accounts[0], Expires: expires}, nil
	}
	installations := map[string]any{}
	for i, account := range req.GitHub.Accounts {
		installations[account] = map[string]any{"installation_id": 7 + i, "token": "ghs_fixture_" + account, "expires_at": expires.Format(time.RFC3339)}
	}
	value, err := json.Marshal(map[string]any{"installations": installations})
	return secrets.Minted{Value: string(value), Expires: expires}, err
}

func (s *gitHubAppFieldServer) metadata(_ context.Context, req secrets.MintRequest) (secrets.Metadata, error) {
	var installations []secrets.Installation
	for i, account := range req.GitHub.Accounts {
		installations = append(installations, secrets.Installation{Account: account, ID: int64(7 + i)})
	}
	return secrets.Metadata{Installations: installations, Accounts: req.GitHub.Accounts, CheckMints: len(req.GitHub.Repositories) > 0}, nil
}
func (s *gitHubAppFieldServer) take() []secrets.MintRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	minted := s.minted
	s.minted = nil
	return minted
}

type caller struct {
	id  string
	key *ecdsa.PrivateKey
}

func (s *gitHubAppFieldServer) legionPod(t *testing.T, claim, session string) caller {
	t.Helper()
	return s.servicePod(t, oldClientService, workerAccount, claim, session)
}

func (s *gitHubAppFieldServer) servicePod(t *testing.T, service, account, claim, session string) caller {
	t.Helper()
	ctx := context.Background()
	key := newSigningKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	credentialID := uuid.New()
	if _, err := s.Store.Pool.Exec(ctx, `insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,'cluster.example',$3,'{}'::jsonb, now() + interval '30 days')`, credentialID, service, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if _, err := s.Store.Pool.Exec(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, subject, launcher_credential_id, lease_expires_at, claim, session_id)
		values ($1,'pod',$2,$3,$4,$5, now() + interval '1 hour', nullif($6,''), nullif($7,''))`, id, uuid.NewString(), thumbprint, account, credentialID, claim, session); err != nil {
		t.Fatal(err)
	}
	return caller{id, key}
}

func (s *gitHubAppFieldServer) box(t *testing.T, person string) caller {
	t.Helper()
	id, key := s.newSessionEnrollment(t, "box-"+uuid.NewString(), person)
	return caller{id, key}
}

func (s *gitHubAppFieldServer) create(t *testing.T, c caller, name, body string) (int, []byte) {
	t.Helper()
	signed := signAgentSecretRequest(t, c.key, s.URL, "", name)
	return s.session(t, c.key, c.id, http.MethodPost, "/v1/requests", json.RawMessage(strings.Replace(body, signedRequestObject, signed, 1)))
}

func (s *gitHubAppFieldServer) release(t *testing.T, c caller, grantID, body string) (int, []byte) {
	t.Helper()
	return s.session(t, c.key, c.id, http.MethodPost, "/v1/grants/"+grantID+"/values", json.RawMessage(body))
}

func (s *gitHubAppFieldServer) grantedName(t *testing.T, requestID string) string {
	t.Helper()
	names := s.column(t, `select name from request_secrets where request_id=$1`, requestID)
	if len(names) != 1 {
		t.Fatalf("request %s recorded %v, want one name", requestID, names)
	}
	return names[0]
}

func bodyOf(t *testing.T, run string) oldClientBody {
	t.Helper()
	for _, body := range oldClientBodies {
		if body.run == run {
			return body
		}
	}
	t.Fatalf("no captured body of the run %q", run)
	return oldClientBody{}
}

type oldReleaseAnswer struct {
	Values    map[string]string `json:"values"`
	GitHubApp json.RawMessage   `json:"github_app"`
	Airlock   json.RawMessage   `json:"airlock"`
	Locations []string          `json:"locations"`
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestOldClientBodiesAreAnsweredAsBefore(t *testing.T) {
	for _, side := range fieldSides {
		t.Run(side.name, func(t *testing.T) { oldClientBodiesAreAnsweredAsBefore(t, side) })
	}
}

// oldClientBodiesAreAnsweredAsBefore is TestOldClientBodiesAreAnsweredAsBefore on side: before the
// conversion the two settings answer every captured body, and after it the app-field permits do.
func oldClientBodiesAreAnsweredAsBefore(t *testing.T, side fieldSide) {
	s := side.server(t, false)
	logged := policytest.CaptureLog(t)
	requesters := map[string]func() caller{
		"issue pod":   func() caller { return s.legionPod(t, "claim-"+uuid.NewString(), "") },
		"session pod": func() caller { return s.legionPod(t, "", "session-"+uuid.NewString()) },
		"box":         func() caller { return s.box(t, boxPerson) },
	}
	for _, body := range oldClientBodies {
		kinds := []string{"issue pod", "session pod"}
		if strings.HasPrefix(body.run, "box") {
			kinds = []string{"box"}
		}
		for _, kind := range kinds {
			t.Run(body.client+", "+body.run+", "+kind, func(t *testing.T) {
				c := requesters[kind]()
				status, raw := s.create(t, c, body.name, body.request)
				created := decode[wireCreateRequestResponse](t, raw)
				if status != http.StatusOK || created.State != "granted" || created.GrantID == nil {
					t.Fatalf("POST /v1/requests = %d %s, want an automatic grant", status, raw)
				}
				served := s.grantedName(t, created.RequestID)
				want := map[string]string{"pod read-only": "GITHUB_READ", "pod write": "GITHUB_WRITE", "box read-only": "GITHUB_APP_ADA", "box write": "GITHUB_APP_ADA"}[body.run]
				if served != want {
					t.Fatalf("the old body was served as %s, want %s", served, want)
				}
				s.take()

				status, raw = s.release(t, c, *created.GrantID, body.release)
				if status != http.StatusOK {
					t.Fatalf("POST values = %d %s, want 200", status, raw)
				}
				answer := decode[oldReleaseAnswer](t, raw)
				var asked struct {
					GitHubApp json.RawMessage `json:"github_app"`
				}
				if err := json.Unmarshal([]byte(body.release), &asked); err != nil {
					t.Fatal(err)
				}
				if string(answer.GitHubApp) != string(asked.GitHubApp) {
					t.Fatalf("the answer's github_app is %s, want the one asked for, %s: the client refuses any other", answer.GitHubApp, asked.GitHubApp)
				}
				if answer.Airlock != nil || answer.Locations != nil || !slices.Equal(slices.Sorted(maps.Keys(answer.Values)), []string{body.name}) {
					t.Fatalf("the answer is %s, want the one value %s and no airlock or locations", raw, body.name)
				}
				var value struct {
					Installations map[string]struct {
						InstallationID *int64 `json:"installation_id"`
						Token          string `json:"token"`
						ExpiresAt      string `json:"expires_at"`
					} `json:"installations"`
				}
				if err := json.Unmarshal([]byte(answer.Values[body.name]), &value); err != nil || len(value.Installations) != 1 {
					t.Fatalf("%s = %s, want the installations object of one account", body.name, answer.Values[body.name])
				}
				if one := value.Installations["acme"]; one.InstallationID == nil || one.Token != "ghs_fixture_acme" || one.ExpiresAt == "" {
					t.Fatalf("%s = %s, want acme's installation, token and expiry", body.name, answer.Values[body.name])
				}

				minted := s.take()
				if len(minted) != 1 {
					t.Fatalf("the release minted %d times, want once", len(minted))
				}
				scope := minted[0].GitHub
				if minted[0].Name != want || !slices.Equal(scope.Accounts, []string{"acme"}) || !slices.Equal(scope.Repositories, []string{"acme/widgets"}) || scope.Value != githubname.ValueInstallations {
					t.Fatalf("the mint was %s for %+v, want %s narrowed to acme/widgets in the installations form", minted[0].Name, scope, want)
				}
				wantPermissions := map[string]string{}
				switch body.run {
				case "pod read-only":
					wantPermissions = map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"}
				case "box read-only":
					wantPermissions = map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read"}
				case "pod write":
					json.Unmarshal([]byte(writePermissions), &wantPermissions)
				case "box write":
					json.Unmarshal([]byte(adaPermissions), &wantPermissions)
				}
				if !maps.Equal(scope.Permissions, wantPermissions) {
					t.Fatalf("the mint asked for %v, want %v", scope.Permissions, wantPermissions)
				}
			})
		}
	}
	for _, line := range []string{
		"broker: answered the github_app field of an earlier agent-secrets at=request name=LEGION_IMPLEMENT_APP profile=GITHUB_READ",
		"broker: answered the github_app field of an earlier agent-secrets at=release name=LEGION_IMPLEMENT_APP profile=GITHUB_WRITE",
		"broker: answered the github_app field of an earlier agent-secrets at=request name=GITHUB_APP_ADA profile=GITHUB_APP_ADA",
	} {
		if !strings.Contains(logged.String(), line) {
			t.Errorf("the log holds no line %q:\n%s", line, logged)
		}
	}
	var answered strings.Builder
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, requests.GitHubAppFieldAnsweredMessage) {
			answered.WriteString(line)
		}
	}
	if !strings.Contains(answered.String(), " service=legion-daemon ") || !strings.Contains(answered.String(), "person=ada@example.com") ||
		!strings.Contains(answered.String(), "owner=acme repositories=[widgets] read_only=true") {
		t.Errorf("the answered lines do not name the requester and the narrowing:\n%s", logged)
	}
}

// If this test fails because it is brittle, delete it.
func TestOldClientBodiesAreRefusedWhenTheSettingIsOff(t *testing.T) {
	t.Parallel()
	onBothSides(t, oldClientBodiesAreRefusedWhenTheSettingIsOff)
}

// oldClientBodiesAreRefusedWhenTheSettingIsOff is TestOldClientBodiesAreRefusedWhenTheSettingIsOff
// on side.
func oldClientBodiesAreRefusedWhenTheSettingIsOff(t *testing.T, side fieldSide) {
	s := side.server(t, true)
	refused := func(t *testing.T, what string, status int, raw []byte) {
		t.Helper()
		if reply := decode[wireError](t, raw); status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || reply.Error != gitHubAppFieldRemoved || strings.Contains(string(raw), `"values"`) {
			t.Fatalf("%s = %d %s, want 400 GITHUB_APP_FIELD_REMOVED with the message of a broker before the answer", what, status, raw)
		}
	}
	for _, tc := range []struct {
		kind    string
		caller  func() caller
		name    string
		profile string
	}{
		{"issue pod", func() caller { return s.legionPod(t, "claim-off-"+uuid.NewString(), "") }, "LEGION_IMPLEMENT_APP", "GITHUB_READ"},
		{"session pod", func() caller { return s.legionPod(t, "", "session-off-"+uuid.NewString()) }, "LEGION_IMPLEMENT_APP", "GITHUB_READ"},
		{"box", func() caller { return s.box(t, boxPerson) }, "GITHUB_APP_ADA", "GITHUB_APP_ADA_AGENT"},
	} {
		for _, body := range oldClientBodies {
			if body.name != tc.name {
				continue
			}
			t.Run(tc.kind+", create, "+body.client+", "+body.run, func(t *testing.T) {
				status, raw := s.create(t, tc.caller(), body.name, body.request)
				refused(t, "POST /v1/requests", status, raw)
			})
		}
		t.Run(tc.kind+", release", func(t *testing.T) {
			c := tc.caller()
			created := s.requestTargeted(t, c, tc.profile, "https://github.com/acme/widgets")
			s.take()
			status, raw := s.release(t, c, *created.GrantID, oldClientBodies[0].release)
			refused(t, "POST values", status, raw)
			if minted := s.take(); len(minted) != 0 {
				t.Fatalf("the refused release minted %d times, want none", len(minted))
			}
		})
	}
	if rows := s.column(t, `select id::text from requests where id in (select request_id from request_secrets where github_app_field)`); len(rows) != 0 {
		t.Fatalf("the refused bodies wrote %d narrowed requests, want none", len(rows))
	}
}

// If this test fails because it is brittle, delete it.
func TestTheOldBodyIsAnsweredForNoRequesterTheDeploymentDoesNotName(t *testing.T) {
	t.Parallel()
	onBothSides(t, theOldBodyIsAnsweredForNoRequesterTheDeploymentDoesNotName)
}

// theOldBodyIsAnsweredForNoRequesterTheDeploymentDoesNotName is
// TestTheOldBodyIsAnsweredForNoRequesterTheDeploymentDoesNotName on side. Before the conversion the
// refusal names BROKER_GITHUB_APP_FIELD_REQUESTERS in the whole words of the release before this
// one, and after it the app-field policy the caller has none of.
func theOldBodyIsAnsweredForNoRequesterTheDeploymentDoesNotName(t *testing.T, side fieldSide) {
	s := side.server(t, false)
	other := s.servicePod(t, otherService, otherAccount, "claim-other", "")
	stranger := s.box(t, "bob@example.com")
	for _, tc := range []struct {
		what string
		c    caller
		name string
	}{
		{"a pod of another service, the shared App", other, "LEGION_IMPLEMENT_APP"},
		{"a pod of another service, a person's App", other, "GITHUB_APP_ADA"},
		{"another person's box, the shared App", stranger, "LEGION_IMPLEMENT_APP"},
		{"another person's box, a person's App", stranger, "GITHUB_APP_ADA"},
	} {
		body := bodyOf(t, "pod write")
		if tc.name == "GITHUB_APP_ADA" {
			body = bodyOf(t, "box write")
		}
		status, raw := s.create(t, tc.c, tc.name, body.request)
		reply := decode[wireError](t, raw)
		if status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || !side.refusesRequester(reply.Error, tc.name) {
			t.Errorf("%s: POST /v1/requests = %d %s, want the %s deployment's 400 GITHUB_APP_FIELD_REMOVED for a requester it answers no field for", tc.what, status, raw, side.name)
		}
	}
	if minted := s.take(); len(minted) != 0 {
		t.Fatalf("the minter ran %d times for refused bodies, want none", len(minted))
	}
	for _, tc := range []struct {
		what    string
		c       caller
		profile string
	}{
		{"a pod of another service", other, "GITHUB_READ"},
		{"another person's box", stranger, "GITHUB_READ"},
	} {
		created := s.requestTargeted(t, tc.c, tc.profile, "https://github.com/acme/widgets")
		status, raw := s.session(t, tc.c.key, tc.c.id, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", nil)
		answer := decode[struct {
			Values  map[string]string `json:"values"`
			Airlock *struct {
				Names map[string]json.RawMessage `json:"names"`
			} `json:"airlock"`
		}](t, raw)
		if status != http.StatusOK || len(answer.Values) != 0 || answer.Airlock == nil || answer.Airlock.Names[tc.profile] == nil {
			t.Errorf("%s: its own --target release = %d %s, want %s behind the airlock", tc.what, status, raw, tc.profile)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAGitHubAppFieldReleasesNoTargetGrant(t *testing.T) {
	t.Parallel()
	onBothSides(t, aGitHubAppFieldReleasesNoTargetGrant)
}

// aGitHubAppFieldReleasesNoTargetGrant is TestAGitHubAppFieldReleasesNoTargetGrant on side.
func aGitHubAppFieldReleasesNoTargetGrant(t *testing.T, side fieldSide) {
	s := side.server(t, false)
	pod := s.legionPod(t, "claim-no-steal", "")
	automatic := s.requestTargeted(t, pod, "GITHUB_READ", "https://github.com/acme/widgets")

	details := []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: "GITHUB_APPROVED", Actions: []string{"inject"}, Locations: []string{"https://github.com/acme/widgets"}}}
	signed, err := record.Sign(pod.key, s.URL, details, "write to a repository", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, raw := s.session(t, pod.key, pod.id, http.MethodPost, "/v1/requests", map[string]any{"request": signed})
	pending := decode[wireCreateRequestResponse](t, raw)
	if status != http.StatusOK || pending.State != "pending" || pending.RecordID == nil {
		t.Fatalf("POST /v1/requests for GITHUB_APPROVED = %d %s, want a pending request", status, raw)
	}
	s.decide(t, boxPerson, *pending.RecordID, true)
	approved := s.grantOf(t, pending.RequestID)
	s.take()

	for _, tc := range []struct {
		what  string
		grant string
	}{
		{"an automatic --target grant", *automatic.GrantID},
		{"a --target grant a person approved", approved},
	} {
		status, raw := s.release(t, pod, tc.grant, oldClientBodies[0].release)
		reply := decode[wireError](t, raw)
		if status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || strings.Contains(string(raw), `"values"`) {
			t.Errorf("%s released with a github_app field = %d %s, want 400 GITHUB_APP_FIELD_REMOVED and no value", tc.what, status, raw)
		}
		if minted := s.take(); len(minted) != 0 {
			t.Errorf("%s: the refused release minted %d times, want none", tc.what, len(minted))
		}
		status, raw = s.session(t, pod.key, pod.id, http.MethodPost, "/v1/grants/"+tc.grant+"/values", nil)
		if answer := decode[oldReleaseAnswer](t, raw); status != http.StatusOK || answer.Airlock == nil || len(answer.Values) != 0 {
			t.Errorf("%s: its own release after the refusal = %d %s, want the name behind the airlock", tc.what, status, raw)
		}
		s.take()
	}
}

// If this test fails because it is brittle, delete it.
func TestANarrowedGrantIsReleasedOnlyThroughItsField(t *testing.T) {
	t.Parallel()
	onBothSides(t, aNarrowedGrantIsReleasedOnlyThroughItsField)
}

// aNarrowedGrantIsReleasedOnlyThroughItsField is TestANarrowedGrantIsReleasedOnlyThroughItsField on
// side.
func aNarrowedGrantIsReleasedOnlyThroughItsField(t *testing.T, side fieldSide) {
	s := side.server(t, false)
	pod := s.legionPod(t, "claim-one-way", "")
	readOnly, write := oldClientBodies[0], oldClientBodies[1]
	status, raw := s.create(t, pod, readOnly.name, readOnly.request)
	created := decode[wireCreateRequestResponse](t, raw)
	if status != http.StatusOK || created.GrantID == nil {
		t.Fatalf("POST /v1/requests = %d %s, want a grant", status, raw)
	}
	s.take()
	for _, tc := range []struct {
		what string
		body any
	}{
		{"with no github_app field", nil},
		{"with the field's read_only changed", json.RawMessage(write.release)},
	} {
		status, raw := s.session(t, pod.key, pod.id, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", tc.body)
		reply := decode[wireError](t, raw)
		if status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || strings.Contains(string(raw), `"values"`) {
			t.Errorf("the narrowed grant released %s = %d %s, want 400 GITHUB_APP_FIELD_REMOVED and no value", tc.what, status, raw)
		}
		if minted := s.take(); len(minted) != 0 {
			t.Errorf("released %s: the minter ran %d times, want none", tc.what, len(minted))
		}
	}
	status, raw = s.release(t, pod, *created.GrantID, readOnly.release)
	if status != http.StatusOK {
		t.Fatalf("the narrowed grant released with its own field = %d %s, want 200", status, raw)
	}
	readSet := map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"}
	if minted := s.take(); len(minted) != 1 || !maps.Equal(minted[0].GitHub.Permissions, readSet) {
		t.Fatalf("the mint was %+v, want the read-only cut %v", minted, readSet)
	}
}

func TestNeitherFormReusesTheOthersGrant(t *testing.T) {
	t.Parallel()
	onBothSides(t, neitherFormReusesTheOthersGrant)
}

// neitherFormReusesTheOthersGrant is TestNeitherFormReusesTheOthersGrant on side.
func neitherFormReusesTheOthersGrant(t *testing.T, side fieldSide) {
	s := side.server(t, false)
	pod := s.legionPod(t, "claim-no-reuse", "")
	body := oldClientBodies[1]
	status, raw := s.create(t, pod, body.name, body.request)
	narrowed := decode[wireCreateRequestResponse](t, raw)
	if status != http.StatusOK || narrowed.GrantID == nil {
		t.Fatalf("POST /v1/requests = %d %s, want a grant", status, raw)
	}
	targeted := s.requestTargeted(t, pod, "GITHUB_WRITE", "https://github.com/acme/widgets")
	if targeted.Coalesced || *targeted.GrantID == *narrowed.GrantID {
		t.Fatalf("the --target request took the narrowed grant %s", *narrowed.GrantID)
	}
	status, raw = s.create(t, pod, body.name, body.request)
	again := decode[wireCreateRequestResponse](t, raw)
	if status != http.StatusOK || again.GrantID == nil || *again.GrantID == *targeted.GrantID {
		t.Fatalf("the narrowed request = %d %s; it must not take the --target grant %s", status, raw, *targeted.GrantID)
	}
	if *again.GrantID != *narrowed.GrantID {
		t.Errorf("the narrowed request got grant %s, want its own kind's live grant %s", *again.GrantID, *narrowed.GrantID)
	}
}

func (s *gitHubAppFieldServer) requestTargeted(t *testing.T, c caller, name string, locations ...string) wireCreateRequestResponse {
	t.Helper()
	details := []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}, Locations: locations}}
	signed, err := record.Sign(c.key, s.URL, details, "read a repository", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, raw := s.session(t, c.key, c.id, http.MethodPost, "/v1/requests", map[string]any{"request": signed})
	created := decode[wireCreateRequestResponse](t, raw)
	if status != http.StatusOK || created.State != "granted" || created.GrantID == nil {
		t.Fatalf("POST /v1/requests for %s at %v = %d %s, want an automatic grant", name, locations, status, raw)
	}
	return created
}

// If this test fails because it is brittle, delete it.
func TestATargetRequestIsTheSameWithTheFieldOnAndOff(t *testing.T) {
	t.Parallel()
	onBothSides(t, aTargetRequestIsTheSameWithTheFieldOnAndOff)
}

// aTargetRequestIsTheSameWithTheFieldOnAndOff is TestATargetRequestIsTheSameWithTheFieldOnAndOff
// on side.
func aTargetRequestIsTheSameWithTheFieldOnAndOff(t *testing.T, side fieldSide) {
	for _, off := range []bool{false, true} {
		s := side.server(t, off)
		pod := s.legionPod(t, "claim-target", "")
		created := s.requestTargeted(t, pod, "GITHUB_READ", "https://github.com/acme/widgets")
		s.take()
		status, raw := s.session(t, pod.key, pod.id, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", nil)
		answer := decode[struct {
			Values    map[string]string `json:"values"`
			Locations []string          `json:"locations"`
			Airlock   *struct {
				Names map[string]json.RawMessage `json:"names"`
			} `json:"airlock"`
			GitHubApp json.RawMessage `json:"github_app"`
		}](t, raw)
		if status != http.StatusOK || len(answer.Values) != 0 || answer.Airlock == nil || answer.Airlock.Names["GITHUB_READ"] == nil ||
			!slices.Equal(answer.Locations, []string{"https://github.com/acme/widgets"}) || answer.GitHubApp != nil {
			t.Fatalf("off=%v: POST values = %d %s, want GITHUB_READ behind the airlock at acme/widgets", off, status, raw)
		}
		minted := s.take()
		if len(minted) != 1 || minted[0].GitHub.Value != githubname.ValueToken || !slices.Equal(minted[0].GitHub.Repositories, []string{"acme/widgets"}) || len(minted[0].GitHub.Permissions) != 8 {
			t.Fatalf("off=%v: the mint was %+v, want GITHUB_READ's bare token of acme/widgets with its eight permissions", off, minted)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheOldBodyKeepsTheProfilesRefusals(t *testing.T) {
	t.Parallel()
	onBothSides(t, theOldBodyKeepsTheProfilesRefusals)
}

// theOldBodyKeepsTheProfilesRefusals is TestTheOldBodyKeepsTheProfilesRefusals on side. Before the
// conversion BROKER_GITHUB_APP_FIELD_SECRETS names WORKER_TOKEN as well, as the release before this
// one's test had it, so the refusal of WORKER_TOKEN is the profiles file's and not the setting's,
// and each refusal is that release's in its whole words.
func theOldBodyKeepsTheProfilesRefusals(t *testing.T, side fieldSide) {
	s := side.server(t, false)
	if !side.converted {
		s.handOver(t, "LEGION_IMPLEMENT_APP", "GITHUB_APP_ADA", "WORKER_TOKEN")
	}
	pod := s.legionPod(t, "claim-refused", "")
	box := s.box(t, boxPerson)
	ada := bodyOf(t, "box write")
	outside := strings.ReplaceAll(oldClientBodies[1].request, `"owner":"acme"`, `"owner":"outsider"`)
	stored := strings.ReplaceAll(oldClientBodies[1].request, "LEGION_IMPLEMENT_APP", "WORKER_TOKEN")

	for _, tc := range []struct {
		what  string
		c     caller
		name  string
		body  string
		words string
	}{
		{"a pod asks for a person's own App", pod, ada.name, ada.request, "no profile of GITHUB_APP_ADA is granted to this requester at once for the account and repositories the field names"},
		{"a pod asks for an account outside the App's profiles", pod, "LEGION_IMPLEMENT_APP", outside, "no profile of LEGION_IMPLEMENT_APP is granted to this requester at once for the account and repositories the field names"},
		{"a box asks for an account outside the App's profiles", box, "LEGION_IMPLEMENT_APP", outside, "no profile of LEGION_IMPLEMENT_APP is granted to this requester at once for the account and repositories the field names"},
		{"a pod asks for a stored secret that is no GitHub profile", pod, "WORKER_TOKEN", stored, "WORKER_TOKEN is no github-app profile the field may narrow"},
	} {
		status, raw := s.create(t, tc.c, tc.name, tc.body)
		reply := decode[wireError](t, raw)
		if status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || !side.refuses(reply.Error, tc.words) {
			t.Errorf("%s: POST /v1/requests = %d %s, want the %s deployment's 400 GITHUB_APP_FIELD_REMOVED naming %q", tc.what, status, raw, side.name, tc.words)
		}
	}

	created := s.requestTargeted(t, pod, "GITHUB_READ", "https://github.com/acme/gadgets")
	status, raw := s.release(t, pod, *created.GrantID, oldClientBodies[0].release)
	if reply := decode[wireError](t, raw); status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || strings.Contains(string(raw), `"values"`) {
		t.Errorf("a release narrowed to another target than its grant's = %d %s, want 400 GITHUB_APP_FIELD_REMOVED", status, raw)
	}
	if minted := s.take(); len(minted) != 0 {
		t.Fatalf("the minter ran %d times for refused bodies, want none", len(minted))
	}
}

var shadowSessionBody = oldClientBody{
	client: "legion-v22.16.2", run: "approval shadow", name: "LEGION_IMPLEMENT_APP",
	request: `{"request":"` + signedRequestObject + `","session_id":"example-session","github_app":{"owner":"cybermonklabs","repositories":["legion"],"read_only":true}}`,
	release: `{"github_app":{"owner":"cybermonklabs","repositories":["legion"],"read_only":true},"command":["sh","-c","printf %s \"$LEGION_IMPLEMENT_APP\""]}`,
}

// If this test fails because it is brittle, delete it.
func TestTheApprovalShadowPodsCallIsAnswered(t *testing.T) {
	t.Parallel()
	onBothSides(t, theApprovalShadowPodsCallIsAnswered)
}

// theApprovalShadowPodsCallIsAnswered is TestTheApprovalShadowPodsCallIsAnswered on side.
func theApprovalShadowPodsCallIsAnswered(t *testing.T, side fieldSide) {
	s := side.server(t, false)
	pod := s.legionPod(t, "", "session-approval-shadow")
	status, raw := s.create(t, pod, shadowSessionBody.name, shadowSessionBody.request)
	created := decode[wireCreateRequestResponse](t, raw)
	if status != http.StatusOK || created.State != "granted" || created.GrantID == nil {
		t.Fatalf("POST /v1/requests = %d %s, want an automatic grant, not a denial of LEGION_IMPLEMENT_APP's own requesters list", status, raw)
	}
	if served := s.grantedName(t, created.RequestID); served != "GITHUB_READ" {
		t.Fatalf("the call was served as %s, want GITHUB_READ", served)
	}
	s.take()

	status, raw = s.release(t, pod, *created.GrantID, shadowSessionBody.release)
	answer := decode[oldReleaseAnswer](t, raw)
	if status != http.StatusOK || answer.Airlock != nil || len(answer.Values) != 1 || answer.Values["LEGION_IMPLEMENT_APP"] == "" {
		t.Fatalf("POST values = %d %s, want the one value of LEGION_IMPLEMENT_APP outside the airlock", status, raw)
	}
	if !strings.Contains(string(answer.GitHubApp), `"owner":"cybermonklabs"`) {
		t.Fatalf("the answer's github_app is %s, want the narrowing the call asked for", answer.GitHubApp)
	}
	minted := s.take()
	if len(minted) != 1 || !slices.Equal(minted[0].GitHub.Accounts, []string{"cybermonklabs"}) ||
		!slices.Equal(minted[0].GitHub.Repositories, []string{"cybermonklabs/legion"}) ||
		minted[0].GitHub.Value != githubname.ValueInstallations ||
		!maps.Equal(minted[0].GitHub.Permissions, map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"}) {
		t.Fatalf("the mint was %+v, want cybermonklabs/legion in the installations form, cut to the earlier broker's read set", minted)
	}

	off := side.server(t, true)
	offPod := off.legionPod(t, "", "session-approval-shadow-off")
	status, raw = off.create(t, offPod, shadowSessionBody.name, shadowSessionBody.request)
	if reply := decode[wireError](t, raw); status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || reply.Error != gitHubAppFieldRemoved {
		t.Errorf("with BROKER_GITHUB_APP_FIELD=off: POST /v1/requests = %d %s, want 400 GITHUB_APP_FIELD_REMOVED", status, raw)
	}
	if minted := off.take(); len(minted) != 0 {
		t.Errorf("with the setting off the minter ran %d times, want none", len(minted))
	}

	other := s.servicePod(t, otherService, otherAccount, "", "session-approval-shadow-other")
	status, raw = s.create(t, other, shadowSessionBody.name, shadowSessionBody.request)
	if reply := decode[wireError](t, raw); status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || !side.refusesRequester(reply.Error, shadowSessionBody.name) {
		t.Errorf("from a requester the %s deployment answers no field for: POST /v1/requests = %d %s, want 400 GITHUB_APP_FIELD_REMOVED refusing it", side.name, status, raw)
	}
	if minted := s.take(); len(minted) != 0 {
		t.Errorf("the refused call minted %d times, want none", len(minted))
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAppTheDeploymentDoesNotNameIsRefused(t *testing.T) {
	t.Parallel()
	onBothSides(t, anAppTheDeploymentDoesNotNameIsRefused)
}

// anAppTheDeploymentDoesNotNameIsRefused is TestAnAppTheDeploymentDoesNotNameIsRefused on side.
// Before the conversion BROKER_GITHUB_APP_FIELD_SECRETS names GITHUB_APP_ADA alone, and the refusal
// names that setting in the whole words of the release before this one; after it the conversion
// wrote no app-field policy of LEGION_IMPLEMENT_APP.
func anAppTheDeploymentDoesNotNameIsRefused(t *testing.T, side fieldSide) {
	s := side.serverOf(t, false, []string{oldClientService, boxPerson}, []string{"GITHUB_APP_ADA"})
	pod := s.legionPod(t, "claim-unnamed-app", "")
	status, raw := s.create(t, pod, shadowSessionBody.name, shadowSessionBody.request)
	reply := decode[wireError](t, raw)
	if status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || !side.refusesApp(reply.Error, shadowSessionBody.name) {
		t.Fatalf("POST /v1/requests = %d %s, want the %s deployment's 400 GITHUB_APP_FIELD_REMOVED for an App it does not let leave the airlock", status, raw, side.name)
	}
	if minted := s.take(); len(minted) != 0 {
		t.Fatalf("the refused body minted %d times, want none", len(minted))
	}
	created := s.requestTargeted(t, pod, "GITHUB_READ", "https://github.com/cybermonklabs/legion")
	if status, raw := s.session(t, pod.key, pod.id, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", nil); status != http.StatusOK || !strings.Contains(string(raw), `"airlock"`) {
		t.Fatalf("its own --target release = %d %s, want GITHUB_READ behind the airlock", status, raw)
	}
}

func TestAnAppServedOnlyByOtherNamesWithAProjectTagIsAnswered(t *testing.T) {
	t.Parallel()
	onBothSides(t, anAppServedOnlyByOtherNamesWithAProjectTagIsAnswered)
}

// anAppServedOnlyByOtherNamesWithAProjectTagIsAnswered is
// TestAnAppServedOnlyByOtherNamesWithAProjectTagIsAnswered on side. Its deployment names one
// requester and one App: in the two settings before the conversion, and after it in the app-field
// permits the conversion turned them into.
func anAppServedOnlyByOtherNamesWithAProjectTagIsAnswered(t *testing.T, side fieldSide) {
	access := &projectaccesstest.Swappable{}
	access.Serve(projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PUB": {Visibility: "public", Owner: testApprover},
	}, nil))
	profiles := policytest.ProfilesFile(
		`{"name": "TAGGED_READ", "source": "TAGGED_APP", "tier": "agent", "github": {"accounts": ["acme", "ada"], "permissions": ` + readPermissions + `, "value": "installations"}}`,
	)
	s := &gitHubAppFieldServer{rows: &policyrev.Rows{}}
	s.testServer = newTestServerWith(t, func(d *api.Deps) {
		local := d.Machine.Secrets.(*memory.Store)
		app := policytest.TypeSecret("TAGGED_APP", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		app.Tags[policy.TagProject] = "PUB"
		local.Put(app)
		s.loader = policytest.Loader(local, oldClientService)
		s.loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, d.Machine.Policy, profiles), oldClientService)
		s.loader.Configuration.ProjectChecks = true
		if side.converted {
			*s.rows = convertedRows(t, s.loader, []string{oldClientService}, []string{"TAGGED_APP"})
			s.loader.Policies = convertedSource{rows: s.rows}
		} else {
			s.loader.Configuration.GitHubAppFieldRequesters = []string{oldClientService}
			s.loader.Configuration.GitHubAppFieldSecrets = []string{"TAGGED_APP"}
		}
		current := policytest.Bound(t, s.loader, d.Machine.Store, nil)
		d.Policy, d.Machine.Policy, d.MachineLogin.Policy = current, current, current
		d.Machine.Projects = access
		d.Machine.ServicesByAccount = map[string]string{workerAccount: oldClientService}
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: s.mint, Metadata: s.metadata}}
	})
	if unconverted := s.machine.Policy.Get().Unconverted(); unconverted == side.converted {
		t.Fatalf("the deployment serves a set whose Unconverted() is %v; want the %s side", unconverted, side.name)
	}
	pod := s.legionPod(t, "claim-tagged", "")
	body := strings.ReplaceAll(oldClientBodies[0].request, "LEGION_IMPLEMENT_APP", "TAGGED_APP")
	status, raw := s.create(t, pod, "TAGGED_APP", body)
	created := decode[wireCreateRequestResponse](t, raw)
	if status != http.StatusOK || created.State != "granted" || created.GrantID == nil {
		t.Fatalf("POST /v1/requests = %d %s, want an automatic grant of the App's read profile", status, raw)
	}
	if served := s.grantedName(t, created.RequestID); served != "TAGGED_READ" {
		t.Fatalf("the body was served as %s, want TAGGED_READ", served)
	}
	s.take()
	release := strings.ReplaceAll(oldClientBodies[0].release, "LEGION_IMPLEMENT_APP", "TAGGED_APP")
	if status, raw = s.release(t, pod, *created.GrantID, release); status != http.StatusOK {
		t.Fatalf("POST values = %d %s, want 200", status, raw)
	}
	if answer := decode[oldReleaseAnswer](t, raw); answer.Values["TAGGED_APP"] == "" {
		t.Fatalf("the answer %s holds no value for TAGGED_APP", raw)
	}
	if minted := s.take(); len(minted) != 1 || !slices.Equal(minted[0].GitHub.Repositories, []string{"acme/widgets"}) {
		t.Fatalf("the mint was %+v, want acme/widgets", minted)
	}
}

// If this test fails because it is brittle, delete it.
func TestTakingAnAppsFieldPermitAwayRefusesItsReleases(t *testing.T) {
	t.Parallel()
	s := newGitHubAppFieldServer(t, false)
	pod := s.legionPod(t, "claim-rollback", "")
	body := bodyOf(t, "pod read-only")
	status, raw := s.create(t, pod, body.name, body.request)
	created := decode[wireCreateRequestResponse](t, raw)
	if status != http.StatusOK || created.GrantID == nil {
		t.Fatalf("POST /v1/requests = %d %s, want a grant", status, raw)
	}
	s.take()

	s.convertedWithout(t, body.name)
	status, raw = s.release(t, pod, *created.GrantID, body.release)
	reply := decode[wireError](t, raw)
	if status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" ||
		!strings.Contains(reply.Error, "no app-field policy of "+body.name) || strings.Contains(string(raw), `"values"`) {
		t.Fatalf("the release of a grant whose App lost its app-field policy = %d %s, want 400 GITHUB_APP_FIELD_REMOVED naming that policy and no value", status, raw)
	}
	if minted := s.take(); len(minted) != 0 {
		t.Fatalf("the refused release minted %d times, want none", len(minted))
	}

	s.convertedWithout(t)
	if status, raw = s.release(t, pod, *created.GrantID, body.release); status != http.StatusOK {
		t.Fatalf("the release once the App has its app-field policy again = %d %s, want 200", status, raw)
	}
	if minted := s.take(); len(minted) != 1 {
		t.Fatalf("that release minted %d times, want once", len(minted))
	}
}

// If this test fails because it is brittle, delete it.
func TestTakingAnAppOutOfTheListRefusesItsReleases(t *testing.T) {
	t.Parallel()
	s := newUnconvertedGitHubAppFieldServer(t, false)
	pod := s.legionPod(t, "claim-rollback", "")
	body := bodyOf(t, "pod read-only")
	status, raw := s.create(t, pod, body.name, body.request)
	created := decode[wireCreateRequestResponse](t, raw)
	if status != http.StatusOK || created.GrantID == nil {
		t.Fatalf("POST /v1/requests = %d %s, want a grant", status, raw)
	}
	s.take()

	s.handOver(t, "GITHUB_APP_ADA")
	status, raw = s.release(t, pod, *created.GrantID, body.release)
	reply := decode[wireError](t, raw)
	if status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" ||
		reply.Error != gitHubAppFieldRemoved+" (BROKER_GITHUB_APP_FIELD_SECRETS does not name "+body.name+", so no release of it is handed over outside the airlock)" ||
		strings.Contains(string(raw), `"values"`) {
		t.Fatalf("the release of a grant whose App was taken out = %d %s, want 400 GITHUB_APP_FIELD_REMOVED naming the setting and no value", status, raw)
	}
	if minted := s.take(); len(minted) != 0 {
		t.Fatalf("the refused release minted %d times, want none", len(minted))
	}

	s.handOver(t, "LEGION_IMPLEMENT_APP", "GITHUB_APP_ADA")
	if status, raw = s.release(t, pod, *created.GrantID, body.release); status != http.StatusOK {
		t.Fatalf("the release once the App is listed again = %d %s, want 200", status, raw)
	}
	if minted := s.take(); len(minted) != 1 {
		t.Fatalf("that release minted %d times, want once", len(minted))
	}
}

// convertedWithout puts this deployment at a revision whose app-field permits cover every App of
// the fixture but those named, and refreshes the policy onto it: the revision a policy change that
// takes one App's permits away, or gives them back, leaves. The rows are converted again from the
// same inputs, so nothing else of the policy moves.
func (s *gitHubAppFieldServer) convertedWithout(t *testing.T, apps ...string) {
	t.Helper()
	secrets := make([]string, 0, 2)
	for _, app := range []string{"LEGION_IMPLEMENT_APP", "GITHUB_APP_ADA"} {
		if !slices.Contains(apps, app) {
			secrets = append(secrets, app)
		}
	}
	*s.rows = convertedRows(t, s.loader, []string{oldClientService, boxPerson}, secrets)
	if err := s.machine.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("refresh the policy onto the revision that conversion leaves: %v", err)
	}
}
