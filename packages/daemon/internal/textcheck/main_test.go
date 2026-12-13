package textcheck

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestMain(m *testing.M) {
	os.Exit(runWithWritableGoCache(m))
}

// Bazel's sandbox mounts an inherited host GOCACHE read-only. Synthetic-module
// loads still write Go build-cache entries; unsandboxed parts can keep using a
// writable inherited cache.
func runWithWritableGoCache(m *testing.M) int {
	inherited := os.Getenv("GOCACHE")
	if !filepath.IsAbs(inherited) || canWrite(inherited) {
		return m.Run()
	}
	cache, err := os.MkdirTemp("", "textcheck-gocache")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain: make a Go build cache:", err)
		return 1
	}
	defer func() {
		if err := os.RemoveAll(cache); err != nil {
			fmt.Fprintln(os.Stderr, "TestMain: remove the Go build cache:", err)
		}
	}()
	if err := os.Setenv("GOCACHE", cache); err != nil {
		fmt.Fprintln(os.Stderr, "TestMain: set GOCACHE:", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "TestMain: the inherited GOCACHE %s cannot be written, so go uses GOCACHE %s\n", inherited, cache)
	return m.Run()
}

func canWrite(dir string) bool {
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return false
	}
	probe, err := os.CreateTemp(dir, "textcheck-probe")
	if err != nil {
		return false
	}
	closed := probe.Close()
	removed := os.Remove(probe.Name())
	return closed == nil && removed == nil
}
