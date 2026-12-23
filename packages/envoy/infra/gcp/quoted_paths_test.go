package gcp_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

var quotedTMPDIRs = []string{"tmp with space", "tmp-sq'x", "tmp-q?x"}

// The data disk's tests and the tailnet service's script tests write paths under their
// t.TempDir into shell text: the device in the bootcmd entry they run, the stand-ins' files in
// the stand-ins they write, and the ready file in the probe they run. Each such path must go in
// as one shell word. Here each of those tests runs again, as a subtest, under each of
// quotedTMPDIRs, so a path that goes in unquoted breaks its script and fails the test. Under the
// plain TMPDIR of the tests' own runs, a quoted path and an unquoted one read the same.
func TestTheScriptFixturesWriteEachTemporaryPathAsOneShellWord(t *testing.T) {
	// Not parallel: t.Setenv sets GOTMPDIR and TMPDIR, which t.TempDir reads, for the whole process.
	tests := maps.Clone(gcp.ScriptTests)
	tests["TestTheDataDiskIsFormattedOnlyWhenItReadsAsZerosToItsEnd"] = TestTheDataDiskIsFormattedOnlyWhenItReadsAsZerosToItsEnd
	tests["TestARefusedDataDiskIsNeverFormattedOnALaterBoot"] = TestARefusedDataDiskIsNeverFormattedOnALaterBoot
	base := t.TempDir()
	for _, name := range quotedTMPDIRs {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(base, name)
			require.NoError(t, os.Mkdir(dir, 0o755))
			t.Setenv("GOTMPDIR", dir)
			t.Setenv("TMPDIR", dir)
			require.True(t, strings.HasPrefix(t.TempDir(), dir+string(os.PathSeparator)), "t.TempDir is not made under %s", dir)
			for _, test := range slices.Sorted(maps.Keys(tests)) {
				t.Run(test, tests[test])
			}
		})
	}
}
