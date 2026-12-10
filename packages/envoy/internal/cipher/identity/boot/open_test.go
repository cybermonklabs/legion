package boot_test

import (
	"bytes"
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// countingKeys reads each issuer's keys through oidc.NewKeys and counts the reads per issuer.
type countingKeys struct {
	mu    sync.Mutex
	reads map[string]int
	arm   oidc.WaitArm
}

func (k *countingKeys) keys(ctx context.Context, issuer string) (*oidc.Keys, error) {
	k.mu.Lock()
	k.reads[issuer]++
	k.mu.Unlock()
	return oidc.NewKeys(ctx, issuer, oidc.WithWaitArm(k.arm))
}

// issuers is one stand-in issuer for each provider's tokens.
type issuers struct{ cluster, google, github *oidctest.Issuer }

func newIssuers(t *testing.T) issuers {
	t.Helper()
	i := issuers{cluster: oidctest.New(t), google: oidctest.New(t), github: oidctest.New(t)}
	i.cluster.PublishKey(t, "cluster-key")
	i.google.PublishKey(t, "google-key")
	i.github.PublishKey(t, "github-key")
	return i
}

// settingsOf is every provider's settings read from env, as the broker reads them from its
// environment (Load); a variable env does not name is unset.
func settingsOf(t *testing.T, env map[string]string) boot.Settings {
	t.Helper()
	settings, err := boot.Load(func(name string) string { return env[name] })
	if err != nil {
		t.Fatalf("boot.Load: %v", err)
	}
	return settings
}

// everyIssuer is the environment naming every issuer and every audience the providers read.
func everyIssuer(i issuers) map[string]string {
	return map[string]string{
		"BROKER_K8S_OIDC_ISSUER": i.cluster.URL(), "BROKER_K8S_OIDC_AUDIENCE": "broker",
		"BROKER_EXCHANGE_K8S_AUDIENCE": "broker-exchange",
		"BROKER_GOOGLE_OIDC_ISSUER":    i.google.URL(), "BROKER_GOOGLE_OIDC_AUDIENCE": "broker-machines",
		"BROKER_SIGNIN_DEVICE_AUDIENCE":   "broker-signin",
		"BROKER_VM_SERVICES":              "example-fleet=example-fleet@example-project.iam.gserviceaccount.com",
		"BROKER_EXCHANGE_GITHUB_ISSUER":   i.github.URL(),
		"BROKER_EXCHANGE_GITHUB_AUDIENCE": "broker-ci",
	}
}

// TestOpenBuildsEachProviderFromItsSettings: Open reads Google's and GitHub's keys once each through
// keysFor, and the cluster's through none of them, since the kubernetes provider reads its issuers
// itself, and builds every provider of the build from the broker's settings: the four subject token
// types and the machine actor type, the API's callers in the providers' order, and the pod verifier.
func TestOpenBuildsEachProviderFromItsSettings(t *testing.T) {
	i := newIssuers(t)
	reads := &countingKeys{reads: map[string]int{}, arm: testwait.BoundArm(t)}
	b, err := boot.Open(context.Background(), settingsOf(t, everyIssuer(i)), reads.keys)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	var names []string
	for _, tt := range b.Registry.TokenTypes() {
		names = append(names, tt.Name)
	}
	// The providers' order, which is the order their listings join the policy (listingRank): the
	// exchange registers the types by name, so their order decides nothing a caller sees.
	want := []string{
		oauthwire.SubjectTokenTypeKubernetes,
		oauthwire.SubjectTokenTypeGitHub,
		oauthwire.SubjectTokenTypeGoogle, oauthwire.SubjectTokenTypePerson, oauthwire.ActorTokenTypeMachine,
	}
	if !slices.Equal(names, want) {
		t.Errorf("TokenTypes() = %v, want %v", names, want)
	}
	var callers []identity.Kind
	for _, caller := range b.Registry.Callers(identity.UseAPI) {
		callers = append(callers, caller.Kind())
	}
	if !slices.Equal(callers, []identity.Kind{"kubernetes", "google"}) {
		t.Errorf("Callers(UseAPI) = %v, want kubernetes then google", callers)
	}
	if b.Pods == nil {
		t.Error("Pods = nil, want the cluster's pod verifier")
	}
	if b.PodRegistration != nil {
		t.Error("PodRegistration is set with no BROKER_POD_REGISTRATION_AUDIENCE")
	}
	for issuer, want := range map[string]int{i.cluster.URL(): 0, i.google.URL(): 1, i.github.URL(): 1} {
		if reads.reads[issuer] != want {
			t.Errorf("Open read the keys of %s %d times through keysFor, want %d", issuer, reads.reads[issuer], want)
		}
	}
}

// TestOpenReadsNoIssuerItIsNotTold: a broker told about no issuer reads no key set, registers
// every type unconfigured, has no pod verifier and authenticates no API or NATS caller.
func TestOpenReadsNoIssuerItIsNotTold(t *testing.T) {
	reads := &countingKeys{reads: map[string]int{}, arm: testwait.BoundArm(t)}
	b, err := boot.Open(context.Background(), settingsOf(t, nil), reads.keys)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if len(reads.reads) != 0 || len(b.Registry.TokenTypes()) != 0 || b.Pods != nil ||
		len(b.Registry.Callers(identity.UseAPI)) != 0 || len(b.Registry.Callers(identity.UseNATS)) != 0 {
		t.Errorf("Open(no issuer) read %v, registered %v, pods %v, callers %v/%v; want nothing",
			reads.reads, b.Registry.TokenTypes(), b.Pods, b.Registry.Callers(identity.UseAPI), b.Registry.Callers(identity.UseNATS))
	}
	subject, actor := b.Registry.TokenTypeNames()
	if len(subject) != 4 || len(actor) != 1 {
		t.Errorf("TokenTypeNames() = %v, %v; want every registered type, configured or not", subject, actor)
	}
}

// TestOpenAnswersTheGoogleExchangeAudienceOnlyWhereAMachineIsListed: the google provider adds
// google_exchange_audience to GET /v1/settings, BROKER_GOOGLE_OIDC_AUDIENCE where an entry lists a
// machine the exchange may mint a credential for, and nothing where the audience is set for an API
// caller alone: a client that read it then would mint a token the exchange refuses.
func TestOpenAnswersTheGoogleExchangeAudienceOnlyWhereAMachineIsListed(t *testing.T) {
	i := newIssuers(t)
	listed := everyIssuer(i)
	// An API caller's audience alone: the same environment with no VM service listed.
	callerOnly := withEnv(everyIssuer(i), map[string]string{"BROKER_VM_SERVICES": "", "BROKER_SIGNIN_DEVICE_AUDIENCE": ""})
	for _, c := range []struct {
		name string
		env  map[string]string
		want map[string]string
	}{
		{name: "a listed machine", env: listed, want: map[string]string{"google_exchange_audience": "broker-machines"}},
		{name: "an API caller's audience alone", env: callerOnly, want: map[string]string{}},
		{name: "no Google issuer", env: nil, want: map[string]string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, err := boot.Open(context.Background(), settingsOf(t, c.env), (&countingKeys{reads: map[string]int{}, arm: testwait.BoundArm(t)}).keys)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if !maps.Equal(b.SettingsFields, c.want) || b.SettingsFields == nil {
				t.Errorf("SettingsFields = %v, want %v (and a map, never nil)", b.SettingsFields, c.want)
			}
		})
	}
}

// exampleVMAccount is the one VM service account the discovery rows bind, a placeholder: no real
// account, project or instance name appears in a test.
const exampleVMAccount = "example-fleet@example-project.iam.gserviceaccount.com"

// vmEnv is the broker's environment with cluster as its one cluster issuer, a bare URL, and, when
// audience is set, one VM service: example-fleet, run by exampleVMAccount in example-project as
// example-vm-*, with Google's own issuer, which the google provider reads for
// BROKER_GOOGLE_OIDC_ISSUER unset.
func vmEnv(cluster, audience string) map[string]string {
	env := map[string]string{
		"BROKER_K8S_OIDC_ISSUER": cluster, "BROKER_K8S_OIDC_AUDIENCE": "example-broker-pod",
		"BROKER_EXCHANGE_K8S_AUDIENCE": "example-broker-exchange",
	}
	if audience != "" {
		env["BROKER_GOOGLE_OIDC_AUDIENCE"] = audience
		env["BROKER_VM_SERVICES"] = "example-fleet=" + exampleVMAccount
		env["BROKER_VM_PROJECTS"] = exampleVMAccount + "=example-project"
		env["BROKER_VM_INSTANCES"] = exampleVMAccount + "=example-vm-*"
	}
	return env
}

// localCluster is a cluster issuer this process serves, for a row whose boot reads the clusters'
// issuers over HTTP: a placeholder host would leave that read waiting on a name no resolver holds.
func localCluster(t *testing.T) (*oidctest.Issuer, *oidctest.Key) {
	t.Helper()
	cluster := oidctest.New(t)
	return cluster, cluster.PublishKey(t, "cluster-key")
}

// localClusterURL is the URL of a localCluster, for a row that mints none of its tokens.
func localClusterURL(t *testing.T) string {
	t.Helper()
	cluster, _ := localCluster(t)
	return cluster.URL()
}

// discovery is a KeysFunc that records each issuer whose keys are asked for and answers a key
// source of its own for each, reading nothing.
type discovery struct {
	asked []string
	keys  map[string]*oidc.Keys
}

func (d *discovery) keysFor(_ context.Context, issuer string) (*oidc.Keys, error) {
	d.asked = append(d.asked, issuer)
	if d.keys == nil {
		d.keys = map[string]*oidc.Keys{}
	}
	d.keys[issuer] = &oidc.Keys{}
	return d.keys[issuer], nil
}

// captureLog sends slog's default logger to a buffer until t ends.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	return &logged
}

// keysOf is the key source the exchange resolves a subject token of tokenType against, nil for a
// type registered unconfigured.
func keysOf(b boot.Boot, tokenType string) identity.KeySource {
	tt, _, _ := b.Registry.TokenType(tokenType)
	return tt.Keys
}

// TestWithNoGoogleAudienceTheBrokerDiscoversOneIssuer: with one bare cluster issuer URL and no
// Google audience, the broker reads that one issuer at boot and logs one line naming its URL and
// that it was read; reads no key set through keysFor; builds the pod verifier over it, which
// verifies that issuer's tokens and names the issuer's empty name; registers the exchange's type
// for that issuer alone, Issuer set, on the provider's own read of it; holds no Google key set; and
// logs nothing about Google. The provider's reads of the issuer wait at the test's give-up
// (Settings.WithWaitArm), so a slow local issuer is not read=false at Boot's own bound.
func TestWithNoGoogleAudienceTheBrokerDiscoversOneIssuer(t *testing.T) {
	logged := captureLog(t)
	cluster, clusterKey := localCluster(t)
	d := &discovery{}
	b, err := boot.Open(t.Context(), settingsOf(t, vmEnv(cluster.URL(), "")).WithWaitArm(testwait.BoundArm(t)), d.keysFor)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.asked) != 0 {
		t.Fatalf("read the key sets of %v through keysFor, want none: the cluster's issuer is the kubernetes provider's own to read, and there is no Google issuer", d.asked)
	}
	wantLine := `msg="broker: kubernetes issuer" url=` + cluster.URL() + ` read=true`
	if lines := strings.Count(logged.String(), `msg="broker: kubernetes issuer"`); lines != 1 || !strings.Contains(logged.String(), wantLine) {
		t.Fatalf("log = %q, want one line holding %q: the one issuer, read at boot", logged, wantLine)
	}
	if b.Pods == nil {
		t.Fatal("Pods = nil; want a pod verifier for the cluster's issuer")
	}
	token := cluster.Mint(t, clusterKey, cluster.Claims("system:serviceaccount:example:example-sa", "example-broker-pod"))
	if claims, err := b.Pods.VerifyAccount(context.Background(), token); err != nil || claims.Subject != "system:serviceaccount:example:example-sa" || claims.Issuer != "" {
		t.Fatalf("the pod verifier on a token of the cluster's issuer = %+v, %v; want it verified, naming the issuer's empty name", claims, err)
	}
	tt, _, _ := b.Registry.TokenType(oauthwire.SubjectTokenTypeKubernetes)
	if tt.Issuer != cluster.URL() || tt.Issuers != nil || tt.Keys == nil || tt.Audience != "example-broker-exchange" {
		t.Fatalf("the exchange's kubernetes type = issuer %q, issuers %+v, keys %v, audience %q; want the one bare issuer, its keys and the exchange audience", tt.Issuer, tt.Issuers, tt.Keys, tt.Audience)
	}
	if keys := keysOf(b, oauthwire.SubjectTokenTypeGoogle); keys != nil {
		t.Fatalf("the exchange was handed a Google key set (%v) with no Google audience; it must then register no Google subject token type", keys)
	}
	if strings.Contains(strings.ToLower(logged.String()), "google") {
		t.Fatalf("log with no Google audience names Google:\n%s", logged)
	}
}

// armDepth is the context key under which a recordingArm marks the contexts it answers with how
// many of its own calls they run under.
type armDepth struct{}

// armCall is one call of a recordingArm: the bound it was given and how many of the arm's own
// contexts the context it was given already ran under.
type armCall struct {
	bound time.Duration
	under int
}

// recordingArm is an oidc.WaitArm that records each call and then waits as inner does, so a read
// it arms ends where inner ends it and waits on no delay of its own.
type recordingArm struct {
	inner oidc.WaitArm
	mu    sync.Mutex
	calls []armCall
}

func (r *recordingArm) arm(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	under, _ := ctx.Value(armDepth{}).(int)
	r.mu.Lock()
	r.calls = append(r.calls, armCall{bound: bound, under: under})
	r.mu.Unlock()
	return r.inner(context.WithValue(ctx, armDepth{}, under+1), bound)
}

func (r *recordingArm) recorded() []armCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// TestOpenGivesTheSettingsWaitArmToTheClusterIssuers: an arm the settings carry
// (Settings.WithWaitArm) reaches the kubernetes provider Open builds, which reads its cluster's
// issuer itself: Boot's try of that issuer asks it, on Open's own context, and so does the
// discovery attempt that try makes, inside it; a pod token's verification then asks it for the
// key-set read, with oidc.DefaultKeysFetchTimeout. The arm records each call and waits as
// testwait.BoundArm does, and the local issuer answers at once, so no read waits on a delay.
func TestOpenGivesTheSettingsWaitArmToTheClusterIssuers(t *testing.T) {
	cluster, clusterKey := localCluster(t)
	arm := &recordingArm{inner: testwait.BoundArm(t)}
	b, err := boot.Open(t.Context(), settingsOf(t, vmEnv(cluster.URL(), "")).WithWaitArm(arm.arm), (&discovery{}).keysFor)
	if err != nil {
		t.Fatal(err)
	}
	booted := arm.recorded()
	if len(booted) != 2 || booted[0].under != 0 || booted[1].under != 1 || booted[0].bound <= 0 || booted[1].bound != booted[0].bound {
		t.Fatalf("Open asked the arm %+v, want two calls of one discovery attempt's bound: Boot's try on Open's context (under 0), then the set's discovery attempt inside that try (under 1)", booted)
	}
	token := cluster.Mint(t, clusterKey, cluster.Claims("system:serviceaccount:example:example-sa", "example-broker-pod"))
	if _, err := b.Pods.VerifyAccount(context.Background(), token); err != nil {
		t.Fatalf("the pod verifier on a token of the cluster's issuer: %v", err)
	}
	if calls := arm.recorded(); len(calls) != 3 || calls[2].bound != oidc.DefaultKeysFetchTimeout {
		t.Fatalf("after one verification the arm was asked %+v, want a third call, the key-set read's, with oidc.DefaultKeysFetchTimeout (%s)", calls, oidc.DefaultKeysFetchTimeout)
	}
}

// TestAGoogleAudienceDiscoversGooglesIssuer: with BROKER_GOOGLE_OIDC_AUDIENCE set the broker also
// reads the Google issuer's key set and hands it to the token exchange, which is what lets the
// exchange register the Google subject token type and resolve a machine's token against Google's
// own keys, and logs one line naming the issuer, the audience, the machine services and how many
// machine entries the exchange holds.
func TestAGoogleAudienceDiscoversGooglesIssuer(t *testing.T) {
	logged := captureLog(t)
	d := &discovery{}
	b, err := boot.Open(t.Context(), settingsOf(t, vmEnv(localClusterURL(t), "example-vm-audience")), d.keysFor)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{google.DefaultIssuer}; !slices.Equal(d.asked, want) {
		t.Fatalf("read the key sets of %v, want %v", d.asked, want)
	}
	if keys := keysOf(b, oauthwire.SubjectTokenTypeGoogle); keys == nil || keys != identity.KeySource(d.keys[google.DefaultIssuer]) {
		t.Fatalf("the exchange's Google key source = %v, want Google's own, %p", keys, d.keys[google.DefaultIssuer])
	}
	lines := strings.Count(logged.String(), "google machine identity")
	wantLine := `msg="google machine identity" issuer=https://accounts.google.com audience=example-vm-audience services=example-fleet fleets=1`
	if lines != 1 || !strings.Contains(logged.String(), wantLine) {
		t.Fatalf("log = %q, want one line holding %q", logged, wantLine)
	}
}

// TestAStandInIssuerIsDiscoveredInGooglesPlace: BROKER_GOOGLE_OIDC_ISSUER names the issuer whose
// keys the broker reads and whose tokens the exchange takes, so a dev stack's stand-in
// (cmd/dev-oidc-issuer) serves in Google's place with nothing else changed.
func TestAStandInIssuerIsDiscoveredInGooglesPlace(t *testing.T) {
	logged := captureLog(t)
	d := &discovery{}
	const standIn = "http://127.0.0.1:18080"
	env := withEnv(vmEnv(localClusterURL(t), "example-vm-audience"), map[string]string{"BROKER_GOOGLE_OIDC_ISSUER": standIn})
	b, err := boot.Open(t.Context(), settingsOf(t, env), d.keysFor)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{standIn}; !slices.Equal(d.asked, want) {
		t.Fatalf("read the key sets of %v, want %v", d.asked, want)
	}
	if keys := keysOf(b, oauthwire.SubjectTokenTypeGoogle); keys == nil || keys != identity.KeySource(d.keys[standIn]) {
		t.Fatalf("the exchange's Google key source = %v, want the stand-in issuer's own, %p", keys, d.keys[standIn])
	}
	if !strings.Contains(logged.String(), "issuer=http://127.0.0.1:18080") {
		t.Fatalf("log = %q, want the stand-in issuer named", logged)
	}
}

// TestOpenWiresEachNATSAudienceToItsKind: the NATS auth service's callers are each kind's verifier
// at its NATS audience, and the pod registration verifier is the cluster's at its own audience.
func TestOpenWiresEachNATSAudienceToItsKind(t *testing.T) {
	i := newIssuers(t)
	env := withEnv(everyIssuer(i), map[string]string{
		"BROKER_NATS_K8S_AUDIENCE": "nats-cluster", "BROKER_NATS_GOOGLE_AUDIENCE": "nats-google",
		"BROKER_POD_REGISTRATION_AUDIENCE": "broker-registration",
	})
	b, err := boot.Open(context.Background(), settingsOf(t, env), (&countingKeys{reads: map[string]int{}, arm: testwait.BoundArm(t)}).keys)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	var issuersOf []string
	for _, caller := range b.Registry.Callers(identity.UseNATS) {
		for _, url := range []string{i.cluster.URL(), i.google.URL()} {
			if caller.TakesIssuer(url) {
				issuersOf = append(issuersOf, string(caller.Kind())+"="+url)
			}
		}
	}
	if want := []string{"kubernetes=" + i.cluster.URL(), "google=" + i.google.URL()}; !slices.Equal(issuersOf, want) {
		t.Errorf("Callers(UseNATS) = %v, want %v", issuersOf, want)
	}
	if b.PodRegistration == nil {
		t.Error("PodRegistration = nil with BROKER_POD_REGISTRATION_AUDIENCE set")
	}
}

// TestOpenReadsGooglesKeysForANATSAudienceAlone: a broker whose exchange takes no machine's Google
// token still reads Google's keys for the NATS auth service's Google audience, and registers the
// machine type unconfigured.
func TestOpenReadsGooglesKeysForANATSAudienceAlone(t *testing.T) {
	i := newIssuers(t)
	reads := &countingKeys{reads: map[string]int{}, arm: testwait.BoundArm(t)}
	b, err := boot.Open(context.Background(), settingsOf(t, map[string]string{
		"BROKER_GOOGLE_OIDC_ISSUER": i.google.URL(), "BROKER_NATS_GOOGLE_AUDIENCE": "nats-google",
	}), reads.keys)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if reads.reads[i.google.URL()] != 1 || len(b.Registry.TokenTypes()) != 0 || len(b.Registry.Callers(identity.UseNATS)) != 1 {
		t.Errorf("Open(a NATS Google audience alone) read %v, registered %v, NATS callers %v; want Google's keys once, no type, one caller",
			reads.reads, b.Registry.TokenTypes(), b.Registry.Callers(identity.UseNATS))
	}
}

// TestOpenListsEveryProvidersEntries: the policy holds every provider's entries, so a reader of
// the listed identities reads one set.
func TestOpenListsEveryProvidersEntries(t *testing.T) {
	i := newIssuers(t)
	env := withEnv(everyIssuer(i), map[string]string{
		"BROKER_EXCHANGE_ACCOUNTS":  "system:serviceaccount:example-ns:example-worker=ACME=ada@example.com",
		"BROKER_EXCHANGE_WORKFLOWS": "example-org/example-repo=.github/workflows/release.yaml=refs/heads/main=ACME=ada@example.com",
	})
	b, err := boot.Open(context.Background(), settingsOf(t, env), (&countingKeys{reads: map[string]int{}, arm: testwait.BoundArm(t)}).keys)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for _, principal := range []string{
		"account:system:serviceaccount:example-ns:example-worker",
		"workflow:example-org/example-repo/.github/workflows/release.yaml@refs/heads/main",
		"google:example-fleet@example-project.iam.gserviceaccount.com",
	} {
		if _, ok := b.Registry.Policy().Listed(principal); !ok {
			t.Errorf("Policy().Listed(%s) = false, want the provider's entry", principal)
		}
	}
	if got := b.Registry.PodPrincipal("system:serviceaccount:a:b"); got != "account:system:serviceaccount:a:b" {
		t.Errorf("PodPrincipal = %q, want the kubernetes provider's spelling", got)
	}
}

// TestOpenListsTheJobEntries: the job settings reach their providers beside the settings that
// name a person (BROKER_EXCHANGE_JOB_ACCOUNTS after BROKER_EXCHANGE_ACCOUNTS,
// BROKER_EXCHANGE_JOB_WORKFLOWS after BROKER_EXCHANGE_WORKFLOWS, and
// BROKER_VM_EXCHANGE_JOB_ACCOUNTS among the Google entries), so the policy answers each job
// entry's principal with no person and its whole list, and an account both a person's setting
// and a job setting list is refused as one identity listed twice, naming the job entry after the
// person's.
func TestOpenListsTheJobEntries(t *testing.T) {
	i := newIssuers(t)
	const (
		worker     = "system:serviceaccount:example-ns:example-worker"
		jobAccount = "system:serviceaccount:example-ns:example-job"
		jobFleet   = "example-job@example-project.iam.gserviceaccount.com"
		repo       = "example-org/example-repo"
	)
	env := withEnv(everyIssuer(i), map[string]string{
		"BROKER_EXCHANGE_ACCOUNTS":        worker + "=ACME=ada@example.com",
		"BROKER_EXCHANGE_JOB_ACCOUNTS":    jobAccount + "=ACME",
		"BROKER_EXCHANGE_WORKFLOWS":       repo + "=.github/workflows/release.yaml=refs/heads/main=ACME=ada@example.com",
		"BROKER_EXCHANGE_JOB_WORKFLOWS":   repo + "=.github/workflows/sweep.yaml=refs/heads/main=public,PRIVB,PRIVA",
		"BROKER_VM_SERVICES":              "example-jobs=" + jobFleet,
		"BROKER_VM_EXCHANGE_JOB_ACCOUNTS": jobFleet + "=PRIVA",
	})
	b, err := boot.Open(context.Background(), settingsOf(t, env), (&countingKeys{reads: map[string]int{}, arm: testwait.BoundArm(t)}).keys)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for _, c := range []struct {
		principal string
		projects  []string
	}{
		{"account:" + jobAccount, []string{"ACME"}},
		{"workflow:" + repo + "/.github/workflows/sweep.yaml@refs/heads/main", []string{"PRIVA", "PRIVB"}},
		{"google:" + jobFleet, []string{"PRIVA"}},
	} {
		person, projects, ok := b.Registry.Policy().MappedProjects(c.principal)
		if !ok || person != "" || !slices.Equal(projects, c.projects) {
			t.Errorf("Policy().MappedProjects(%s) = %q, %v, %t; want no person and the job list %v", c.principal, person, projects, ok, c.projects)
		}
	}
	// An account both settings name is refused where the provider reads its settings, before any
	// issuer is read, and the refusal names both settings and the account.
	twice := withEnv(env, map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": worker + "=ACME"})
	_, err = boot.Load(func(name string) string { return twice[name] })
	if err == nil || !strings.Contains(err.Error(), "BROKER_EXCHANGE_JOB_ACCOUNTS and BROKER_EXCHANGE_ACCOUNTS both name the service account "+worker) {
		t.Fatalf("Load with %s in BROKER_EXCHANGE_ACCOUNTS and BROKER_EXCHANGE_JOB_ACCOUNTS = %v; want a refusal naming both settings and the account", worker, err)
	}
}

// TestTwoEntriesFixingOneSessionAreRefusedAsConfigNamedThem: a Google entry and a workflow entry
// that fix one session name refuse the start, and the sentence names them in the order the
// broker's own config named them — the Google entry first, then the workflow entry it clashes
// with. The order follows from the order the listings join the policy (each registration's
// listingRank), which is not the order the providers are asked their settings in, so a change to
// either is caught here.
func TestTwoEntriesFixingOneSessionAreRefusedAsConfigNamedThem(t *testing.T) {
	i := newIssuers(t)
	env := everyIssuer(i)
	env["BROKER_VM_EXCHANGE_ACCOUNTS"] = "example-fleet@example-project.iam.gserviceaccount.com=ACME=ada@example.com=shared-session"
	env["BROKER_EXCHANGE_WORKFLOWS"] = "example-org/example-repo=.github/workflows/release.yaml=refs/heads/main=ACME=ada@example.com=shared-session"
	_, err := boot.Open(context.Background(), settingsOf(t, env), (&countingKeys{reads: map[string]int{}, arm: testwait.BoundArm(t)}).keys)
	if err == nil {
		t.Fatal("Open took two entries that fix one session name, want the refusal")
	}
	got := err.Error()
	if !strings.HasPrefix(got, "exchange: google entry 1") || !strings.Contains(got, "workflow entry 1") {
		t.Errorf("the refusal reads\n  %q\nwant it to name the google entry first and the workflow entry it clashes with", got)
	}
	if !strings.Contains(got, "fixes the same session name, and one name belongs to one identity") {
		t.Errorf("the refusal reads\n  %q\nwant the sentence the broker has always given", got)
	}
}

// TestTwoProvidersEntriesAreRefusedForTheWorkflowFirst: a Google entry and a workflow entry that
// each fix the session name "*" are refused for the workflow entry, in the words the broker gives
// it. Open builds the providers in listingRank order, GitHub's before Google's, and each refuses
// an entry it cannot serve as it is built, so the workflow entry is the one named; a build in
// rank order, Google's first, would name the Google entry, and fails this test.
func TestTwoProvidersEntriesAreRefusedForTheWorkflowFirst(t *testing.T) {
	const workflowRefusal = `exchange: workflow entry 1, "example-org/example-repo/.github/workflows/release.yaml@refs/heads/main": a session name is printable, carries no whitespace, '*' or '>', and is at most 200 bytes`
	i := newIssuers(t)
	env := everyIssuer(i)
	env["BROKER_VM_EXCHANGE_ACCOUNTS"] = "example-fleet@example-project.iam.gserviceaccount.com=ACME=ada@example.com=*"
	env["BROKER_EXCHANGE_WORKFLOWS"] = "example-org/example-repo=.github/workflows/release.yaml=refs/heads/main=ACME=ada@example.com=*"
	_, err := boot.Open(context.Background(), settingsOf(t, env), (&countingKeys{reads: map[string]int{}, arm: testwait.BoundArm(t)}).keys)
	if err == nil {
		t.Fatal("Open took two entries that each fix the session name \"*\", want the refusal")
	}
	if got := err.Error(); got != workflowRefusal {
		t.Errorf("the refusal reads\n  %q\nwant\n  %q", got, workflowRefusal)
	}
}
