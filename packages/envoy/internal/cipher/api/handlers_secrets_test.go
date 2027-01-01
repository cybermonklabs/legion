package api_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/groups/groupstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type wireSettings struct {
	Store          string `json:"store"`
	SecretsPrefix  string `json:"secrets_prefix"`
	KMSKeyARN      string `json:"kms_key_arn"`
	AWSAccountID   string `json:"aws_account_id"`
	AWSRegion      string `json:"aws_region"`
	KMSKeyName     string `json:"kms_key_name"`
	GCPProject     string `json:"gcp_project"`
	SecretTypeTag  bool   `json:"secret_type_tag"`
	ApproverFields bool   `json:"approver_fields"`
}

type wireReread struct {
	Name   string `json:"name"`
	Served bool   `json:"served"`
	Reason string `json:"reason"`
	Type   string `json:"type"`
}

// If this test fails because it is brittle, delete it.
func TestSettingsAnswersTheNamespaceAndKey(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	status, body := ts.req(t, http.MethodGet, "/v1/settings", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, body)
	}
	got := decode[wireSettings](t, body)
	want := wireSettings{Store: aws.Name, SecretsPrefix: policytest.Prefix, KMSKeyARN: awsKeyARN, AWSAccountID: "111122223333", AWSRegion: "us-east-1", SecretTypeTag: true, ApproverFields: true}
	if got != want {
		t.Fatalf("settings = %+v, want %+v", got, want)
	}
	if strings.Contains(string(body), "kms_key_name") || strings.Contains(string(body), "gcp_project") {
		t.Fatalf("an AWS broker's settings carry GCP fields: %s", body)
	}
}

// If this test fails because it is brittle, delete it.
func TestSettingsAnswersTheGCPStore(t *testing.T) {
	t.Parallel()
	const prefix = "projects/000000000000/secrets/agent-secrets-"
	const key = gcpKeyName
	mux := http.NewServeMux()
	cur, err := policy.NewCurrent(t.Context(), policytest.Loader(memory.New()), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	deps := storeDeps(t, "gcp")
	deps.Policy = cur
	api.Register(mux, deps)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL + "/v1/settings")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	got := decode[wireSettings](t, body)
	want := wireSettings{Store: gcp.Name, SecretsPrefix: prefix, KMSKeyName: key, GCPProject: "000000000000", SecretTypeTag: true, ApproverFields: true}
	if got != want {
		t.Fatalf("settings = %+v, want %+v", got, want)
	}
	for _, field := range []string{"kms_key_arn", "aws_account_id", "aws_region"} {
		if strings.Contains(string(body), field) {
			t.Fatalf("a GCP broker's settings carry %s: %s", field, body)
		}
	}
}

var rereadsFreely = ratelimit.Limit{Every: time.Millisecond, Burst: 100}

func TestRereadServesANewSecretAndDropsADeletedOne(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) { d.RereadOverallLimit = &rereadsFreely })
	ts.Secrets.Put(policytest.Secret("NEW_KEY", testApprover, policy.TierAgent, "v1"))
	status, body := ts.sessionReread(t, "NEW_KEY")
	if status != http.StatusOK {
		t.Fatalf("reread: %d %s", status, body)
	}
	if r := decode[wireReread](t, body); !r.Served || r.Reason != "" {
		t.Fatalf("reread = %+v, want served", r)
	}
	ts.Secrets.Delete(policytest.ID("NEW_KEY"))
	_, body = ts.sessionReread(t, "NEW_KEY")
	if r := decode[wireReread](t, body); r.Served || r.Reason != policy.ReasonAbsent {
		t.Fatalf("after delete = %+v, want absent", r)
	}
	if status, body = ts.req(t, http.MethodPost, "/v1/secrets/not_a_name/reread", nil, nil); status != http.StatusBadRequest || decode[wireError](t, body).Code != "SECRET_NAME_INVALID" {
		t.Fatalf("malformed name: %d %s, want 400 SECRET_NAME_INVALID", status, body)
	}
	tooLong := "A" + strings.Repeat("B", 512-len(policytest.Prefix))
	if status, body = ts.req(t, http.MethodPost, "/v1/secrets/"+tooLong+"/reread", nil, nil); status != http.StatusBadRequest || decode[wireError](t, body).Code != "SECRET_NAME_INVALID" {
		t.Fatalf("over-long name: %d %s, want 400 SECRET_NAME_INVALID", status, body)
	}
	for _, name := range []string{"github.leg_ion", "github.alice." + strings.Repeat("a", 188)} {
		if status, body = ts.req(t, http.MethodPost, "/v1/secrets/"+name+"/reread", nil, nil); status != http.StatusBadRequest || decode[wireError](t, body).Code != "SECRET_NAME_INVALID" {
			t.Fatalf("the dotted name %s: %d %s, want 400 SECRET_NAME_INVALID", name, status, body)
		}
	}
	status, body = ts.sessionReread(t, "github.alice")
	if r := decode[wireReread](t, body); status != http.StatusOK || r.Served || r.Reason != policy.ReasonAbsent {
		t.Fatalf("a dotted name no secret carries: %d %s, want 200 absent", status, body)
	}
}

func TestSignedRereadConfirmsOnlyTheValidatedSecretManagerVersion(t *testing.T) {
	t.Parallel()
	const prefix = "projects/000000000000/secrets/agent-secrets-"
	const id = prefix + "app-key"
	fixture := gcptest.Stored{
		Annotations: map[string]string{
			policy.TagOwner: testApprover, policy.TagTier: policy.TierAgent,
			policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: policytest.FixtureGitHubOwners,
		},
		ReplicationKey: gcpKeyName, VersionKey: gcpKeyName,
		State: secretmanagerpb.SecretVersion_ENABLED,
		Value: []byte(policytest.TypeValue(policy.TypeGitHubApp)),
	}
	fake := gcptest.NewFake(map[string]gcptest.Stored{id: fixture})
	store := &staleVersionListing{Store: gcp.New(gcptest.Start(t, fake), gcpKeyName)}
	var validationUnavailable atomic.Bool
	var validations atomic.Int32
	profile := `{"name":"APP_KEY_READ","source":"APP_KEY","requesters":["` + testApprover +
		`"],"github":{"accounts":["acme","ada"],"permissions":{"metadata":"read"}}}`
	ts := newBrokerTestServer(t, policytest.ProfilesFile(profile), clocktest.TimeoutsAtGiveUp(t, clock.Real()), testwait.BoundArm(t),
		func(loader *policy.Loader) {
			loader.Store = store
			loader.Configuration.Prefix = prefix
			loader.CheckValue = func(context.Context, string, string, string) error {
				validations.Add(1)
				if validationUnavailable.Load() {
					return errors.New("upstream value check unavailable")
				}
				return nil
			}
		}, func(deps *api.Deps) {
			deps.SecretsStore, deps.SecretsPrefix = gcp.Name, prefix
			deps.SettingsFields = map[string]string{"kms_key_name": gcpKeyName, "gcp_project": "000000000000"}
			deps.RereadOverallLimit = &rereadsFreely
			deps.Detached = &api.Detached{}
		})
	owner, ownerKey := ts.newSessionEnrollment(t, uuid.NewString(), testApprover)
	stranger, strangerKey := ts.newSessionEnrollment(t, uuid.NewString(), "stranger@example.com")
	status, body := ts.req(t, http.MethodGet, "/v1/settings", nil, nil)
	if status != http.StatusOK || decode[map[string]any](t, body)["secret_version_readback"] != true {
		t.Errorf("settings do not advertise version readback: %s", body)
	}
	const path = "/v1/secrets/APP_KEY/reread"
	reread := func(t *testing.T, signed, confirm bool, status int, want string) {
		t.Helper()
		requestPath := path
		if confirm {
			requestPath += "?confirm_version=true"
		}
		var code int
		var replyBody []byte
		if signed {
			code, replyBody = ts.session(t, ownerKey, owner, http.MethodPost, requestPath, nil)
		} else {
			code, replyBody = ts.req(t, http.MethodPost, requestPath, nil, nil)
		}
		reply := decode[struct {
			Served  bool   `json:"served"`
			Version string `json:"version"`
		}](t, replyBody)
		if code != status || reply.Version != want || (want != "" && !reply.Served) ||
			(want == "" && strings.Contains(string(replyBody), `"version"`)) {
			t.Errorf("reread signed=%t confirm=%t: got %d %s; want %d with version %q", signed, confirm, code, replyBody, status, want)
		}
	}
	fake.Mu.Lock()
	accesses := fake.Accesses
	fake.Mu.Unlock()
	reread(t, true, false, http.StatusOK, "")
	fake.Mu.Lock()
	ordinaryReads := fake.Accesses - accesses
	fake.Mu.Unlock()
	if ordinaryReads != 0 {
		t.Errorf("ordinary reread of the already validated version made %d payload reads; want 0", ordinaryReads)
	}
	reread(t, true, true, http.StatusOK, id+"/versions/1")
	const profilePath = "/v1/secrets/APP_KEY_READ/reread"
	for _, askPath := range []string{path, profilePath} {
		ordinaryStatus, ordinaryBody := ts.session(t, strangerKey, stranger, http.MethodPost, askPath, nil)
		deniedStatus, deniedBody := ts.session(t, strangerKey, stranger, http.MethodPost, askPath+"?confirm_version=true", nil)
		if ordinaryStatus != http.StatusOK || !decode[wireReread](t, ordinaryBody).Served ||
			deniedStatus != ordinaryStatus || string(deniedBody) != string(ordinaryBody) ||
			strings.Contains(string(deniedBody), id) || strings.Contains(string(deniedBody), `"version"`) {
			t.Errorf("unlisted session at %s: ordinary reread = %d %s and confirmation = %d %s; want identical served answers without a store resource or version",
				askPath, ordinaryStatus, ordinaryBody, deniedStatus, deniedBody)
		}
	}
	aliasStatus, aliasBody := ts.session(t, ownerKey, owner, http.MethodPost, profilePath+"?confirm_version=true", nil)
	if aliasStatus != http.StatusOK || decode[map[string]any](t, aliasBody)["version"] != id+"/versions/1" {
		t.Errorf("listed session's profile confirmation = %d %s; want version 1", aliasStatus, aliasBody)
	}
	fixture.Number = "2"
	fake.Mu.Lock()
	fake.Secrets[id] = fixture.Secret(id)
	fake.Mu.Unlock()
	store.version.Store("1")
	reread(t, true, true, http.StatusOK, "")
	previousValidations := validations.Load()
	store.version.Store("3")
	reread(t, true, true, http.StatusOK, "")
	if validations.Load() != previousValidations {
		t.Errorf("the provider returned version 2 while the listing named version 3, but the broker validated the mismatched payload")
	}
	store.version.Store("")
	validationUnavailable.Store(true)
	reread(t, true, true, http.StatusOK, "")
	validationUnavailable.Store(false)
	fake.Mu.Lock()
	accesses = fake.Accesses
	fake.Mu.Unlock()
	reread(t, true, true, http.StatusOK, id+"/versions/2")
	fake.Mu.Lock()
	reads := fake.Accesses - accesses
	fake.Mu.Unlock()
	if reads != 1 {
		t.Errorf("confirmation of a newly validated version made %d payload reads; want 1", reads)
	}
	before := ts.deps.Policy.Get()
	updateOwner := func(ctx context.Context) {
		fake.Mu.Lock()
		fake.Secrets[id].Secret.Annotations[policy.TagOwner] = "other@example.com"
		fake.Mu.Unlock()
		if lk, err := ts.deps.Policy.RefreshOne(ctx, "APP_KEY"); err != nil || !lk.Served {
			t.Errorf("changing the owner must keep the version served: %+v, %v", lk, err)
		}
	}
	store.afterRead.Store(&updateOwner)
	status, body = ts.session(t, ownerKey, owner, http.MethodPost, profilePath+"?confirm_version=true", nil)
	if store.afterRead.Load() != nil || ts.deps.Policy.Get() == before {
		t.Fatal("the fixture did not publish new policy after the payload read")
	}
	if status != http.StatusOK || !decode[wireReread](t, body).Served || strings.Contains(string(body), `"version"`) {
		t.Errorf("policy changed during confirmation: got %d %s; want 200 served without a version", status, body)
	}
	reread(t, false, true, http.StatusAccepted, "")
	if err := ts.deps.Detached.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type staleVersionListing struct {
	gcp.Store
	version   atomic.Value
	afterRead atomic.Pointer[func(context.Context)]
}

func (s *staleVersionListing) ReadVersion(ctx context.Context, id, version string, opts secretstore.ReadOptions) (string, string, error) {
	value, resource, err := s.Store.ReadVersion(ctx, id, version, opts)
	if after := s.afterRead.Swap(nil); err == nil && after != nil {
		(*after)(ctx)
	}
	return value, resource, err
}

func TestSignedRereadVersionFollowsReleasePolicy(t *testing.T) {
	t.Parallel()
	const group = "approvers@example.com"
	for _, row := range []struct {
		name, owner, tier, secretType string
		signInOff, withheld, allowed  bool
	}{
		{name: "owner", owner: testApprover, tier: policy.TierHuman, allowed: true},
		{name: "other approver", owner: "other@example.com", tier: policy.TierHuman},
		{name: "shared", owner: policy.OwnerShared, tier: policy.TierHuman, allowed: true},
		{name: "group member", owner: "group:" + group, tier: policy.TierHuman, allowed: true},
		{name: "group outsider", owner: "group:other@example.com", tier: policy.TierHuman},
		{name: "withheld owner", owner: testApprover, tier: policy.TierAgent, withheld: true},
		{name: "human owner with sign-in off", owner: testApprover, tier: policy.TierHuman, signInOff: true},
		{name: "automatic with sign-in off", owner: testApprover, tier: policy.TierAgent, signInOff: true, allowed: true},
		{name: "configured Azure login automatic grant", owner: testApprover, tier: policy.TierAgent, secretType: policy.TypeAzureLogin},
		{name: "configured Azure login human approval", owner: testApprover, tier: policy.TierHuman, secretType: policy.TypeAzureLogin, allowed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			st := row.secretType
			if st == "" {
				st = policy.TypeGoogleLogin
			}
			directory := groupstest.New()
			directory.Set(group, testApprover)
			ts, _ := newVersionConfirmationServer(t, row.owner, row.tier, st, func(loader *policy.Loader) {
				loader.Groups = directory
			}, func(d *api.Deps) {
				d.Machine.SignInOff = row.signInOff
				d.Machine.AzureLoginSecret = "VERSION_KEY"
			})
			id, key := ts.newSessionEnrollment(t, uuid.NewString(), testApprover)
			if row.withheld {
				if _, err := ts.Store.Pool.Exec(t.Context(), `insert into withheld_secrets (enrollment_id, name) values ($1,'VERSION_KEY')`, id); err != nil {
					t.Fatal(err)
				}
			}
			path := "/v1/secrets/VERSION_KEY/reread"
			status, ordinary := ts.session(t, key, id, http.MethodPost, path, nil)
			if status != http.StatusOK || !decode[wireReread](t, ordinary).Served {
				t.Fatalf("ordinary reread = %d %s; want 200 served", status, ordinary)
			}
			status, body := ts.session(t, key, id, http.MethodPost, path+"?confirm_version=true", nil)
			if !row.allowed {
				if status != http.StatusOK || string(body) != string(ordinary) {
					t.Errorf("confirmation = %d %s; want ordinary reread %s", status, body, ordinary)
				}
			} else if status != http.StatusOK || decode[map[string]any](t, body)["version"] != confirmationFixtureID+"/versions/1" {
				t.Errorf("confirmation = %d %s; want version 1", status, body)
			}
		})
	}
}

const confirmationFixturePrefix = "projects/000000000000/secrets/agent-secrets-"
const confirmationFixtureID = confirmationFixturePrefix + "version-key"

func newVersionConfirmationServer(t *testing.T, owner, tier, secretType string, loaderOptions func(*policy.Loader), depsOptions func(*api.Deps)) (*testServer, *gcptest.FakeSecretManager) {
	t.Helper()
	fake := gcptest.NewFake(map[string]gcptest.Stored{confirmationFixtureID: {
		Annotations:    map[string]string{policy.TagOwner: owner, policy.TagTier: tier, policy.TagType: secretType},
		ReplicationKey: gcpKeyName, VersionKey: gcpKeyName, State: secretmanagerpb.SecretVersion_ENABLED,
		Value: []byte(policytest.TypeValue(secretType)),
	}})
	ts := newBrokerTestServer(t, "", clocktest.TimeoutsAtGiveUp(t, clock.Real()), testwait.BoundArm(t),
		func(loader *policy.Loader) {
			loader.Store = gcp.New(gcptest.Start(t, fake), gcpKeyName)
			loader.Configuration.Prefix = confirmationFixturePrefix
			if loaderOptions != nil {
				loaderOptions(loader)
			}
		}, func(d *api.Deps) {
			d.RereadOverallLimit = &rereadsFreely
			depsOptions(d)
		})
	return ts, fake
}

// Not parallel: this test records the process's default logger.
func TestSignedRereadLogsConfirmationReadFailures(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	stand := projectaccesstest.NewServer(t, nil, map[string]string{testApprover: projectaccess.MemberFull})
	access := &projectaccesstest.Swappable{}
	access.Serve(stand)
	ts, fake := newVersionConfirmationServer(t, testApprover, policy.TierAgent, policy.TypeGoogleLogin, nil,
		func(d *api.Deps) { d.Machine.Projects = access })
	id, key := ts.newSessionEnrollment(t, uuid.NewString(), testApprover)
	const path = "/v1/secrets/VERSION_KEY/reread"
	status, ordinary := ts.session(t, key, id, http.MethodPost, path, nil)
	if status != http.StatusOK || !decode[wireReread](t, ordinary).Served {
		t.Fatalf("ordinary reread = %d %s; want 200 served", status, ordinary)
	}
	confirm := func(t *testing.T, wantVersion bool) {
		t.Helper()
		status, body := ts.session(t, key, id, http.MethodPost, path+"?confirm_version=true", nil)
		if wantVersion {
			if status != http.StatusOK || decode[map[string]any](t, body)["version"] != confirmationFixtureID+"/versions/1" {
				t.Fatalf("confirmation = %d %s; want version 1", status, body)
			}
		} else if status != http.StatusOK || string(body) != string(ordinary) {
			t.Errorf("confirmation = %d %s; want ordinary reread %s", status, body, ordinary)
		}
	}
	confirm(t, true)
	warned := func(t *testing.T, marker string) {
		t.Helper()
		for _, log := range capture.Records() {
			if log.Level == slog.LevelWarn && log.Message == "broker: confirm secret version failed" {
				var detail string
				log.Attrs(func(attr slog.Attr) bool {
					if attr.Key == "error" {
						detail = attr.Value.String()
					}
					return true
				})
				if strings.Contains(detail, marker) {
					return
				}
			}
		}
		t.Errorf("missing confirmation WARN containing %q", marker)
	}
	t.Run("membership", func(t *testing.T) {
		down := downDispatch(t)
		access.Serve(down)
		confirm(t, false)
		if down.Calls() == 0 {
			t.Fatal("the failing membership service was never asked")
		}
		warned(t, "503")
		access.Serve(stand)
		confirm(t, true)
	})
	t.Run("store", func(t *testing.T) {
		fake.Mu.Lock()
		fake.RefuseMethods = map[string]codes.Code{"AccessSecretVersion": codes.PermissionDenied}
		fake.Mu.Unlock()
		confirm(t, false)
		warned(t, "PermissionDenied")
		fake.Mu.Lock()
		fake.RefuseMethods = nil
		fake.Mu.Unlock()
		confirm(t, true)
	})
	t.Run("caller ended", func(t *testing.T) {
		held := projectaccesstest.NewServer(t, nil, map[string]string{testApprover: projectaccess.MemberFull})
		held.SetStall(time.Minute)
		access.Serve(held)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			for held.Calls() == 0 && ctx.Err() == nil {
				time.Sleep(time.Millisecond)
			}
			cancel()
		}()
		p, err := proof.Sign(key, id, http.MethodPost, ts.URL+path, time.Now())
		if err != nil {
			t.Fatalf("proof.Sign: %v", err)
		}
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, ts.URL+path+"?confirm_version=true", nil)
		req.Header.Set("Proof", p)
		before := len(capture.Records())
		ts.handler.ServeHTTP(httptest.NewRecorder(), req)
		if held.Calls() == 0 {
			t.Fatal("the confirmation never asked the held membership service")
		}
		for _, log := range capture.Records()[before:] {
			if log.Message == "broker: confirm secret version failed" {
				t.Errorf("a confirmation whose caller ended its request logged %q at %s", log.Message, log.Level)
			}
		}
		access.Serve(stand)
		confirm(t, true)
	})
}

// Not parallel: this test records the process's default logger.
func TestSignedRereadConfirmsAcrossProfiles(t *testing.T) {
	const (
		path       = "/v1/secrets/APP_KEY/reread"
		sourceID   = confirmationFixturePrefix + "app-key"
		firstGroup = "first@example.com"
		lastGroup  = "last@example.com"
	)
	profile := func(name, group string) string {
		return fmt.Sprintf(`{"name":%q,"source":"APP_KEY","requesters":["group:%s"],"github":{"accounts":["acme"],"permissions":{"metadata":"read"}}}`, name, group)
	}
	profiles := policytest.ProfilesFile(profile("APP_KEY_A", firstGroup), profile("APP_KEY_Z", lastGroup))
	for _, row := range []struct {
		name   string
		unread []string
		want   string
	}{
		{"unread first", []string{firstGroup}, sourceID + "/versions/1"},
		{"unread last", []string{lastGroup}, sourceID + "/versions/1"},
		{"all unread", []string{firstGroup, lastGroup}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			capture := &logtest.Recorder{}
			logtest.SetDefault(t, capture)
			directory := groupstest.New()
			directory.Set(firstGroup, testApprover)
			directory.Set(lastGroup, testApprover)
			fake := gcptest.NewFake(map[string]gcptest.Stored{sourceID: {
				Annotations: map[string]string{
					policy.TagOwner: testApprover, policy.TagTier: policy.TierAgent,
					policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: policytest.FixtureGitHubOwners,
					policy.TagRequesters: "group:" + firstGroup + " group:" + lastGroup,
				},
				ReplicationKey: gcpKeyName, VersionKey: gcpKeyName, State: secretmanagerpb.SecretVersion_ENABLED,
				Value: []byte(policytest.TypeValue(policy.TypeGitHubApp)),
			}})
			ts := newBrokerTestServer(t, profiles, clocktest.TimeoutsAtGiveUp(t, clock.Real()), testwait.BoundArm(t),
				func(loader *policy.Loader) {
					loader.Store = gcp.New(gcptest.Start(t, fake), gcpKeyName)
					loader.Configuration.Prefix = confirmationFixturePrefix
					loader.Groups = directory
				}, func(d *api.Deps) { d.RereadOverallLimit = &rereadsFreely })
			for _, group := range row.unread {
				directory.MarkStale(group)
			}
			id, key := ts.newSessionEnrollment(t, uuid.NewString(), testApprover)
			status, ordinary := ts.session(t, key, id, http.MethodPost, path, nil)
			if status != http.StatusOK || !decode[wireReread](t, ordinary).Served {
				t.Fatalf("ordinary reread = %d %s; want 200 served", status, ordinary)
			}
			if got := ts.machine.Policy.Get().ProfilesOf("APP_KEY"); !slices.Equal(got, []string{"APP_KEY_A", "APP_KEY_Z"}) {
				t.Fatalf("APP_KEY profile order = %v; want [APP_KEY_A APP_KEY_Z]", got)
			}
			status, body := ts.session(t, key, id, http.MethodPost, path+"?confirm_version=true", nil)
			var warnings []string
			for _, log := range capture.Records() {
				if log.Level == slog.LevelWarn && log.Message == "broker: confirm secret version failed" {
					var detail string
					log.Attrs(func(attr slog.Attr) bool {
						if attr.Key == "error" {
							detail = attr.Value.String()
						}
						return true
					})
					warnings = append(warnings, detail)
				}
			}
			if row.want == "" {
				if status != http.StatusOK || string(body) != string(ordinary) {
					t.Errorf("confirmation = %d %s; want ordinary reread %s", status, body, ordinary)
				}
				if len(warnings) != 1 || !strings.Contains(warnings[0], "APP_KEY_A: "+firstGroup) {
					t.Errorf("confirmation warnings = %q; want one warning for APP_KEY_A and %s", warnings, firstGroup)
				}
			} else {
				if status != http.StatusOK || decode[map[string]any](t, body)["version"] != row.want {
					t.Errorf("confirmation = %d %s; want version %s", status, body, row.want)
				}
				if len(warnings) != 0 {
					t.Errorf("confirmation warnings = %q; want none", warnings)
				}
			}
		})
	}
}

func (s *staleVersionListing) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	listing, err := s.Store.Describe(ctx, id, opts)
	if version, _ := s.version.Load().(string); version != "" {
		listing.Version = version
	}
	return listing, err
}

// If this test fails because it is brittle, delete it.
func TestARereadNamesTheTypeItServes(t *testing.T) {
	t.Parallel()
	ts := newProfiledTestServer(t, policytest.ProfilesFile(`{"name": "PLAIN_READ", "source": "PLAIN_KEY", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}}}`),
		func(d *api.Deps) { d.RereadOverallLimit = &rereadsFreely })
	ts.Secrets.Put(policytest.Secret("PLAIN_KEY", testApprover, policy.TierAgent, "v1"))
	_, body := ts.sessionReread(t, "PLAIN_KEY")
	if r := decode[wireReread](t, body); !r.Served || r.Type != "" || strings.Contains(string(body), `"type"`) {
		t.Fatalf("reread of a stored secret = %s, want served with no type", body)
	}
	for _, secretType := range policy.Types {
		tier := policy.TierAgent
		if secretType == policy.TypeAnthropicFederation {
			tier = policy.TierHuman
		}
		ts.Secrets.Put(policytest.TypeSecret("PLAIN_KEY", testApprover, tier, secretType, policytest.TypeValue(secretType)))
		_, body = ts.sessionReread(t, "PLAIN_KEY")
		if r := decode[wireReread](t, body); !r.Served || r.Type != secretType {
			t.Fatalf("reread once the type is %s = %s, want served as %s", secretType, body, secretType)
		}
		for _, private := range []string{testApprover, tier, "github-owners", "owner"} {
			if strings.Contains(string(body), private) {
				t.Fatalf("reread answer %s carries %q; it names only the type", body, private)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestARereadWhoseRequestEndedLogsNoError(t *testing.T) {
	verifier, sign := oneSession(t)
	route := func(store secretstore.Store, notifier *recordingNotifier) *http.ServeMux {
		loader := policytest.Loader(store)
		cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		api.Register(mux, api.Deps{PublicURL: oneSessionBroker, Proof: verifier, Policy: cur, SecretsStore: aws.Name, SecretsPrefix: policytest.Prefix, SettingsFields: awsSettings(t), NotifyReread: notifier.notify})
		return mux
	}
	signed := func(ctx context.Context, name string) *http.Request {
		path := "/v1/secrets/" + name + "/reread"
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, path, nil)
		request.Header.Set("Proof", sign(http.MethodPost, oneSessionBroker+path))
		return request
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	local, notifier := memory.New(), &recordingNotifier{}
	mux := route(abandoningDescriber{Store: local, cancel: cancel}, notifier)
	valueCtx, cancelValue := context.WithCancel(context.Background())
	defer cancelValue()
	valueLocal, valueNotifier := memory.New(), &recordingNotifier{}
	valueMux := route(abandoningReader{Store: valueLocal, cancel: cancelValue}, valueNotifier)
	valueLocal.Put(policytest.TypeSecret("APP_KEY", testApprover, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	logged := policytest.CaptureLog(t)
	registry := metrics.New()
	answers := answer.NewAnswers(registry)

	for _, ended := range []struct {
		during   string
		mux      *http.ServeMux
		ctx      context.Context
		name     string
		notifier *recordingNotifier
		notified []string
	}{
		{"its metadata read", mux, ctx, "NEW_KEY", notifier, nil},
		{"its value read", valueMux, valueCtx, "APP_KEY", valueNotifier, []string{"APP_KEY"}},
	} {
		got := httptest.NewRecorder()
		answer.Middleware(ended.mux, answers).ServeHTTP(got, signed(ended.ctx, ended.name))
		if got.Code != http.StatusServiceUnavailable || decode[wireError](t, got.Body.Bytes()).Code != "REQUEST_ENDED" || strings.Contains(logged.String(), "reread secret failed") {
			t.Fatalf("a reread whose caller went away during %s: %d %s, logged %q; want 503 REQUEST_ENDED and no line", ended.during, got.Code, strings.TrimSpace(got.Body.String()), logged.String())
		}
		if got := ended.notifier.recorded(); !slices.Equal(got, ended.notified) {
			t.Fatalf("a reread whose caller went away during %s notified %q, want %q", ended.during, got, ended.notified)
		}
	}
	scrape := httptest.NewRecorder()
	registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := `broker_answers_total{outcome="cancelled",code="HTTP_503",caller_class="session"} 2` + "\n"; !strings.Contains(scrape.Body.String(), want) {
		t.Fatalf("the two rereads whose callers went away are counted\n%s\nwant %s", scrape.Body.String(), want)
	}

	failed := httptest.NewRecorder()
	mux.ServeHTTP(failed, signed(context.Background(), "NEW_KEY"))
	if failed.Code != http.StatusInternalServerError || !strings.Contains(logged.String(), "ERROR broker: reread secret failed") {
		t.Fatalf("a reread Secrets Manager failed for a live caller: %d, logged %q; want 500 and the ERROR line", failed.Code, logged.String())
	}
	if got := notifier.recorded(); len(got) != 0 {
		t.Fatalf("a reread Secrets Manager failed notified %q, want nobody", got)
	}
}

type stallingDescriber struct{ secretstore.Store }

func (stallingDescriber) Describe(ctx context.Context, _ string, _ secretstore.ReadOptions) (secretstore.Listing, error) {
	<-ctx.Done()
	return secretstore.Listing{}, fmt.Errorf("operation error Secrets Manager: DescribeSecret, %w", ctx.Err())
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestARereadThatPassesTheRequestBoundIsAFailure(t *testing.T) {
	verifier, sign := oneSession(t)
	cur, err := policy.NewCurrent(t.Context(), policytest.Loader(stallingDescriber{Store: memory.New()}), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	api.Register(mux, api.Deps{PublicURL: oneSessionBroker, Proof: verifier, Policy: cur, SecretsStore: aws.Name, SecretsPrefix: policytest.Prefix, SettingsFields: awsSettings(t), NotifyReread: (&recordingNotifier{}).notify})
	registry := metrics.New()
	answers := answer.NewAnswers(registry)
	logged := policytest.CaptureLog(t)

	bound, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	path := "/v1/secrets/NEW_KEY/reread"
	request := httptest.NewRequestWithContext(bound, http.MethodPost, path, nil)
	request.Header.Set("Proof", sign(http.MethodPost, oneSessionBroker+path))
	got := httptest.NewRecorder()
	answer.Middleware(mux, answers).ServeHTTP(got, request)
	if got.Code != http.StatusInternalServerError || !strings.Contains(logged.String(), "ERROR broker: reread secret failed") {
		t.Fatalf("a reread whose store outlasted the request's bound: %d %s, logged %q; want 500 and the ERROR line", got.Code, strings.TrimSpace(got.Body.String()), logged.String())
	}
	scrape := httptest.NewRecorder()
	registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := `broker_answers_total{outcome="failed",code="HTTP_500",caller_class="session"} 1` + "\n"; !strings.Contains(scrape.Body.String(), want) || strings.Contains(scrape.Body.String(), `outcome="cancelled"`) {
		t.Fatalf("the reread that outlasted its bound is counted\n%s\nwant %s and nothing cancelled", scrape.Body.String(), want)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestARereadOfAWordWhoseOwnReadFailsTellsThePeers(t *testing.T) {
	verifier, sign := oneSession(t)
	const owner = "alice@example.com"
	local := memory.New(policytest.Secret("github.alice", owner, policy.TierAgent, "plain-v1"))
	denied := secretstoretest.Failing{Store: local, DescribeErr: errors.New("operation error Secrets Manager: DescribeSecret, AccessDeniedException"), DescribeID: policytest.ID("github.alice.read")}
	cur, err := policy.NewCurrent(t.Context(), policytest.Loader(denied), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	notifier := &recordingNotifier{}
	mux := http.NewServeMux()
	api.Register(mux, api.Deps{PublicURL: oneSessionBroker, Proof: verifier, Policy: cur, SecretsStore: aws.Name, SecretsPrefix: policytest.Prefix, SettingsFields: awsSettings(t), NotifyReread: notifier.notify})
	logged := policytest.CaptureLog(t)

	local.Put(policytest.Secret("github.alice", owner, policy.TierHuman, "plain-v2"))
	path := "/v1/secrets/github.alice.read/reread"
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, nil)
	request.Header.Set("Proof", sign(http.MethodPost, oneSessionBroker+path))
	got := httptest.NewRecorder()
	mux.ServeHTTP(got, request)
	if got.Code != http.StatusInternalServerError || !strings.Contains(logged.String(), "broker: reread secret failed") {
		t.Fatalf("a reread of a word whose own read failed: %d %s, logged %q; want 500 and the ERROR line", got.Code, strings.TrimSpace(got.Body.String()), logged.String())
	}
	if got := cur.Get().Secrets["github.alice"].Tier; got != policy.TierHuman {
		t.Fatalf("the live github.alice's tier = %s; want human, which the App's reread merged", got)
	}
	if got, want := notifier.recorded(), []string{"github.alice.read"}; !slices.Equal(got, want) {
		t.Fatalf("a reread of a word whose own read failed after its App merged notified %q, want %q", got, want)
	}
}

const oneSessionBroker = "https://broker.example"

func oneSession(t *testing.T) (*proof.Verifier, func(method, url string) string) {
	t.Helper()
	const enrollmentID = "00000000-0000-4000-8000-00000000a11e"
	key := newSigningKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	verifier := &proof.Verifier{
		Skew: time.Minute,
		Lookup: func(_ context.Context, id string) (proof.Enrollment, bool, error) {
			return proof.Enrollment{Thumbprint: thumbprint}, id == enrollmentID, nil
		},
		Replay: func(context.Context, string, time.Time) (bool, error) { return true, nil },
	}
	return verifier, func(method, url string) string {
		signed, err := proof.Sign(key, enrollmentID, method, url, time.Now())
		if err != nil {
			t.Fatalf("proof.Sign: %v", err)
		}
		return signed
	}
}

type abandoningDescriber struct {
	secretstore.Store
	cancel context.CancelFunc
}

func (d abandoningDescriber) Describe(ctx context.Context, _ string, _ secretstore.ReadOptions) (secretstore.Listing, error) {
	d.cancel()
	if err := ctx.Err(); err != nil {
		return secretstore.Listing{}, fmt.Errorf("operation error Secrets Manager: DescribeSecret, %w", err)
	}
	return secretstore.Listing{}, errors.New("operation error Secrets Manager: DescribeSecret, ThrottlingException")
}

type abandoningReader struct {
	secretstore.Store
	cancel context.CancelFunc
}

func (r abandoningReader) Read(ctx context.Context, _ string, _ secretstore.ReadOptions) (string, error) {
	r.cancel()
	return "", fmt.Errorf("operation error Secrets Manager: GetSecretValue, %w", ctx.Err())
}

func postReread(t *testing.T, ts *testServer, name string, headers map[string]string) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/secrets/"+name+"/reread", nil)
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, body
}

// If this test fails because it is brittle, delete it.
func TestOneAddressNeverOutlastsTheSharedRereadBucket(t *testing.T) {
	t.Parallel()
	for _, shared := range []time.Duration{time.Second, 4 * time.Second} {
		t.Run(shared.String(), func(t *testing.T) {
			ts := newTestServerWith(t, func(d *api.Deps) {
				d.RereadOverallLimit = &ratelimit.Limit{Every: shared, Burst: 1000}
				d.TrustedProxyHeader = "X-Forwarded-For"
			})
			want := fmt.Sprintf("%d", int(2*shared/time.Second))
			from := map[string]string{"X-Forwarded-For": "203.0.113.7"}
			for sent := 1; sent <= 400; sent++ {
				status, headers, body := postReread(t, ts, "WORKER_TOKEN", from)
				if status == http.StatusAccepted {
					continue
				}
				if status != http.StatusTooManyRequests || decode[wireError](t, body).Code != "RATE_LIMITED" {
					t.Fatalf("reread %d from one address against a shared bucket of %s = %d %s; want 202 until that address's own bucket refuses",
						sent, shared, status, body)
				}
				if got := headers.Get("Retry-After"); got != want {
					t.Fatalf("one address's own reread bucket refuses with Retry-After %q against a shared bucket refilling every %s; want %q — the address bucket refills at half the shared bucket this process mounts, so that no single unauthenticated address can hold the fleet's reread budget at zero and so that a deployment is not tightened by a bucket it does not mount",
						got, shared, want)
				}
				return
			}
			t.Fatalf("400 rereads from one address and its own bucket never refused; the row cannot read a rate it never meets")
		})
	}
}

func TestRereadIsRateLimitedAcrossEveryAddress(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.RereadOverallLimit = &ratelimit.Limit{Every: time.Hour, Burst: 2}
		d.TrustedProxyHeader = "X-Forwarded-For"
	})
	for _, address := range []string{"198.51.100.1", "198.51.100.2"} {
		if status, _, body := postReread(t, ts, "WORKER_TOKEN", map[string]string{"X-Forwarded-For": address}); status != http.StatusAccepted {
			t.Fatalf("reread from %s: %d %s, want 202 (its own first reread)", address, status, body)
		}
	}
	status, headers, body := postReread(t, ts, "WORKER_TOKEN", map[string]string{"X-Forwarded-For": "198.51.100.3"})
	if status != http.StatusTooManyRequests || headers.Get("Retry-After") != "3600" || decode[wireError](t, body).Code != "RATE_LIMITED" {
		t.Fatalf("third address: %d Retry-After=%q %s, want 429 RATE_LIMITED with Retry-After 3600 past the broker-wide burst", status, headers.Get("Retry-After"), body)
	}
}

func TestOneAddressFloodingItsLimitLeavesOthersTheirRereads(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.RereadLimit = &ratelimit.Limit{Every: time.Hour, Burst: 1}
		d.RereadOverallLimit = &ratelimit.Limit{Every: time.Hour, Burst: 2}
		d.TrustedProxyHeader = "X-Forwarded-For"
	})
	flooder := map[string]string{"X-Forwarded-For": "198.51.100.1"}
	if status, _, body := postReread(t, ts, "WORKER_TOKEN", flooder); status != http.StatusAccepted {
		t.Fatalf("flooder's first reread: %d %s", status, body)
	}
	for i := range 5 {
		if status, headers, body := postReread(t, ts, "WORKER_TOKEN", flooder); status != http.StatusTooManyRequests || headers.Get("Retry-After") != "3600" || decode[wireError](t, body).Code != "RATE_LIMITED" {
			t.Fatalf("flooder's reread %d: %d Retry-After=%q %s, want 429 RATE_LIMITED from its own bucket", i+2, status, headers.Get("Retry-After"), body)
		}
	}
	if status, _, body := postReread(t, ts, "WORKER_TOKEN", map[string]string{"X-Forwarded-For": "198.51.100.2"}); status != http.StatusAccepted {
		t.Fatalf("another address's first reread after the flood: %d %s, want 202", status, body)
	}
}

type recordingNotifier struct {
	mu    sync.Mutex
	names []string
}

func (n *recordingNotifier) notify(ctx context.Context, name string, _ []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if err := ctx.Err(); err != nil {
		name = name + " (on an ended context: " + err.Error() + ")"
	}
	n.names = append(n.names, name)
}

func (n *recordingNotifier) recorded() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.names)
}

func TestRereadNotifiesEveryOtherPodOnEvery200(t *testing.T) {
	t.Parallel()
	notifier := &recordingNotifier{}
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.NotifyReread = notifier.notify
		d.RereadOverallLimit = &rereadsFreely
	})
	ts.Secrets.Put(policytest.Secret("NEW_KEY", testApprover, policy.TierAgent, "v1"))

	if status, body := ts.sessionReread(t, "NEW_KEY"); status != http.StatusOK {
		t.Fatalf("reread of a name the broker now serves: %d %s, want 200", status, body)
	}
	status, body := ts.sessionReread(t, "MISSING_KEY")
	if r := decode[wireReread](t, body); status != http.StatusOK || r.Served {
		t.Fatalf("reread of a name the broker does not serve: %d %+v, want 200 served=false", status, r)
	}
	if status, body := ts.req(t, http.MethodPost, "/v1/secrets/not_a_name/reread", nil, nil); status != http.StatusBadRequest || decode[wireError](t, body).Code != "SECRET_NAME_INVALID" {
		t.Fatalf("malformed name: %d %s, want 400 SECRET_NAME_INVALID", status, body)
	}
	if got := notifier.recorded(); !slices.Equal(got, []string{"NEW_KEY", "MISSING_KEY"}) {
		t.Fatalf("notified %q, want exactly one notification per 200, in order, and none for the refused name", got)
	}
}

func TestARereadTheLimiterRefusesNotifiesNobody(t *testing.T) {
	t.Parallel()
	notifier := &recordingNotifier{}
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.NotifyReread = notifier.notify
		d.RereadOverallLimit = &ratelimit.Limit{Every: time.Hour, Burst: 1}
	})
	if status, body := ts.sessionReread(t, "WORKER_TOKEN"); status != http.StatusOK {
		t.Fatalf("first reread: %d %s, want 200", status, body)
	}
	for i := range 3 {
		if status, _, body := postReread(t, ts, "WORKER_TOKEN", nil); status != http.StatusTooManyRequests {
			t.Fatalf("reread %d past the drained bucket: %d %s, want 429", i+2, status, body)
		}
	}
	if got := notifier.recorded(); !slices.Equal(got, []string{"WORKER_TOKEN"}) {
		t.Fatalf("notified %q, want only the one reread that happened", got)
	}
}
