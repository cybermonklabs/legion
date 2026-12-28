package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// workloadCaller is the entry config.Load writes for one BROKER_API_ACCOUNTS account: the caller
// name's powers and the account as the setting writes it, on which BROKER_GITHUB_APP_REPOSITORIES
// keys its lists.
func workloadCaller(t *testing.T, name, account string) api.Account {
	t.Helper()
	caller := ciphertest.Caller(t, name)
	caller.Workload = account
	return caller
}

func TestAppOperationsBootCheckNamesEachListedCallerOnceAnyIsBound(t *testing.T) {
	t.Parallel()
	_, current, set := widgetsApp(t)
	set.APIAccounts = map[identity.Account]api.Account{
		{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-dispatch"}:       ciphertest.Caller(t, "dispatch"),
		{Kind: kubernetes.Kind, Address: "system:serviceaccount:legion-acme:legion-daemon"}:         ciphertest.Caller(t, "legion-daemond"),
		{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-envoy-listener"}: ciphertest.Caller(t, "listener"),
	}

	unset := config.Config{APIAccounts: set.APIAccounts}
	if got := appOperationsUnresolved(t.Context(), unset, widgetsRoute(current, unset), current.Get()); got != nil {
		t.Fatalf("with BROKER_GITHUB_APP_OPERATIONS unset, the boot check named %q; want nothing", got)
	}

	want := []string{"legion-daemond: BROKER_API_ACCOUNTS lists it, and BROKER_GITHUB_APP_OPERATIONS binds it to no App"}
	if got := appOperationsUnresolved(t.Context(), set, widgetsRoute(current, set), current.Get()); !slices.Equal(got, want) {
		t.Fatalf("with dispatch bound, the boot check named %q; want %q", got, want)
	}
}

// heldStore holds each value read once holding is set. The policy's own first load reads the App's
// value too, so a test sets it only after that load.
type heldStore struct {
	secretstore.Store
	holding *atomic.Bool
	reading chan struct{}
	release chan struct{}
}

func (s heldStore) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	if s.holding.Load() {
		s.reading <- struct{}{}
		<-s.release
	}
	return s.Store.Read(ctx, source, opts)
}

type endingStore struct {
	secretstore.Store
	endServing context.CancelFunc
}

func (s endingStore) Read(ctx context.Context, _ string, _ secretstore.ReadOptions) (string, error) {
	s.endServing()
	<-ctx.Done()
	return "", ctx.Err()
}

// laterStore reads from Store until later is set, and from that store then. The policy's own first
// load reads the App's value, so a fault set before it would fail the load and not the check.
type laterStore struct {
	secretstore.Store
	later atomic.Pointer[secretstore.Store]
}

func (s *laterStore) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	if later := s.later.Load(); later != nil {
		return (*later).Read(ctx, source, opts)
	}
	return s.Store.Read(ctx, source, opts)
}

// widgetsApp is a deployment that has converted nothing, whose store holds WIDGETS_APP and whose
// BROKER_GITHUB_APP_OPERATIONS binds dispatch to it, and what has the policy's store read from another
// from then on.
func widgetsApp(t *testing.T) (readFrom func(secretstore.Store), current *policy.Current, cfg config.Config) {
	t.Helper()
	store := &laterStore{Store: widgetsStore()}
	current, cfg = widgetsOn(t, store)
	return func(later secretstore.Store) { store.later.Store(&later) }, current, cfg
}

func widgetsStore() *memory.Store {
	return memory.New(policytest.TypeSecret("WIDGETS_APP", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
}

// widgetsOn is widgetsApp over store, which holds WIDGETS_APP. It fails t unless the policy it serves
// is unconverted, which is the one store the boot check reads the settings over.
func widgetsOn(t *testing.T, store secretstore.Store) (*policy.Current, config.Config) {
	t.Helper()
	current := policytest.ProfiledCurrent(t, store, policytest.ProfilesFile(policytest.AppProfile("WIDGETS_APP")))
	if !current.Get().Unconverted() {
		t.Fatal("the fixture's policy has converted, so this case says nothing about the store the settings decide")
	}
	return current, config.Config{LegacyGitHubInputs: config.LegacyGitHubInputs{
		AppOperations: map[string]appops.Binding{"dispatch": {Source: "WIDGETS_APP", AppID: "123456"}},
	}}
}

// widgetsRoute is the route newAppOperations builds over current from cfg's settings, with no
// decision writer and no GitHub: the boot check reads the bindings and the policy's store alone.
func widgetsRoute(current *policy.Current, cfg config.Config) *appops.Route {
	return &appops.Route{Policy: current, Executor: &appops.Executor{}, Legacy: appops.Legacy{
		AppOperations: cfg.LegacyGitHubInputs.AppOperations,
		Repositories:  cfg.LegacyGitHubInputs.Repositories,
	}}
}

func TestAppOperationsBootCheckDoesNotHoldUpTheStart(t *testing.T) {
	t.Parallel()
	held := heldStore{Store: widgetsStore(), holding: new(atomic.Bool), reading: make(chan struct{}, 1), release: make(chan struct{})}
	t.Cleanup(func() { close(held.release) })
	current, cfg := widgetsOn(t, held)
	held.holding.Store(true)
	testwait.Returns(t, "newAppOperations while the store holds the boot check's read", func() {
		newAppOperations(t.Context(), cfg, current, nil, secrets.GitHubApp{}, slog.New(slog.DiscardHandler))
	})
	testwait.Receive(t, "the boot check's read of WIDGETS_APP", held.reading)
}

func TestAppOperationsBootCheckWarnsOnlyWhileServing(t *testing.T) {
	t.Parallel()
	readFrom, current, cfg := widgetsApp(t)
	route := widgetsRoute(current, cfg)

	var serving logtest.Buffer
	readFrom(secretstoretest.Failing{Store: widgetsStore(), ReadErr: errors.New("the store is unavailable")})
	checkAppOperations(t.Context(), cfg, route, slog.New(slog.NewTextHandler(&serving, nil)))
	if lines := serving.Lines(AppOperationUnboundMessage); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, "dispatch=WIDGETS_APP:123456: the store did not answer") {
		t.Fatalf("a binding the store does not answer, while serving, logged %q; want one line naming it", lines)
	}

	var ended logtest.Buffer
	ctx, endServing := context.WithCancel(t.Context())
	readFrom(endingStore{Store: widgetsStore(), endServing: endServing})
	checkAppOperations(ctx, cfg, route, slog.New(slog.NewTextHandler(&ended, nil)))
	if logged := ended.String(); logged != "" {
		t.Fatalf("a read the end of serving cut off logged %q; want nothing", logged)
	}
}

type stalledStore struct{ secretstore.Store }

func (stalledStore) Read(ctx context.Context, _ string, _ secretstore.ReadOptions) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

func TestAppOperationsBootCheckGivesUpOnAStalledStoreAndSaysSo(t *testing.T) {
	t.Parallel()
	readFrom, current, cfg := widgetsApp(t)
	cfg.TestSecond = 5 * time.Millisecond
	readFrom(stalledStore{widgetsStore()})

	var logged logtest.Buffer
	testwait.Returns(t, "the boot check on a store that never answers", func() {
		checkAppOperations(t.Context(), cfg, widgetsRoute(current, cfg), slog.New(slog.NewTextHandler(&logged, nil)))
	})
	if lines := logged.Lines(AppOperationUnboundMessage); strings.Count(lines, "\n") != 1 ||
		!strings.Contains(lines, "dispatch=WIDGETS_APP:123456: the store did not answer WIDGETS_APP's value: context deadline exceeded") {
		t.Fatalf("the boot check on a store that never answers logged %q; want one line naming dispatch's read as cut off by its bound", lines)
	}
}

func TestAppOperationsNameEachBoundAccountWithNoRepositoryScope(t *testing.T) {
	t.Parallel()
	const (
		acme    = "system:serviceaccount:legion-acme:legion-daemon"
		widgets = "system:serviceaccount:legion-widgets:legion-daemon"
		disp    = "system:serviceaccount:example-ns:example-dispatch"
		lis     = "system:serviceaccount:example-ns:example-envoy-listener"
	)
	bound := appops.Binding{Source: "WIDGETS_APP", AppID: "123456"}
	cfg := config.Config{
		APIAccounts: map[identity.Account]api.Account{
			{Kind: kubernetes.Kind, Address: acme}:    workloadCaller(t, "legion-daemond", acme),
			{Kind: kubernetes.Kind, Address: widgets}: workloadCaller(t, "legion-daemond", widgets),
			{Kind: kubernetes.Kind, Address: disp}:    workloadCaller(t, "dispatch", disp),
			{Kind: kubernetes.Kind, Address: lis}:     workloadCaller(t, "listener", lis),
		},
		LegacyGitHubInputs: config.LegacyGitHubInputs{
			AppOperations: map[string]appops.Binding{"legion-daemond": bound},
			Repositories:  map[string][]string{acme: {"acme/*"}},
		},
	}
	want := []string{widgets}
	if got := unscopedAppAccounts(cfg); !slices.Equal(got, want) {
		t.Fatalf("unscopedAppAccounts = %q, want %q", got, want)
	}
}

// convertedNothing is the policy store of a deployment whose conversion moved no credential and
// that holds no row: it has converted (the store's record says so), so its rows, which admit
// nothing, decide every App operation, and the settings decide none.
type convertedNothing struct{}

func (convertedNothing) At(context.Context, int64) (policy.CredentialPolicies, error) {
	return cedarpolicy.NewSnapshot(1, policyrev.Rows{})
}

func (convertedNothing) Of(revision int64, rows policyrev.Rows) (policy.CredentialPolicies, error) {
	return cedarpolicy.NewSnapshot(revision, rows)
}

func (convertedNothing) Convert(context.Context, *policy.Set) (*policyrev.PolicyChange, error) {
	return nil, nil
}

// TestAppOperationsBootCheckSaysNothingOfAConvertedStore: once the served store has converted, the
// settings of the App operations decide nothing, so the boot check names nothing of them, however
// they are set: neither a listed caller they bind to no App nor an account they give no
// repositories. The same settings over the unconverted store of widgetsApp are the control, and
// name both.
//
// Its planted fault is cipherd-app-operations-check-ignores-the-conversion, which reads the
// settings over a converted store too: this test must fail on it.
func TestAppOperationsBootCheckSaysNothingOfAConvertedStore(t *testing.T) {
	t.Parallel()
	const (
		disp   = "system:serviceaccount:example-ns:example-dispatch"
		daemon = "system:serviceaccount:legion-acme:legion-daemon"
	)
	_, unconverted, cfg := widgetsApp(t)
	cfg.APIAccounts = map[identity.Account]api.Account{
		{Kind: kubernetes.Kind, Address: disp}:   workloadCaller(t, "dispatch", disp),
		{Kind: kubernetes.Kind, Address: daemon}: workloadCaller(t, "legion-daemond", daemon),
	}
	const unbound = "legion-daemond: BROKER_API_ACCOUNTS lists it, and BROKER_GITHUB_APP_OPERATIONS binds it to no App"

	var control logtest.Buffer
	checkAppOperations(t.Context(), cfg, widgetsRoute(unconverted, cfg), slog.New(slog.NewTextHandler(&control, nil)))
	if !strings.Contains(control.Lines(AppOperationUnboundMessage), unbound) || !strings.Contains(control.Lines(AppOperationUnscopedMessage), "account="+disp) {
		t.Fatalf("the control, the same settings over an unconverted store, logged %q; want a line for the unbound daemon and one for dispatch, to which the settings give no repositories", control.String())
	}

	loader := policytest.Loader(widgetsStore())
	loader.Policies = convertedNothing{}
	loader.Converted = func(context.Context) (bool, error) { return true, nil }
	converted := policytest.Bound(t, loader, storetest.Open(t), nil)
	if converted.Get().Unconverted() {
		t.Fatal("a store that records its conversion serves as unconverted; this case says nothing about a converted one")
	}
	var logged logtest.Buffer
	checkAppOperations(t.Context(), cfg, widgetsRoute(converted, cfg), slog.New(slog.NewTextHandler(&logged, nil)))
	if got := logged.String(); got != "" {
		t.Fatalf("the boot check over a converted store logged %q; want nothing, since the settings decide nothing there", got)
	}
}
