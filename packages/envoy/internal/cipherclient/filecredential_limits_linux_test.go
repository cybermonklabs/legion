package cipherclient

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestADispatchCredentialFileReadIsBounded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fifo := filepath.Join(dir, "token.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(dir, "token.large")
	if err := os.WriteFile(large, []byte(strings.Repeat("a", 64<<10+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	limit := filepath.Join(dir, "token.limit")
	if err := os.WriteFile(limit, []byte(strings.Repeat("a", 64<<10)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ name, path, code string }{
		{"a FIFO", fifo, "(not a regular file)"},
		{"a file over the limit", large, "(over 65536 bytes)"},
		{"a directory", dir, "(EISDIR)"},
		{"a file at the limit", limit, ""},
	} {
		done := make(chan error, 1)
		go func() {
			_, err := readDispatchCredentialFile(DispatchTokenFileVar, row.path)
			done <- err
		}()
		select {
		case err := <-done:
			if row.code == "" && err != nil || row.code != "" && (err == nil || !strings.Contains(err.Error(), row.code)) {
				t.Errorf("reading %s: %v, want %q", row.name, err, row.code)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("reading %s did not return within 5s", row.name)
		}
	}
}
