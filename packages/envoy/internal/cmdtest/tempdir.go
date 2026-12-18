package cmdtest

import (
	"os"
	"testing"
)

// TempDir creates scratch owned by this test process, not by one test. Main or
// Run removes it after all tests finish. Use it for memoized build inputs and
// test executables whose paths later tests must still be able to run.
func TempDir(t testing.TB, pattern string) string {
	t.Helper()
	if builds == "" {
		t.Fatal("cmdtest.TempDir requires cmdtest.Main or cmdtest.Run")
	}
	dir, err := os.MkdirTemp(builds, pattern)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
