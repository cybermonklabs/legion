package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// The live proofs take their prerequisites through two helpers: liveCLICheckout reads bun on PATH
// and the checkout's node_modules for the proofs CI's daemon-live job runs, and paneOMP reads the
// pinned Oh My Pi and the PostgreSQL for those its agent-harness job runs. Without one, a helper
// skips the proof off GitHub Actions, and on GitHub Actions fails it, naming what it lacks and the
// job that must give it (testprereq.Require). A helper that skipped on GitHub Actions too would
// pass its job with the proof gone from it, and those jobs give every prerequisite, so the path
// that fails never runs in them. This test, which daemon-go runs, takes the prerequisites away one
// to a row and runs the helper under GITHUB_ACTIONS=true and then with it unset, as
// testdb.CheckMissingDSN runs testDSN. The helpers, and testbin's reads of the pinned binaries
// (testbin.OMP, which paneOMP calls, among them), take a testing.TB so that testdb.EndedBy can run
// them. Given both of its prerequisites, liveCLICheckout ends the test neither way and answers the
// checkout, so a row that ends it ends it for the prerequisite the row took away.
func TestTheLiveHelpersFailOnGitHubActionsWithoutTheirPrerequisites(t *testing.T) {
	// Not parallel: it sets GITHUB_ACTIONS, PATH, LEGION_E2E_REPO_ROOT, LEGION_TEST_OMP and LEGION_TEST_PG_DSN for the whole process (t.Setenv).
	installed := t.TempDir()
	if err := os.Mkdir(filepath.Join(installed, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	// exec.LookPath asks only whether this file is executable, and nothing runs it. It is written
	// as a file a test runs all the same (testexec.WriteFile), as docs/testing.md, "A file a test
	// runs", asks of every stub on PATH.
	withBun := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(withBun, "bun"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	checkout := func(tb testing.TB) { liveCLICheckout(tb) }

	t.Run("liveCLICheckout without bun on PATH", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		t.Setenv(testbuild.RootEnv, installed)
		checkMissingPrerequisite(t, liveJob, "bun is not on PATH", checkout)
	})
	t.Run("liveCLICheckout without the checkout's install", func(t *testing.T) {
		t.Setenv("PATH", withBun)
		root := t.TempDir()
		t.Setenv(testbuild.RootEnv, root)
		checkMissingPrerequisite(t, liveJob, filepath.Join(root, "node_modules"), checkout)
	})
	t.Run("liveCLICheckout with bun and the checkout's install", func(t *testing.T) {
		t.Setenv("PATH", withBun)
		t.Setenv(testbuild.RootEnv, installed)
		for _, actions := range []string{"true", ""} {
			t.Setenv("GITHUB_ACTIONS", actions)
			var root string
			if failed, skipped := testdb.EndedBy(t, func(tb testing.TB) { root = liveCLICheckout(tb) }); root != installed || failed != "" || skipped != "" {
				t.Errorf("with GITHUB_ACTIONS=%q liveCLICheckout answered %q, failed the test with %q and skipped it with %q, want %s and neither",
					actions, root, failed, skipped, installed)
			}
		}
	})
	t.Run("paneOMP without LEGION_TEST_OMP", func(t *testing.T) {
		t.Setenv("LEGION_TEST_OMP", "")
		checkMissingPrerequisite(t, agentHarnessJob, "LEGION_TEST_OMP", func(tb testing.TB) { paneOMP(tb) })
	})
	t.Run("paneOMP without LEGION_TEST_PG_DSN", func(t *testing.T) {
		t.Setenv("LEGION_TEST_OMP", filepath.Join(t.TempDir(), "omp"))
		testdb.CheckMissingDSN(t, agentHarnessJob, func(tb testing.TB) { paneOMP(tb) })
	})
}

// checkMissingPrerequisite fails t unless fixture, a helper run without one of its prerequisites,
// does what testprereq.Require does: under GITHUB_ACTIONS=true it fails the test it is given,
// naming what, the prerequisite as the helper's message names it, and ci.yaml's job job, and
// where GITHUB_ACTIONS is unset it skips it naming what. It sets GITHUB_ACTIONS with t.Setenv, to
// "" rather than out of the environment, as testdb.CheckMissingDSN does and for its reason.
func checkMissingPrerequisite(t *testing.T, job, what string, fixture func(testing.TB)) {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "true")
	if failed, skipped := testdb.EndedBy(t, fixture); !strings.Contains(failed, what) || !strings.Contains(failed, "ci.yaml's "+job+" job") || skipped != "" {
		t.Errorf("under GITHUB_ACTIONS=true the helper failed the test with %q and skipped it with %q, want a failure naming %s and ci.yaml's %s job, and no skip",
			failed, skipped, what, job)
	}
	t.Setenv("GITHUB_ACTIONS", "")
	if failed, skipped := testdb.EndedBy(t, fixture); !strings.Contains(skipped, what) || failed != "" {
		t.Errorf("with GITHUB_ACTIONS unset the helper skipped the test with %q and failed it with %q, want a skip naming %s and no failure",
			skipped, failed, what)
	}
}
