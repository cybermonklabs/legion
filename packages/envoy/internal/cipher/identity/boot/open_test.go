package boot_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// countingKeys reads each issuer's keys through oidc.NewKeys and counts the reads per issuer.
type countingKeys struct {
	mu    sync.Mutex
	reads map[string]int
}

func (k *countingKeys) keys(ctx context.Context, issuer string) (*oidc.Keys, error) {
	k.mu.Lock()
	k.reads[issuer]++
	k.mu.Unlock()
	return oidc.NewKeys(ctx, issuer)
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

// TestOpenBuildsEachProviderFromItsSettings: Open builds every provider of the build from the
// broker's settings: the four subject token types and the machine actor type, the API's callers
// in the providers' order, and the pod verifier.
func TestOpenBuildsEachProviderFromItsSettings(t *testing.T) {
	i := newIssuers(t)
	b, err := boot.Open(context.Background(), settingsOf(t, everyIssuer(i)), nil)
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
}

// TestOpenReadsNoIssuerItIsNotTold: a broker told about no issuer reads no key set, registers
// every type unconfigured, has no pod verifier and authenticates no API or NATS caller.
func TestOpenReadsNoIssuerItIsNotTold(t *testing.T) {
	reads := &countingKeys{reads: map[string]int{}}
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
			b, err := boot.Open(context.Background(), settingsOf(t, c.env), (&countingKeys{reads: map[string]int{}}).keys)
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

// discovery keeps each issuer's key source. It discovers the local cluster for the pod verifier's
// real token check; other issuers get distinct unused key sources, so no Google request leaves
// the test.
type discovery struct {
	mu      sync.Mutex
	cluster string
	keys    map[string]*oidc.Keys
}

func (d *discovery) keysFor(ctx context.Context, issuer string) (*oidc.Keys, error) {
	keys := &oidc.Keys{}
	if issuer == d.cluster {
		var err error
		keys, err = oidc.NewKeys(ctx, issuer)
		if err != nil {
			return nil, err
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.keys == nil {
		d.keys = map[string]*oidc.Keys{}
	}
	d.keys[issuer] = keys
	return keys, nil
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
// that it was read without fetching the key set; builds the pod verifier over it, which verifies
// that issuer's tokens and names the issuer's empty name; registers the exchange's type for that
// issuer alone, Issuer set, on the provider's own read of it; holds no Google key set; and
// logs nothing about Google.
func TestWithNoGoogleAudienceTheBrokerDiscoversOneIssuer(t *testing.T) {
	logged := captureLog(t)
	cluster, clusterKey := localCluster(t)
	b, err := boot.Open(t.Context(), settingsOf(t, vmEnv(cluster.URL(), "")), nil)
	if err != nil {
		t.Fatal(err)
	}
	if discovery, sets := cluster.DiscoveryRequests(), cluster.JWKSFetches(); discovery != 1 || sets != 0 {
		t.Fatalf("the boot read %d discovery documents and %d key sets, want one discovery and no key set", discovery, sets)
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

// The boot's reader reaches the pod verifier's actual key cache: an outage is answered from
// that cache until its owned clock passes the issuer set's unchanged failure spacing.
func TestOpenKeepsTheKeyReadersClockThroughPodVerification(t *testing.T) {
	cluster, signing := localCluster(t)
	age := clocktest.New(time.Now())
	b, err := boot.Open(t.Context(), settingsOf(t, vmEnv(cluster.URL(), "")), func(ctx context.Context, issuer string) (*oidc.Keys, error) {
		keys, err := oidc.NewKeys(ctx, issuer)
		if err == nil {
			keys.Now = age.Now
		}
		return keys, err
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	const account = "system:serviceaccount:example:example-sa"
	token := cluster.Mint(t, signing, cluster.Claims(account, "example-broker-pod"))
	cluster.FailKeys(http.StatusServiceUnavailable)
	if _, err := b.Pods.VerifyAccount(context.Background(), token); !errors.Is(err, oidc.ErrIssuerUnavailable) {
		t.Fatalf("the pod token while its key set fails = %v, want ErrIssuerUnavailable", err)
	}
	cluster.FailKeys(0)
	if _, err := b.Pods.VerifyAccount(context.Background(), token); !errors.Is(err, oidc.ErrIssuerUnavailable) {
		t.Fatalf("the pod token before the owned cache clock passes the spacing = %v, want the kept ErrIssuerUnavailable", err)
	}
	age.Advance(oidc.DefaultKeysFailureSpacing)
	if claims, err := b.Pods.VerifyAccount(context.Background(), token); err != nil || claims.Subject != account || claims.Issuer != "" {
		t.Fatalf("the pod token after the owned cache clock passes the spacing = %+v, %v; want %s from the bare issuer", claims, err, account)
	}
}

// Independent issuers reach the boot's reader together. A slow discovery must not hold the
// success-cache mutex while it waits, leaving a second issuer unable to start. Whatever the row's
// verdict, Open ends before the issuers close: a held reader is abandoned without reading its
// issuer, and the cleanup joins the goroutine that runs Open.
func TestOpenDiscoversIndependentIssuersThroughItsReaderAtOnce(t *testing.T) {
	first, second := oidctest.New(t), oidctest.New(t)
	settings := settingsOf(t, map[string]string{
		"BROKER_K8S_OIDC_ISSUER":   "first=" + first.URL() + ",second=" + second.URL(),
		"BROKER_K8S_OIDC_AUDIENCE": "example-broker-pod",
	})
	// One reader call per configured issuer. A further call is dropped rather than sent, so no
	// reader of a regression blocks on a channel nobody reads.
	started := make(chan string, 2)
	var ended atomic.Int32
	release, abandoned := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	errAbandoned := errors.New("the row ended before it released this discovery")
	type opened struct {
		built boot.Boot
		err   error
	}
	done, booted := make(chan opened, 1), make(chan struct{})
	go func() {
		defer close(booted)
		built, err := boot.Open(t.Context(), settings, func(ctx context.Context, issuer string) (*oidc.Keys, error) {
			defer ended.Add(1)
			select {
			case started <- issuer:
			default:
			}
			select {
			case <-release:
				return oidc.NewKeys(ctx, issuer)
			case <-abandoned:
				return nil, errAbandoned
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		done <- opened{built: built, err: err}
	}()
	// The test's context ends before its cleanups run, so a boot still waiting for a held
	// discovery stops waiting; this cleanup, registered after the issuers', runs before they close.
	t.Cleanup(func() {
		close(abandoned)
		select {
		case <-booted:
		case <-time.After(testwait.CleanupShare):
			t.Errorf("boot.Open was still running %s after its row ended, in its test's cleanup", testwait.CleanupShare)
		}
	})
	a := testwait.Receive(t, "the first issuer's discovery to reach the boot reader", started)
	b := testwait.Receive(t, "the other issuer's discovery to start while the first is held", started)
	if a == b || !slices.Contains([]string{first.URL(), second.URL()}, a) || !slices.Contains([]string{first.URL(), second.URL()}, b) {
		t.Fatalf("the held discovery calls named %q and %q, want both configured issuers", a, b)
	}
	if n := ended.Load(); n != 0 {
		t.Fatalf("%d discovery readers ended before both were released; the calls did not overlap", n)
	}
	unblock()
	got := testwait.Receive(t, "both independent discoveries to finish booting", done)
	want := []oidc.NamedIssuer{{Name: "first", URL: first.URL()}, {Name: "second", URL: second.URL()}}
	if got.err != nil || got.built.Pods == nil || !slices.Equal(got.built.Issuers, want) {
		t.Fatalf("Open = issuers %+v, pods %v, %v; want %+v and a pod verifier", got.built.Issuers, got.built.Pods, got.err, want)
	}
}

// TestAGoogleAudienceDiscoversGooglesIssuer: with BROKER_GOOGLE_OIDC_AUDIENCE set the broker also
// reads the Google issuer's key set and hands it to the token exchange, which is what lets the
// exchange register the Google subject token type and resolve a machine's token against Google's
// own keys, and logs one line naming the issuer, the audience, the machine services and how many
// machine entries the exchange holds.
func TestAGoogleAudienceDiscoversGooglesIssuer(t *testing.T) {
	logged := captureLog(t)
	cluster := localClusterURL(t)
	d := &discovery{cluster: cluster}
	b, err := boot.Open(t.Context(), settingsOf(t, vmEnv(cluster, "example-vm-audience")), d.keysFor)
	if err != nil {
		t.Fatal(err)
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
	cluster := localClusterURL(t)
	d := &discovery{cluster: cluster}
	const standIn = "http://127.0.0.1:18080"
	env := withEnv(vmEnv(cluster, "example-vm-audience"), map[string]string{"BROKER_GOOGLE_OIDC_ISSUER": standIn})
	b, err := boot.Open(t.Context(), settingsOf(t, env), d.keysFor)
	if err != nil {
		t.Fatal(err)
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
	b, err := boot.Open(context.Background(), settingsOf(t, env), (&countingKeys{reads: map[string]int{}}).keys)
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
	reads := &countingKeys{reads: map[string]int{}}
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
	b, err := boot.Open(context.Background(), settingsOf(t, env), (&countingKeys{reads: map[string]int{}}).keys)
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
	b, err := boot.Open(context.Background(), settingsOf(t, env), (&countingKeys{reads: map[string]int{}}).keys)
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
	_, err := boot.Open(context.Background(), settingsOf(t, env), (&countingKeys{reads: map[string]int{}}).keys)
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
	_, err := boot.Open(context.Background(), settingsOf(t, env), (&countingKeys{reads: map[string]int{}}).keys)
	if err == nil {
		t.Fatal("Open took two entries that each fix the session name \"*\", want the refusal")
	}
	if got := err.Error(); got != workflowRefusal {
		t.Errorf("the refusal reads\n  %q\nwant\n  %q", got, workflowRefusal)
	}
}
