package testbin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// Under a TMPDIR that holds a '?' or a backslash, OMPDir makes its directory where the path holds
// neither, and TMPDIR names that directory for the rest of the test, so the files the code under
// test makes for Oh My Pi land there too.
func TestOMPDirPassesOverATemporaryDirectoryHoldingAQuestionMarkOrBackslash(t *testing.T) {
	root := testtmp.Without(t, "", "?\\")
	for _, name := range []string{"tmp-q?x", "tmp-b\\x"} {
		t.Run(name, func(t *testing.T) {
			held := filepath.Join(root, name)
			if err := os.Mkdir(held, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TMPDIR", held)
			dir := OMPDir(t)
			if strings.ContainsAny(dir, "?\\") {
				t.Errorf("OMPDir under TMPDIR %s = %q, which holds a '?' or a backslash", held, dir)
			}
			if info, err := os.Stat(dir); err != nil || !info.IsDir() {
				t.Errorf("OMPDir = %q, which is no directory: %v", dir, err)
			}
			if got := os.Getenv("TMPDIR"); got != dir {
				t.Errorf("TMPDIR = %q, want the directory %s", got, dir)
			}
		})
	}
}
