//go:build !unix

package memory_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestTheWriterIsRefusedWithoutAFileLock: on a system without a file lock between processes,
// OpenWriter refuses, naming the lock, before it reads or writes the file.
func TestTheWriterIsRefusedWithoutAFileLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory-secrets.json")
	writeFile(t, path, `{"secrets": []}`)
	if _, err := memory.Open(path); err != nil {
		t.Fatalf("the read-only store could not open the valid file: %v", err)
	}
	writer, err := memory.Backend{}.OpenWriter(t.Context(), secretstore.Settings{
		Store: memory.Name, Prefix: "example/agent-secrets/", Fields: map[string]string{"memory_secrets_file": path},
	}, secretstore.WriterOptions{})
	if writer != nil || err == nil || !strings.Contains(err.Error(), "flock") {
		t.Fatalf("OpenWriter = %v, want the refusal naming the missing file lock", err)
	}
}
