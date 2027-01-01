package boot_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

func newCountingKeys(t *testing.T) *countingKeys {
	return &countingKeys{reads: map[string]int{}, arm: testwait.BoundArm(t)}
}

func settingsOf(t *testing.T, env map[string]string) boot.Settings {
	t.Helper()
	settings, err := boot.Load(func(name string) string { return env[name] })
	if err != nil {
		t.Fatalf("boot.Load: %v", err)
	}
	return settings
}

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

func TestOpenReadsNoIssuerItIsNotTold(t *testing.T) {
	reads := newCountingKeys(t)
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

func TestOpenAnswersTheGoogleExchangeAudienceOnlyWhereAMachineIsListed(t *testing.T) {
	i := newIssuers(t)
	listed := everyIssuer(i)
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
			b, err := boot.Open(context.Background(), settingsOf(t, c.env), newCountingKeys(t).keys)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if !maps.Equal(b.SettingsFields, c.want) || b.SettingsFields == nil {
				t.Errorf("SettingsFields = %v, want %v (and a map, never nil)", b.SettingsFields, c.want)
			}
		})
	}
}

const exampleVMAccount = "example-fleet@example-project.iam.gserviceaccount.com"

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

func localCluster(t *testing.T) (*oidctest.Issuer, *oidctest.Key) {
	t.Helper()
	cluster := oidctest.New(t)
	return cluster, cluster.PublishKey(t, "cluster-key")
}

func localClusterURL(t *testing.T) string {
	t.Helper()
	cluster, _ := localCluster(t)
	return cluster.URL()
}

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

type recordingArm struct {
	inner oidc.WaitArm
	calls atomic.Int64
}

func (r *recordingArm) arm(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	r.calls.Add(1)
	return r.inner(ctx, bound)
}

func TestOpenGivesTheSettingsWaitArmToTheClusterIssuers(t *testing.T) {
	arm := &recordingArm{inner: testwait.BoundArm(t)}
	if _, err := boot.Open(t.Context(), settingsOf(t, vmEnv(localClusterURL(t), "")).WithWaitArm(arm.arm), (&discovery{}).keysFor); err != nil {
		t.Fatal(err)
	}
	if arm.calls.Load() == 0 {
		t.Fatal("Open read the cluster's issuer and never asked the arm the settings carry: Settings.WithWaitArm's arm does not reach the kubernetes provider")
	}
}

func TestOpenWiresEachNATSAudienceToItsKind(t *testing.T) {
	i := newIssuers(t)
	env := withEnv(everyIssuer(i), map[string]string{
		"BROKER_NATS_K8S_AUDIENCE": "nats-cluster", "BROKER_NATS_GOOGLE_AUDIENCE": "nats-google",
		"BROKER_POD_REGISTRATION_AUDIENCE": "broker-registration",
	})
	b, err := boot.Open(context.Background(), settingsOf(t, env), newCountingKeys(t).keys)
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

func TestOpenReadsGooglesKeysForANATSAudienceAlone(t *testing.T) {
	i := newIssuers(t)
	reads := newCountingKeys(t)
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

func TestOpenListsEveryProvidersEntries(t *testing.T) {
	i := newIssuers(t)
	env := withEnv(everyIssuer(i), map[string]string{
		"BROKER_EXCHANGE_ACCOUNTS":  "system:serviceaccount:example-ns:example-worker=ACME=ada@example.com",
		"BROKER_EXCHANGE_WORKFLOWS": "example-org/example-repo=.github/workflows/release.yaml=refs/heads/main=ACME=ada@example.com",
	})
	b, err := boot.Open(context.Background(), settingsOf(t, env), newCountingKeys(t).keys)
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

func TestOpenListsTheJobEntries(t *testing.T) {
	i := newIssuers(t)
	const (
		worker     = "system:serviceaccount:example-ns:example-worker"
		jobAccount = "system:serviceaccount:example-ns:example-job"
		probe      = "system:serviceaccount:example-ns:example-probe"
		jobFleet   = "example-job@example-project.iam.gserviceaccount.com"
		repo       = "example-org/example-repo"
	)
	env := withEnv(everyIssuer(i), map[string]string{
		"BROKER_EXCHANGE_ACCOUNTS":        worker + "=ACME=ada@example.com",
		"BROKER_EXCHANGE_JOB_ACCOUNTS":    jobAccount + "=ACME " + probe + "=public=example-probe>example-probe-sender>example-probe-native",
		"BROKER_EXCHANGE_WORKFLOWS":       repo + "=.github/workflows/release.yaml=refs/heads/main=ACME=ada@example.com",
		"BROKER_EXCHANGE_JOB_WORKFLOWS":   repo + "=.github/workflows/sweep.yaml=refs/heads/main=public,PRIVB,PRIVA",
		"BROKER_VM_SERVICES":              "example-jobs=" + jobFleet,
		"BROKER_VM_EXCHANGE_JOB_ACCOUNTS": jobFleet + "=PRIVA",
	})
	b, err := boot.Open(context.Background(), settingsOf(t, env), newCountingKeys(t).keys)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for _, c := range []struct {
		principal string
		projects  []string
	}{
		{"account:" + jobAccount, []string{"ACME"}},
		{"account:" + probe, nil},
		{"workflow:" + repo + "/.github/workflows/sweep.yaml@refs/heads/main", []string{"PRIVA", "PRIVB"}},
		{"google:" + jobFleet, []string{"PRIVA"}},
	} {
		person, projects, ok := b.Registry.Policy().MappedProjects(c.principal)
		if !ok || person != "" || !slices.Equal(projects, c.projects) {
			t.Errorf("Policy().MappedProjects(%s) = %q, %v, %t; want no person and the job list %v", c.principal, person, projects, ok, c.projects)
		}
	}
	want := []exchange.Reservation{
		{Session: "example-probe", Principal: "account:" + probe},
		{Session: "example-probe-sender", Principal: "account:" + probe},
		{Session: "example-probe-native", Principal: "account:" + probe},
	}
	if got := b.Registry.Policy().Reservations(); !slices.Equal(got, want) {
		t.Errorf("Policy().Reservations() = %+v, want %+v: each session of the job entry's list is held for its account", got, want)
	}
	twice := withEnv(env, map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": worker + "=ACME"})
	_, err = boot.Load(func(name string) string { return twice[name] })
	if err == nil || !strings.Contains(err.Error(), "BROKER_EXCHANGE_JOB_ACCOUNTS and BROKER_EXCHANGE_ACCOUNTS both name the service account "+worker) {
		t.Fatalf("Load with %s in BROKER_EXCHANGE_ACCOUNTS and BROKER_EXCHANGE_JOB_ACCOUNTS = %v; want a refusal naming both settings and the account", worker, err)
	}
}
