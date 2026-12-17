package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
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

// TestAppOperationsBootCheckNamesEachListedCallerOnceAnyIsBound: with no caller bound, the boot
// check names nothing, though BROKER_API_ACCOUNTS lists dispatch, which holds App operations in
// every deployment; once one caller is bound, it names each other caller BROKER_API_ACCOUNTS lists
// that holds App operations and is bound to no App, and never a listed caller that holds none (the
// listener). Named revert: pass Unresolved no listed callers, and the daemons' row is missing;
// drop the unset rule, and the first case names dispatch.
func TestAppOperationsBootCheckNamesEachListedCallerOnceAnyIsBound(t *testing.T) {
	t.Parallel()
	store, current, set := widgetsApp(t)
	set.APIAccounts = map[identity.Account]api.Account{
		{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-dispatch"}:       ciphertest.Caller(t, "dispatch"),
		{Kind: kubernetes.Kind, Address: "system:serviceaccount:legion-acme:legion-daemon"}:         ciphertest.Caller(t, "legion-daemond"),
		{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-envoy-listener"}: ciphertest.Caller(t, "listener"),
	}

	unset := config.Config{APIAccounts: set.APIAccounts}
	if got := appOperationsUnresolved(t.Context(), unset, &appops.Executor{Policy: current, Store: store}); got != nil {
		t.Fatalf("with BROKER_GITHUB_APP_OPERATIONS unset, the boot check named %q; want nothing", got)
	}

	want := []string{"legion-daemond: BROKER_API_ACCOUNTS lists it, and BROKER_GITHUB_APP_OPERATIONS binds it to no App"}
	if got := appOperationsUnresolved(t.Context(), set, &appops.Executor{Policy: current, Store: store, Bindings: set.AppOperations}); !slices.Equal(got, want) {
		t.Fatalf("with dispatch bound, the boot check named %q; want %q", got, want)
	}
}

// heldStore is a store whose every read says it began on reading and then waits for release alone,
// whatever its context: a store that does not answer.
type heldStore struct {
	secretstore.Store
	reading chan struct{}
	release chan struct{}
}

func (s heldStore) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	s.reading <- struct{}{}
	<-s.release
	return s.Store.Read(ctx, source, opts)
}

// endingStore is a store whose every read ends serving, as the end of serving does when it comes
// while the boot check reads, and answers the read's own end.
type endingStore struct {
	secretstore.Store
	endServing context.CancelFunc
}

func (s endingStore) Read(ctx context.Context, _ string, _ secretstore.ReadOptions) (string, error) {
	s.endServing()
	<-ctx.Done()
	return "", ctx.Err()
}

// widgetsApp is a store holding the github-app secret WIDGETS_APP, naming App 123456, the policy
// serving it, and BROKER_GITHUB_APP_OPERATIONS binding dispatch to it.
func widgetsApp(t *testing.T) (secretstore.Store, *policy.Current, config.Config) {
	t.Helper()
	store := memory.New(policytest.TypeSecret("WIDGETS_APP", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	current := policytest.ProfiledCurrent(t, store, policytest.ProfilesFile(policytest.AppProfile("WIDGETS_APP")))
	return store, current, config.Config{AppOperations: map[string]appops.Binding{"dispatch": {Source: "WIDGETS_APP", AppID: "123456"}}}
}

// TestAppOperationsBootCheckDoesNotHoldUpTheStart: the broker's sockets are bound before the App
// operations' executor is made, so its boot check, which reads each binding's value, runs beside
// serving: newAppOperations returns while the store has not answered the check's read. Named
// revert: run the check before returning, and newAppOperations waits on the read.
func TestAppOperationsBootCheckDoesNotHoldUpTheStart(t *testing.T) {
	t.Parallel()
	backing, current, cfg := widgetsApp(t)
	held := heldStore{Store: backing, reading: make(chan struct{}, 1), release: make(chan struct{})}
	t.Cleanup(func() { close(held.release) })
	testwait.Returns(t, "newAppOperations while the store holds the boot check's read", func() {
		newAppOperations(t.Context(), cfg, current, held, secrets.GitHubApp{}, slog.New(slog.DiscardHandler))
	})
	testwait.Receive(t, "the boot check's read of WIDGETS_APP", held.reading)
}

// TestAppOperationsBootCheckWarnsOnlyWhileServing: a binding the store does not answer is one
// AppOperationUnboundMessage line while the broker serves, and none when serving ended during the
// read. Named revert: drop the logging, and the first case has no line; drop the end-of-serving
// guard, and the second names dispatch as unanswered.
func TestAppOperationsBootCheckWarnsOnlyWhileServing(t *testing.T) {
	t.Parallel()
	backing, current, cfg := widgetsApp(t)

	var serving logtest.Buffer
	refusing := secretstoretest.Failing{Store: backing, ReadErr: errors.New("the store is unavailable")}
	checkAppOperations(t.Context(), cfg, &appops.Executor{Policy: current, Store: refusing, Bindings: cfg.AppOperations}, slog.New(slog.NewTextHandler(&serving, nil)))
	if lines := serving.Lines(AppOperationUnboundMessage); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, "dispatch=WIDGETS_APP:123456: the store did not answer") {
		t.Fatalf("a binding the store does not answer, while serving, logged %q; want one line naming it", lines)
	}

	var ended logtest.Buffer
	ctx, endServing := context.WithCancel(t.Context())
	ending := endingStore{Store: backing, endServing: endServing}
	checkAppOperations(ctx, cfg, &appops.Executor{Policy: current, Store: ending, Bindings: cfg.AppOperations}, slog.New(slog.NewTextHandler(&ended, nil)))
	if logged := ended.String(); logged != "" {
		t.Fatalf("a read the end of serving cut off logged %q; want nothing", logged)
	}
}

// stalledStore is a store that never answers a read: each waits until its context ends, as an AWS
// Secrets Manager that took the connection and never replies does, and answers that end.
type stalledStore struct{ secretstore.Store }

func (stalledStore) Read(ctx context.Context, _ string, _ secretstore.ReadOptions) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// TestAppOperationsBootCheckGivesUpOnAStalledStoreAndSaysSo: while the broker serves, a store
// that never answers the boot check's read holds it only until its bound (appOperationsCheckTimeout,
// sixty of the test's 5 ms time units here, a minute in production), and the binding is then named
// as unanswered. Named revert: read with no bound of the check's own, and the check waits on the
// stalled read until the test gives up on it.
func TestAppOperationsBootCheckGivesUpOnAStalledStoreAndSaysSo(t *testing.T) {
	t.Parallel()
	backing, current, cfg := widgetsApp(t)
	cfg.TestSecond = 5 * time.Millisecond

	var logged logtest.Buffer
	testwait.Returns(t, "the boot check on a store that never answers", func() {
		checkAppOperations(t.Context(), cfg, &appops.Executor{Policy: current, Store: stalledStore{backing}, Bindings: cfg.AppOperations}, slog.New(slog.NewTextHandler(&logged, nil)))
	})
	if lines := logged.Lines(AppOperationUnboundMessage); strings.Count(lines, "\n") != 1 ||
		!strings.Contains(lines, "dispatch=WIDGETS_APP:123456: the store did not answer WIDGETS_APP's value: context deadline exceeded") {
		t.Fatalf("the boot check on a store that never answers logged %q; want one line naming dispatch's read as cut off by its bound", lines)
	}
}

// TestAppOperationsNameEachBoundAccountWithNoRepositoryScope: an account whose caller
// BROKER_GITHUB_APP_OPERATIONS binds, and so may make getRepositoryInstallation, and that
// BROKER_GITHUB_APP_REPOSITORIES gives no list, is named by its account, in order: here one
// daemon account and Dispatch's. The scoped daemon account, the listener, whose caller makes no
// App operation, and the proof, whose caller no binding names, are not. Named revert: name no
// account, and the unscoped daemon goes unseen.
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
			{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-answer-loop"}:    ciphertest.Caller(t, "answer-loop-proof"),
			{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-envoy-listener"}: ciphertest.Caller(t, "listener"),
		},
		AppOperations: map[string]appops.Binding{"legion-daemond": bound, "dispatch": bound},
	}
	want := []string{"system:serviceaccount:example-ns:example-dispatch", "system:serviceaccount:legion-widgets:legion-daemon"}
	if got := unscopedAppAccounts(cfg); !slices.Equal(got, want) {
		t.Fatalf("unscopedAppAccounts = %q, want %q", got, want)
	}
}
