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

// TestADevelopmentStoreIsWrittenOnlyForABrokerOnThisMachine: the memory store is a local stack's
// development store, so a broker whose settings name it is refused unless its host is loopback,
// before the file the settings name is opened. Control: the same settings from a loopback broker
// open the writer.
func TestADevelopmentStoreIsWrittenOnlyForABrokerOnThisMachine(t *testing.T) {
	// Not parallel: it signals the test process or changes its signal handling (main.openSecretBackend, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.openSecretBackend, main.runChild, runningChildren set at children.go:77).
	path := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(path, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		broker string
		opens  bool
	}{
		{"http://127.0.0.1:8080", true},
		{"http://localhost:8080", true},
		{"https://broker.example", false},
		{"https://10.0.0.7", false},
	} {
		w, err := openSecretBackend(context.Background(), secretstore.WriterOptions{}, cipheraddr.New(row.broker), memorySettings(path))
		switch {
		case row.opens && err != nil:
			t.Errorf("control: %s: %v, want the writer opened", row.broker, err)
		case !row.opens && (err == nil || !strings.Contains(err.Error(), "development store") || !strings.Contains(err.Error(), "is not on this machine")):
			t.Errorf("%s: %v, want the refusal of a development store a remote broker names", row.broker, err)
		}
		if w != nil {
			_ = w.Close()
		}
	}
}
