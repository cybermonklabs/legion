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
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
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

type gitHubAppFieldServer struct {
	*testServer
	mu sync.Mutex
	// minted is each request the minter was given, and read each the metadata reader was.
	minted, read []secrets.MintRequest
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

func newGitHubAppFieldServer(t *testing.T, off bool) *gitHubAppFieldServer {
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
			// BROKER_GITHUB_APP_FIELD_REQUESTERS: the deployment's own list, the service whose pods
			// run a released client and the person whose box runs one. A caller it does not name is
			// answered no field but for their own App, which
			// TestTheOldBodyIsAnsweredForNoRequesterTheDeploymentDoesNotName holds; with no list at
			// all the broker answers no service.
			c.GitHubAppFieldRequesters = []string{oldClientService, boxPerson}
			// BROKER_GITHUB_APP_FIELD_SECRETS: the stored Apps this deployment's earlier broker
			// handed over raw. An App outside it is refused, which
			// TestAnAppTheDeploymentDoesNotNameIsRefused holds.
			c.GitHubAppFieldSecrets = []string{"LEGION_IMPLEMENT_APP", "GITHUB_APP_ADA"}
		}, oldClientService, otherService)
		d.Machine.ServicesByAccount = map[string]string{workerAccount: oldClientService, otherAccount: otherService}
		d.Machine.AirlockProxyURL = "http://airlock.example:3128"
		d.Machine.ProxyRoots = func() string { return "the airlock's authority" }
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: s.mint, Metadata: s.metadata}}
	})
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
	s.mu.Lock()
	s.read = append(s.read, req)
	s.mu.Unlock()
	var installations []secrets.Installation
	for i, account := range req.GitHub.Accounts {
		installations = append(installations, secrets.Installation{Account: account, ID: int64(7 + i)})
	}
	return secrets.Metadata{Installations: installations, Accounts: req.GitHub.Accounts}, nil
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
	Values         map[string]string    `json:"values"`
	ExpiresAt      *time.Time           `json:"expires_at"`
	ValueExpiresAt map[string]time.Time `json:"value_expires_at"`
	GitHubApp      json.RawMessage      `json:"github_app"`
	Airlock        json.RawMessage      `json:"airlock"`
	Locations      []string             `json:"locations"`
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestOldClientBodiesAreAnsweredAsBefore(t *testing.T) {
	s := newGitHubAppFieldServer(t, false)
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

				grantEnd := s.grantEnd(t, *created.GrantID)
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
				one := value.Installations["acme"]
				if one.InstallationID == nil || one.Token != "ghs_fixture_acme" || one.ExpiresAt == "" {
					t.Fatalf("%s = %s, want acme's installation, token and expiry", body.name, answer.Values[body.name])
				}
				if end, named := answer.ValueExpiresAt[body.name]; len(answer.ValueExpiresAt) != 1 || !named || end.Format(time.RFC3339) != one.ExpiresAt {
					t.Errorf("value_expires_at = %v, want the token's own end, %s, under %s alone", answer.ValueExpiresAt, one.ExpiresAt, body.name)
				}
				if !sameEnd(answer.ExpiresAt, grantEnd) {
					t.Errorf("expires_at = %v, want the grant's own end, %v", answer.ExpiresAt, grantEnd)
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
	s := newGitHubAppFieldServer(t, true)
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
	s := newGitHubAppFieldServer(t, false)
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
		if status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || !strings.Contains(reply.Error, "BROKER_GITHUB_APP_FIELD_REQUESTERS") {
			t.Errorf("%s: POST /v1/requests = %d %s, want 400 GITHUB_APP_FIELD_REMOVED naming the setting", tc.what, status, raw)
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
	s := newGitHubAppFieldServer(t, false)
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
	s := newGitHubAppFieldServer(t, false)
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
	s := newGitHubAppFieldServer(t, false)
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
	for _, off := range []bool{false, true} {
		s := newGitHubAppFieldServer(t, off)
		pod := s.legionPod(t, "claim-target", "")
		created := s.requestTargeted(t, pod, "GITHUB_READ", "https://github.com/acme/widgets")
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
		s.mu.Lock()
		minted, read := s.minted, s.read
		s.mu.Unlock()
		if len(minted) != 0 || len(read) != 1 || read[0].GitHub.Value != githubname.ValueToken || !slices.Equal(read[0].GitHub.Repositories, []string{"acme/widgets"}) || len(read[0].GitHub.Permissions) != 8 {
			t.Fatalf("off=%v: the release minted %+v and read the metadata of %+v, want no mint and GITHUB_READ's bare token of acme/widgets with its eight permissions", off, minted, read)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheOldBodyKeepsTheProfilesRefusals(t *testing.T) {
	t.Parallel()
	s := newGitHubAppFieldServer(t, false)
	s.handOver(t, "LEGION_IMPLEMENT_APP", "GITHUB_APP_ADA", "WORKER_TOKEN")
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
		{"a pod asks for a person's own App", pod, ada.name, ada.request, "no profile of GITHUB_APP_ADA is granted"},
		{"a pod asks for an account outside the App's profiles", pod, "LEGION_IMPLEMENT_APP", outside, "no profile of LEGION_IMPLEMENT_APP is granted"},
		{"a box asks for an account outside the App's profiles", box, "LEGION_IMPLEMENT_APP", outside, "no profile of LEGION_IMPLEMENT_APP is granted"},
		{"a pod asks for a stored secret that is no GitHub profile", pod, "WORKER_TOKEN", stored, "no github-app profile"},
	} {
		status, raw := s.create(t, tc.c, tc.name, tc.body)
		reply := decode[wireError](t, raw)
		if status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || !strings.Contains(reply.Error, tc.words) {
			t.Errorf("%s: POST /v1/requests = %d %s, want 400 GITHUB_APP_FIELD_REMOVED naming %q", tc.what, status, raw, tc.words)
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
	s := newGitHubAppFieldServer(t, false)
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

	off := newGitHubAppFieldServer(t, true)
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
	if reply := decode[wireError](t, raw); status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || !strings.Contains(reply.Error, "BROKER_GITHUB_APP_FIELD_REQUESTERS") {
		t.Errorf("from a requester the list does not name: POST /v1/requests = %d %s, want 400 GITHUB_APP_FIELD_REMOVED naming the setting", status, raw)
	}
	if minted := s.take(); len(minted) != 0 {
		t.Errorf("the refused call minted %d times, want none", len(minted))
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAppTheDeploymentDoesNotNameIsRefused(t *testing.T) {
	t.Parallel()
	s := newGitHubAppFieldServer(t, false)
	s.handOver(t, "GITHUB_APP_ADA")
	pod := s.legionPod(t, "claim-unnamed-app", "")
	status, raw := s.create(t, pod, shadowSessionBody.name, shadowSessionBody.request)
	reply := decode[wireError](t, raw)
	if status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || !strings.Contains(reply.Error, "BROKER_GITHUB_APP_FIELD_SECRETS") {
		t.Fatalf("POST /v1/requests = %d %s, want 400 GITHUB_APP_FIELD_REMOVED naming the setting", status, raw)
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
	access := &projectaccesstest.Swappable{}
	access.Serve(projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PUB": {Visibility: "public", Owner: testApprover},
	}, nil))
	profiles := policytest.ProfilesFile(
		`{"name": "TAGGED_READ", "source": "TAGGED_APP", "tier": "agent", "github": {"accounts": ["acme", "ada"], "permissions": ` + readPermissions + `, "value": "installations"}}`,
	)
	s := &gitHubAppFieldServer{}
	s.testServer = newTestServerWith(t, func(d *api.Deps) {
		local := d.Machine.Secrets.(*memory.Store)
		app := policytest.TypeSecret("TAGGED_APP", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		app.Tags[policy.TagProject] = "PUB"
		local.Put(app)
		rollPolicy(t, d, profiles, func(c *policy.Configuration) {
			c.ProjectChecks = true
			c.GitHubAppFieldRequesters, c.GitHubAppFieldSecrets = []string{oldClientService}, []string{"TAGGED_APP"}
		}, oldClientService)
		d.Machine.Projects = access
		d.Machine.ServicesByAccount = map[string]string{workerAccount: oldClientService}
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: s.mint, Metadata: s.metadata}}
	})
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
func TestTakingAnAppOutOfTheListRefusesItsReleases(t *testing.T) {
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

	s.handOver(t, "GITHUB_APP_ADA")
	status, raw = s.release(t, pod, *created.GrantID, body.release)
	reply := decode[wireError](t, raw)
	if status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" ||
		!strings.Contains(reply.Error, "BROKER_GITHUB_APP_FIELD_SECRETS") || strings.Contains(string(raw), `"values"`) {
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
