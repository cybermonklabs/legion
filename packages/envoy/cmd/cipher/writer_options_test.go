package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
)

// misspelledStore is writer options under an ID no store of the build has.
type misspelledStore struct{}

func (misspelledStore) StoreID() string { return "memroy" }

// TestWriterOptionsForAStoreTheBuildDoesNotHoldStopTheOpen: options under an ID that names no store
// of this build, a misspelled one, would reach no writer and leave the store the command opens on
// its production defaults, so the open refuses them, naming the ID, before any store is opened.
// Control: the same open with no options opens the memory store.
func TestWriterOptionsForAStoreTheBuildDoesNotHoldStopTheOpen(t *testing.T) {
	// Not parallel: it signals the test process or changes its signal handling (main.openSecretBackend, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.openSecretBackend, main.runChild, runningChildren set at children.go:77).
	path := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(path, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	broker := cipheraddr.New("http://127.0.0.1:8080")
	w, err := openSecretBackend(context.Background(), secretEnv{}, broker, memorySettings(path))
	if err != nil {
		t.Fatalf("control: the open with no options: %v", err)
	}
	_ = w.Close()
	env := secretEnv{writers: secretstore.WriterOptions{Stores: []secretstore.StoreOptions{misspelledStore{}}}}
	if w, err := openSecretBackend(context.Background(), env, broker, memorySettings(path)); err == nil || !strings.Contains(err.Error(), `"memroy"`) {
		if w != nil {
			_ = w.Close()
		}
		t.Fatalf("the open with options for a store the build does not hold = %v; want a refusal naming it", err)
	}
}

// recordingTB is a testing.TB whose Errorf is recorded rather than failing the test, so a test can
// show that a collaborator fails the test it is handed.
type recordingTB struct {
	testing.TB
	mu     sync.Mutex
	errors []string
}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *recordingTB) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.errors)
}

// TestAStoreTheTestDidNotArmFailsItOnFirstUse: a form run with a test's options (runSecretOn) whose
// store the test armed no fake for meets that store's failing options (awstest.Failing), which fail
// the test on the store's first use rather than reaching a real cloud. Control: with the store
// armed, the same form lists the store.
func TestAStoreTheTestDidNotArmFailsItOnFirstUse(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36).
	local := awstest.NewLocal()
	startSecretBroker(t, servedBy(local))
	rec := &recordingTB{TB: t}
	unarmed := unarmedStores()
	unarmed.aws = awstest.Failing(rec)
	if _, stderr, code := runSecretOn(t, unarmed, "list"); code == 0 || len(rec.recorded()) != 1 || !strings.Contains(rec.recorded()[0], "awstest.Failing") {
		t.Fatalf("a list on an AWS broker with no fake armed: exit %d, stderr %q, failures %q; want a failed run and the one failure naming awstest.Failing", code, stderr, rec.recorded())
	}
	armed := newTestStores(t)
	awstest.Use(t, &armed.aws, local, testAccount, adaSignIn)
	if _, stderr, code := runSecretOn(t, armed, "list"); code != 0 {
		t.Fatalf("control: the list with AWS armed: exit %d, stderr %q", code, stderr)
	}
}

// TestAGCPStoreTheTestDidNotArmFailsItOnFirstUse: as TestAStoreTheTestDidNotArmFailsItOnFirstUse,
// on a GCP broker. The environment holds no lent token, no credentials file and no gcloud
// configuration of this machine's, so the sign-in reaches for gcloud and the metadata server,
// which the failing options (gcptest.Failing) answer by failing the test, never through Google's
// own lookups. Control: with the store armed, the same form lists the store.
func TestAGCPStoreTheTestDidNotArmFailsItOnFirstUse(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at writer_options_test.go:100).
	fake := gcptest.NewFakeSecretManager()
	startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLOUDSDK_CONFIG", home)
	for _, name := range []string{"CLOUDSDK_AUTH_ACCESS_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "CLOUDSDK_ACTIVE_CONFIG_NAME", "CLOUDSDK_CORE_ACCOUNT"} {
		t.Setenv(name, "")
	}
	rec := &recordingTB{TB: t}
	unarmed := unarmedStores()
	unarmed.gcp = gcptest.Failing(rec)
	_, stderr, code := runSecretOn(t, unarmed, "list")
	failures := rec.recorded()
	if code == 0 || len(failures) == 0 || slices.ContainsFunc(failures, func(f string) bool { return !strings.Contains(f, "gcptest.Failing") }) {
		t.Fatalf("a list on a GCP broker with no fake armed: exit %d, stderr %q, failures %q; want a failed run and failures naming gcptest.Failing alone", code, stderr, failures)
	}
	armed := newTestStores(t)
	gcptest.UseFake(t, &armed.gcp, fake)
	gcptest.UseIdentity(t, &armed.gcp, "authorized_user", "ada@example.com")
	if _, stderr, code := runSecretOn(t, armed, "list"); code != 0 {
		t.Fatalf("control: the list with GCP armed: exit %d, stderr %q", code, stderr)
	}
}
