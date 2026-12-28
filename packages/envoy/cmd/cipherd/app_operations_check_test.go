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
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAppOperationsBootCheckNamesEachListedCallerOnceAnyIsBound(t *testing.T) {
	t.Parallel()
	_, current, set := widgetsApp(t)
	set.APIAccounts = map[identity.Account]api.Account{
		{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-dispatch"}:       ciphertest.Caller(t, "dispatch"),
		{Kind: kubernetes.Kind, Address: "system:serviceaccount:legion-acme:legion-daemon"}:         ciphertest.Caller(t, "legion-daemond"),
		{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-envoy-listener"}: ciphertest.Caller(t, "listener"),
	}

	unset := config.Config{APIAccounts: set.APIAccounts}
	if got := appOperationsUnresolved(t.Context(), unset, &appops.Executor{Policy: current}); got != nil {
		t.Fatalf("with BROKER_GITHUB_APP_OPERATIONS unset, the boot check named %q; want nothing", got)
	}

	want := []string{"legion-daemond: BROKER_API_ACCOUNTS lists it, and BROKER_GITHUB_APP_OPERATIONS binds it to no App"}
	if got := appOperationsUnresolved(t.Context(), set, &appops.Executor{Policy: current, Bindings: set.AppOperations}); !slices.Equal(got, want) {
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

// widgetsApp is a policy loaded from a store that holds WIDGETS_APP, the configuration that binds
// dispatch to that App, and what has the policy's store read from another from then on.
func widgetsApp(t *testing.T) (readFrom func(secretstore.Store), current *policy.Current, cfg config.Config) {
	t.Helper()
	store := &laterStore{Store: widgetsStore()}
	current, cfg = widgetsOn(t, store)
	return func(later secretstore.Store) { store.later.Store(&later) }, current, cfg
}

func widgetsStore() *memory.Store {
	return memory.New(policytest.TypeSecret("WIDGETS_APP", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
}

// widgetsOn is the policy loaded from store, which holds WIDGETS_APP, and the configuration that
// binds dispatch to that App.
func widgetsOn(t *testing.T, store secretstore.Store) (*policy.Current, config.Config) {
	t.Helper()
	current := policytest.ProfiledCurrent(t, store, policytest.ProfilesFile(policytest.AppProfile("WIDGETS_APP")))
	return current, config.Config{AppOperations: map[string]appops.Binding{"dispatch": {Source: "WIDGETS_APP", AppID: "123456"}}}
}

func TestAppOperationsBootCheckDoesNotHoldUpTheStart(t *testing.T) {
	t.Parallel()
	held := heldStore{Store: widgetsStore(), holding: new(atomic.Bool), reading: make(chan struct{}, 1), release: make(chan struct{})}
	t.Cleanup(func() { close(held.release) })
	current, cfg := widgetsOn(t, held)
	held.holding.Store(true)
	testwait.Returns(t, "newAppOperations while the store holds the boot check's read", func() {
		newAppOperations(t.Context(), cfg, current, secrets.GitHubApp{}, slog.New(slog.DiscardHandler))
	})
	testwait.Receive(t, "the boot check's read of WIDGETS_APP", held.reading)
}

func TestAppOperationsBootCheckWarnsOnlyWhileServing(t *testing.T) {
	t.Parallel()
	readFrom, current, cfg := widgetsApp(t)
	checks := &appops.Executor{Policy: current, Bindings: cfg.AppOperations}

	var serving logtest.Buffer
	readFrom(secretstoretest.Failing{Store: widgetsStore(), ReadErr: errors.New("the store is unavailable")})
	checkAppOperations(t.Context(), cfg, checks, slog.New(slog.NewTextHandler(&serving, nil)))
	if lines := serving.Lines(AppOperationUnboundMessage); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, "dispatch=WIDGETS_APP:123456: the store did not answer") {
		t.Fatalf("a binding the store does not answer, while serving, logged %q; want one line naming it", lines)
	}

	var ended logtest.Buffer
	ctx, endServing := context.WithCancel(t.Context())
	readFrom(endingStore{Store: widgetsStore(), endServing: endServing})
	checkAppOperations(ctx, cfg, checks, slog.New(slog.NewTextHandler(&ended, nil)))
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
		checkAppOperations(t.Context(), cfg, &appops.Executor{Policy: current, Bindings: cfg.AppOperations}, slog.New(slog.NewTextHandler(&logged, nil)))
	})
	if lines := logged.Lines(AppOperationUnboundMessage); strings.Count(lines, "\n") != 1 ||
		!strings.Contains(lines, "dispatch=WIDGETS_APP:123456: the store did not answer WIDGETS_APP's value: context deadline exceeded") {
		t.Fatalf("the boot check on a store that never answers logged %q; want one line naming dispatch's read as cut off by its bound", lines)
	}
}

func TestAppOperationsNameEachBoundAccountWithNoRepositoryScope(t *testing.T) {
	t.Parallel()
	scoped := ciphertest.Caller(t, "legion-daemond")
	scoped.Repositories = []string{"acme/*"}
	bound := appops.Binding{Source: "WIDGETS_APP", AppID: "123456"}
	cfg := config.Config{
		APIAccounts: map[identity.Account]api.Account{
			{Kind: kubernetes.Kind, Address: "system:serviceaccount:legion-acme:legion-daemon"}:         scoped,
			{Kind: kubernetes.Kind, Address: "system:serviceaccount:legion-widgets:legion-daemon"}:      ciphertest.Caller(t, "legion-daemond"),
			{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-dispatch"}:       ciphertest.Caller(t, "dispatch"),
			{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-envoy-listener"}: ciphertest.Caller(t, "listener"),
		},
		AppOperations: map[string]appops.Binding{"legion-daemond": bound},
	}
	want := []string{"system:serviceaccount:legion-widgets:legion-daemon"}
	if got := unscopedAppAccounts(cfg); !slices.Equal(got, want) {
		t.Fatalf("unscopedAppAccounts = %q, want %q", got, want)
	}
}
