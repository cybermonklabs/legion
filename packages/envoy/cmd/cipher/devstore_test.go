package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

func TestADevelopmentStoreIsWrittenOnlyForABrokerOnThisMachine(t *testing.T) {
	t.Parallel()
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
		{"https://LOCALHOST", false},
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
