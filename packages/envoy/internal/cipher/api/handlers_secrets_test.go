package api_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/sjawhar/envoy/internal/cipher/settingsfields"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

// wireSettings is GET /v1/settings's answer as the CLI reads it, with approver_fields as Dispatch
// reads it.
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

// wireReread is POST /v1/secrets/{name}/reread's answer.
type wireReread struct {
	Name   string `json:"name"`
	Served bool   `json:"served"`
	Reason string `json:"reason"`
	Type   string `json:"type"`
}

// TestSettingsAnswersTheNamespaceAndKey pins GET /v1/settings for a broker on AWS Secrets
// Manager: the store, the prefix, the key ARN with its account and region, secret_type_tag,
// which says this broker reads a secret's type from the type tag, so agent-secrets writes a typed
// secret through it (a broker from before the tag sends no such field), and approver_fields,
// which says this broker takes the approver fields in a machine login's approve (a broker from
// before them answers no such field and refuses them).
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
	// The AWS fields are omitted, not empty, so a client reading the raw body sees no AWS key.
	if strings.Contains(string(body), "kms_key_name") || strings.Contains(string(body), "gcp_project") {
		t.Fatalf("an AWS broker's settings carry GCP fields: %s", body)
	}
}

// TestSettingsAnswersTheGCPStore pins GET /v1/settings for a broker on Google Secret Manager: the
// store's name, the prefix, the Cloud KMS key's name and the project number cut from the prefix,
// with none of the AWS fields, and secret_type_tag and approver_fields, as on AWS.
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

// A machine learns the audience for its identity token from the broker's settings,
// alongside the configured secret store's own fields.
func TestSettingsNameTheGoogleExchangeAudienceOnEitherStore(t *testing.T) {
	t.Parallel()
	for _, b := range backends.All() {
		t.Run(b.ID(), func(t *testing.T) {
			store := storeEnvs[b.ID()]
			read := func(t *testing.T, env map[string]string) map[string]any {
				t.Helper()
				cur, err := policy.NewCurrent(t.Context(), policytest.Loader(memory.New()), time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				mux := http.NewServeMux()
				deps := storeDeps(t, b.ID())
				deps.Policy = cur
				config, err := boot.Load(func(key string) string { return env[key] })
				if err != nil {
					t.Fatal(err)
				}
				identities, err := boot.Open(t.Context(), config, func(context.Context, string) (*oidc.Keys, error) {
					return &oidc.Keys{}, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := settingsfields.Merge(deps.SettingsFields, identities.SettingsFields); err != nil {
					t.Fatal(err)
				}
				api.Register(mux, deps)
				srv := httptest.NewServer(mux)
				defer srv.Close()
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/v1/settings", nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := srv.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("status %d: %s", resp.StatusCode, body)
				}
				return decode[map[string]any](t, body)
			}

			got := read(t, map[string]string{
				"BROKER_GOOGLE_OIDC_ISSUER":   "https://accounts.google.com",
				"BROKER_GOOGLE_OIDC_AUDIENCE": "agent-secrets-vm",
				"BROKER_VM_SERVICES":          "example-fleet=example-fleet@example-project.iam.gserviceaccount.com",
			})
			if got["google_exchange_audience"] != "agent-secrets-vm" {
				t.Fatalf("google_exchange_audience = %v, want agent-secrets-vm", got["google_exchange_audience"])
			}
			if got["store"] != b.Name() || got["secrets_prefix"] != store.prefix || got[store.keyField] != store.key {
				t.Fatalf("settings = %v, want store %s, prefix %s and %s = %s", got, b.Name(), store.prefix, store.keyField, store.key)
			}
			if _, ok := got["kubernetes_exchange_audience"]; ok {
				t.Fatal("settings advertised a Kubernetes exchange audience")
			}

			withoutIdentity := read(t, nil)
			for _, field := range []string{"google_exchange_audience", "kubernetes_exchange_audience"} {
				if value, ok := withoutIdentity[field]; ok {
					t.Errorf("settings with no machine identity advertised %s = %v", field, value)
				}
			}
		})
	}
}

// rereadsFreely is the broker-wide bucket a row about what a reread *answers* mounts, so that
// row never meets the production sizing of a bucket it is not about. The production figure is
// the store's whole fleet budget divided by the pods the process counts (api.RereadOverallFor):
// a burst of ten refilled one a second at two pods, and slower above that. It is sized for the
// fleet rather than for a test: a row driving several rereads back to back, and any row that
// later drives one more, would be answered by a limiter rather than by the handler it is
// testing, and would go red on a sizing change that was correct. The rows that *are* about the
// limiter inject a bucket of their own in the same way, with no tokens left in it.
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
	// A name whose Secrets Manager name would pass the 512-character limit names no secret.
	tooLong := "A" + strings.Repeat("B", 512-len(policytest.Prefix))
	if status, body = ts.req(t, http.MethodPost, "/v1/secrets/"+tooLong+"/reread", nil, nil); status != http.StatusBadRequest || decode[wireError](t, body).Code != "SECRET_NAME_INVALID" {
		t.Fatalf("over-long name: %d %s, want 400 SECRET_NAME_INVALID", status, body)
	}
	// A dotted name that breaks the rules of one names no secret either: a label that holds an
	// underscore, and a name of 201 characters. The control is a dotted name no secret carries,
	// which is a name, so a session's reread of it reads the store and answers it absent.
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

// TestARereadNamesTheTypeItServes: a reread's answer names the type the broker serves the secret
// as, and none for a stored secret, so a person who retags a secret to a type can tell a reread
// that read the new tags from one that read them stale. It carries nothing else of the tags. A
// profile of another name uses the secret, as a profile must for the broker to serve it as a
// github-app one, and a reread answers the secret as the store holds it.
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
		// An anthropic-federation secret is served at human tier alone (policy.ReasonTypeHumanTier);
		// every other type at agent tier, as before.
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

// TestARereadWhoseRequestEndedLogsNoError pins that a session's reread whose request ended before
// it finished - its caller went away, or its deadline passed - is answered 503 REQUEST_ENDED,
// counted cancelled and not failed, without the ERROR line "broker: reread secret failed", which
// reports the broker's own failures, as the miss path logs nothing for one, while a reread Secrets
// Manager itself fails for a caller still waiting is still that 500 and that line. A request that
// ends during the value read of a type secret's version the pod has not decoded, once the metadata
// read has served the secret, ended before the reread finished too: it is that 503, not a 200
// answering for a value nobody checked. That reread has merged the tags it read into this pod's
// policy, though, so the other pods are told to reread the name as on a 200, on a context of the
// handler's own; one whose request ended during its metadata read merged nothing and tells
// nobody, nor does the 500.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestARereadWhoseRequestEndedLogsNoError(t *testing.T) {
	verifier, sign := oneSession(t)
	// route is the reread route over a policy of store, telling the other pods through notifier.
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
	// signed is a session's reread of name, on ctx.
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
	// answers counts each answer the recorder sees, as the broker's own server does around this
	// route.
	registry := metrics.New()
	answers := answer.NewAnswers(registry)

	for _, ended := range []struct {
		during   string
		mux      *http.ServeMux
		ctx      context.Context
		name     string
		notifier *recordingNotifier
		// notified is what the other pods were told: nothing for a reread that merged nothing.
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

// stallingDescriber is a store whose Describe answers only once its caller's context ends, as
// Secrets Manager that does not answer does, and then fails with that end.
type stallingDescriber struct{ secretstore.Store }

func (stallingDescriber) Describe(ctx context.Context, _ string, _ secretstore.ReadOptions) (secretstore.Listing, error) {
	<-ctx.Done()
	return secretstore.Listing{}, fmt.Errorf("operation error Secrets Manager: DescribeSecret, %w", ctx.Err())
}

// TestARereadThatPassesTheRequestBoundIsAFailure: a session's reread whose store did not answer
// before its request's bound passed (context.DeadlineExceeded, the end cmd/cipherd's
// withRequestDeadline gives it) waited on a store too slow to answer, which is the broker's to
// report: 500 INTERNAL, the ERROR line "broker: reread secret failed" and an answer counted
// failed, never the cancelled no-line answer of a caller that went away
// (TestARereadWhoseRequestEndedLogsNoError).
//
// The named revert: answer every reread whose context ended as one whose caller went away, and
// this reread writes no line and is counted cancelled.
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

// TestARereadOfAWordWhoseOwnReadFailsTellsThePeers: a session's reread of a name of an access
// word's shape, whose App gets no words, reads the App and then the name itself. When the read of
// the name fails after the App's reread has merged a change, the reread is the broker's failure, a
// 500 INTERNAL and the ERROR line "broker: reread secret failed", and the other pods are told to
// reread the name all the same, since this pod now serves the App's new state
// (policy.ErrWordNameUnread).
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

// oneSessionBroker is the BROKER_PUBLIC_URL of a route a row mounts on a bare mux, which a
// session's proof names (oneSession).
const oneSessionBroker = "https://broker.example"

// oneSession is a proof verifier that knows one live session and nothing else, and that
// session's signer: what a route a row mounts on a bare mux, with no store behind it, needs to
// answer a session's call. Every proof it is shown is fresh, since such a row signs each call
// once.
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
		Lookup: func(_ context.Context, id string) (string, bool, error) {
			return thumbprint, id == enrollmentID, nil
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

// abandoningDescriber is a caller that goes away while the reread's Describe is in flight: it
// ends that caller's context and fails as the AWS SDK does once a context has ended. For a caller
// whose context it does not hold, it fails as a throttled Secrets Manager does.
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

// abandoningReader is a caller that goes away while the reread's value read is in flight, its
// Describe answered: it ends that caller's context and fails as the AWS SDK does once a context
// has ended.
type abandoningReader struct {
	secretstore.Store
	cancel context.CancelFunc
}

func (r abandoningReader) Read(ctx context.Context, _ string, _ secretstore.ReadOptions) (string, error) {
	r.cancel()
	return "", fmt.Errorf("operation error Secrets Manager: GetSecretValue, %w", ctx.Err())
}

// postReread sends one reread of name with headers, answering the status, headers and body: the
// 429 each reread limit answers carries a Retry-After, which testServer.req does not give back.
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

func TestRereadIsRateLimitedPerAddress(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) { d.RereadLimit = &ratelimit.Limit{Every: time.Hour, Burst: 1} })
	if status, body := ts.req(t, http.MethodPost, "/v1/secrets/WORKER_TOKEN/reread", nil, nil); status != http.StatusAccepted {
		t.Fatalf("first reread: %d %s", status, body)
	}
	status, headers, body := postReread(t, ts, "WORKER_TOKEN", nil)
	if status != http.StatusTooManyRequests || headers.Get("Retry-After") != "3600" || decode[wireError](t, body).Code != "RATE_LIMITED" {
		t.Fatalf("second reread: %d Retry-After=%q %s, want 429 RATE_LIMITED with Retry-After 3600", status, headers.Get("Retry-After"), body)
	}
}

// TestOneAddressNeverOutlastsTheSharedRereadBucket pins the ordering the whole fan-out leans on,
// as a relation between the two buckets rather than as two numbers.
//
// POST /v1/secrets/{name}/reread takes no credential (routes_table.go: public), and
// ratelimit.Keyed.AllowBothAt charges a refusal to neither bucket, so a caller that never floods
// and merely keeps succeeding at the rate the broker-wide bucket refills holds that bucket at
// zero for ever and is never refused itself. While it is empty no narrowing retag reaches any
// pod before that pod's own five-minute reload, which is the one thing this fan-out exists to
// prevent. So one address's own sustained rate has to be strictly less than the shared bucket's,
// and by enough that holding it down takes more than one address: the rule is that the address
// bucket refills at half the rate of the shared bucket THIS PROCESS MOUNTS.
//
// It has to be the mounted bucket and not a constant, because no constant is what a process
// mounts: cmd/cipherd divides the Secret Manager fleet budget under gcp-secret-manager and the
// default one otherwise, and each pod divides whichever it has by the pods it counts. An
// address limit derived from the Google figure alone makes every AWS deployment pay a fourfold
// tightening for a Secret Manager quota it never touches, one derived from the default figure
// alone leaves a single address able to hold a Secret Manager fleet's budget at zero, and one
// derived at a fixed replica count drifts from the bucket the process really runs as the count
// moves.
//
// Retry-After is the observable: it carries the refusing bucket's own Every
// (ratelimit.RetryAfterSeconds, which every bucket refusal of that package carries), so it says
// which bucket refused and at what rate, which nothing else in the answer does. The mounted
// shared bucket is given a depth no row here can reach, so the only refusal this can meet is the
// address's own. The two rates it drives are the two stores' sizings at two pods; the relation
// is the same at every count, since RereadRate moves both buckets together.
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

// TestRereadIsRateLimitedAcrossEveryAddress pins the broker-wide bound. Every reread takes the
// policy's writer lock, so a flood spread over addresses that are each on their first reread —
// well inside their own limit — is refused all the same, and names the broker-wide bucket's own
// Retry-After.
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

// TestOneAddressFloodingItsLimitLeavesOthersTheirRereads pins the order the two buckets are taken
// in: a reread its own address's bucket refuses spends nothing of the broker-wide one, so one
// address flooding past its own limit does not refuse another address's first reread.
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
		if status, headers, body := postReread(t, ts, "WORKER_TOKEN", flooder); status != http.StatusTooManyRequests || headers.Get("Retry-After") != "3600" {
			t.Fatalf("flooder's reread %d: %d Retry-After=%q %s, want 429 from its own bucket", i+2, status, headers.Get("Retry-After"), body)
		}
	}
	if status, _, body := postReread(t, ts, "WORKER_TOKEN", map[string]string{"X-Forwarded-For": "198.51.100.2"}); status != http.StatusAccepted {
		t.Fatalf("another address's first reread after the flood: %d %s, want 202", status, body)
	}
}

// recordingNotifier stands in for the Postgres fan-out cmd/cipherd wires into Deps.NotifyReread
// (internal/cipher/reread's Notifier), recording the names it was asked to send. The handler
// calls it on a context of its own rather than the request's, from the server's own goroutine, so
// the names are taken under a mutex; a context already ended when the call arrives is recorded as
// its own entry, so a fan-out wrongly riding the request's context fails the comparison rather
// than passing unnoticed.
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

// TestRereadNotifiesEveryOtherPodOnEvery200 pins the fan-out's decision that it fires on every
// reread a session waits on and is answered 200: a name this broker now serves and a name it does
// not are both changes a peer must learn of, and the handler cannot tell "unchanged" from
// "changed" without a verdict RefreshOne does not report. A name no secret can carry rereads
// nothing, so it notifies nobody.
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
	// MISSING_KEY is a well-formed name no secret under the prefix carries: still a 200, with
	// served=false, and still a notification, since a peer that does serve it must drop it.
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

// TestARereadTheLimiterRefusesNotifiesNobody pins that the 429 a drained bucket writes before any
// work sends nothing either: no reread happened on this pod, so there is nothing for a peer to
// copy, and a flood the limiter exists to stop must not reach the other pods through the fan-out.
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
