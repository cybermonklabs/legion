package testbin

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// OMPDir is a fresh directory of the test's own, removed when the test ends, for every path a test
// hands the real Oh My Pi: its HOME, the plugin roots, a repository, a working directory. It
// also points TMPDIR at the directory for the rest of the test, so a file the code under test makes
// for Oh My Pi with os.MkdirTemp("", …), such as the boot gate's load probe, lands there too.
// It must not be called from a parallel test or a test with a parallel ancestor.
//
// Bun, which Oh My Pi runs on, cannot load modules from paths holding a '?', and treats a literal
// backslash as a path separator in module paths. The directory is testtmp.Without's for both
// characters: under os.TempDir() when it holds neither, else under its closest ancestor that holds
// neither, else the module's own .cache/testtmp, else /tmp. A base on another filesystem than Oh My
// Pi's natives cache takes symlinks to it in place of hardlinks (linkTree, natives.go), so OMPHome
// links the natives into a HOME made under the directory whichever base it is. The test fails,
// naming what each base answered, when none qualifies; it never skips.
func OMPDir(t testing.TB) string {
	t.Helper()
	dir := testtmp.Without(t, "", "?\\")
	t.Setenv("TMPDIR", dir)
	return dir
}
