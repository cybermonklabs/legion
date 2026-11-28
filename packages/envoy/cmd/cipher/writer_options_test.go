package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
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
