package textcheck

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestMain runs the tests with a Go build cache this process can write (runWithWritableGoCache).
func TestMain(m *testing.M) {
	os.Exit(runWithWritableGoCache(m))
}

// runWithWritableGoCache runs the tests with GOCACHE naming a directory this process can write.
// The tests that plant a module and walk it (claimwalk.Walk) run go through packages.Load, and go
// writes build-cache entries into the GOCACHE it inherits. Under Bazel those tests run in
// textcheck_claims_planted_test's sandbox, which mounts host paths read-only, while .bazelrc's ci
// config passes the host's GOCACHE through for the parts that run outside it
// (textcheck_go_list_test and textcheck_claims_walk_test), so every planted load would fail with
// that read-only cache. Where the inherited GOCACHE
// is an absolute path this process cannot write, the whole process creates its own cache under
// os.TempDir, which follows TMPDIR, says so on stderr, and removes the
// cache once every test has run. An unset GOCACHE and a writable one stay as they are, so the
// parts outside the sandbox keep the host's warm cache; a relative GOCACHE or "off" stays too, as
// go refuses or reads it itself.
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

// canWrite reports whether dir, made with its parents where it does not exist, takes a new file.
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
