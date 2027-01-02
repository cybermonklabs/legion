package cipherclient

import (
	"errors"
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
	limitText := strings.Repeat("a", 64<<10)
	if err := os.WriteFile(limit, []byte(limitText), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, path string
		want       error
	}{
		{"a FIFO", fifo, errDispatchFileNotRegular},
		{"a file over the limit", large, errDispatchFileTooLarge},
		{"a directory", dir, syscall.EISDIR},
		{"a file at the limit", limit, nil},
	} {
		type result struct {
			text string
			err  error
		}
		done := make(chan result, 1)
		go func() {
			text, err := readDispatchCredentialFile(dispatchTokenFileVar, row.path)
			done <- result{text, err}
		}()
		select {
		case got := <-done:
			if !errors.Is(got.err, row.want) {
				t.Errorf("reading %s did not preserve the expected error identity", row.name)
			}
			if row.want == nil && got.err == nil && got.text != limitText {
				t.Error("reading at the byte limit did not return the entire file")
			}
		case <-time.After(5 * time.Second):
			t.Errorf("reading %s did not return within 5s", row.name)
		}
	}
}
