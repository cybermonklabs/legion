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
)

// misspelledStore is writer options under an ID no store of the build has.
type misspelledStore struct{}

func (misspelledStore) StoreID() string { return "memroy" }

// TestWriterOptionsForAStoreTheBuildDoesNotHoldStopTheOpen: options under an ID that names no store
// of this build, a misspelled one, would reach no writer and leave the store the command opens on
// its production defaults, so the open refuses them, naming the ID, before any store is opened.
// Control: the same open with no options opens the memory store.
func TestWriterOptionsForAStoreTheBuildDoesNotHoldStopTheOpen(t *testing.T) {
	t.Parallel()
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
	local := awstest.NewLocal()
	startSecretBroker(t, servedBy(local))
	rec := &recordingTB{TB: t}
	unarmed := &testStores{aws: awstest.Failing(rec)}
	if _, stderr, code := runSecretOn(t, unarmed, "list"); code == 0 || len(rec.recorded()) != 1 || !strings.Contains(rec.recorded()[0], "awstest.Failing") {
		t.Fatalf("a list on an AWS broker with no fake armed: exit %d, stderr %q, failures %q; want a failed run and the one failure naming awstest.Failing", code, stderr, rec.recorded())
	}
	armed := newTestStores(t)
	awstest.Use(t, &armed.aws, local, testAccount, adaSignIn)
	if _, stderr, code := runSecretOn(t, armed, "list"); code != 0 {
		t.Fatalf("control: the list with AWS armed: exit %d, stderr %q", code, stderr)
	}
}
