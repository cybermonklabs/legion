package testenvoy_test

//ci:builds packages/envoy ./cmd/listener TestAListenerOfAnotherTreeIsRefusedAsThePinnedOne takes the listener from testbuild.EnvoyBinary, which runs go build ./cmd/listener in packages/envoy (`packages/daemon/internal/testbuild/testbuild.go#buildEnvoy`)

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// The listener the rig runs is the one production runs: built from the commit the pinned image
// carries, with nothing in its tree modified. A binary of any other tree is refused naming the
// revision it was built from and the pinned one, so a proof cannot pass against this checkout's
// listener and say it ran production's.
func TestAListenerOfAnotherTreeIsRefusedAsThePinnedOne(t *testing.T) {
	t.Parallel()
	binary := testbuild.EnvoyBinary(t, "./cmd/listener")
	err := testenvoy.CheckPinned(binary)
	if err == nil {
		t.Fatalf("this checkout's listener %s was taken for the one built from %s", binary, testenvoy.PinnedRevision)
	}
	if !strings.Contains(err.Error(), testenvoy.PinnedRevision) {
		t.Errorf("the refusal does not name the pinned revision %s: %v", testenvoy.PinnedRevision, err)
	}
}

// A file that carries no Go build information says nothing about the commit it came from, so it
// is refused too rather than read as a binary of unknown origin that may pass.
func TestAFileWithNoBuildInformationIsRefusedAsThePinnedListener(t *testing.T) {
	t.Parallel()
	script := filepath.Join(t.TempDir(), "envoy-listener")
	if err := testexec.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := testenvoy.CheckPinned(script); err == nil {
		t.Fatalf("a shell script was taken for the listener built from %s", testenvoy.PinnedRevision)
	}
}

// With no listener named, PinnedBinary does what testprereq.Require does: under
// GITHUB_ACTIONS=true it fails the test, naming PinnedListenerEnv and ci.yaml's agent-harness job,
// and where GITHUB_ACTIONS is unset it skips it naming PinnedListenerEnv. A PinnedBinary that
// skipped on GitHub Actions too would pass that job with every proof on the rig gone from it.
// Both variables are set to "" rather than taken out of the environment, as
// testdb.CheckMissingDSN sets them and for its reason.
func TestPinnedBinaryFailsOnGitHubActionsAndSkipsElsewhere(t *testing.T) {
	// Not parallel: it sets LEGION_E2E_ENVOY_LISTENER and GITHUB_ACTIONS for the whole process (t.Setenv).
	t.Setenv(testenvoy.PinnedListenerEnv, "")
	pinned := func(tb testing.TB) { testenvoy.PinnedBinary(tb) }
	t.Setenv("GITHUB_ACTIONS", "true")
	if failed, skipped := testdb.EndedBy(t, pinned); !strings.Contains(failed, testenvoy.PinnedListenerEnv) || !strings.Contains(failed, "ci.yaml's agent-harness job") || skipped != "" {
		t.Errorf("with %s unset under GITHUB_ACTIONS=true PinnedBinary failed the test with %q and skipped it with %q, want a failure naming %s and ci.yaml's agent-harness job, and no skip",
			testenvoy.PinnedListenerEnv, failed, skipped, testenvoy.PinnedListenerEnv)
	}
	t.Setenv("GITHUB_ACTIONS", "")
	if failed, skipped := testdb.EndedBy(t, pinned); !strings.Contains(skipped, testenvoy.PinnedListenerEnv) || failed != "" {
		t.Errorf("with %s and GITHUB_ACTIONS unset PinnedBinary skipped the test with %q and failed it with %q, want a skip naming %s and no failure",
			testenvoy.PinnedListenerEnv, skipped, failed, testenvoy.PinnedListenerEnv)
	}
}
