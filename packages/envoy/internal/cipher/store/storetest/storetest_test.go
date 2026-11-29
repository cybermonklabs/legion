package storetest

//ci:builds packages/envoy/internal/cipher/store/storetest . TestStoretestLinksNoContainerRuntime go list -deps .

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
)

// containerModule is the import prefix every testcontainers package shares.
const containerModule = "github.com/testcontainers/testcontainers-go"

// storetest links no testcontainers package. Every Postgres-backed broker test binary links this
// package, ciphertest's and cmd/cipher's among them, and testcontainers' internal/core init
// walks every process on the machine, before any test runs, to name its session: on a box running
// 26,582 processes that took 9.8 s of an agent-secrets test binary's start (GODEBUG=inittrace=1),
// past the 10 s a prompt test gives its helper process to start. storetest makes a database on a
// server it is given (testdb.DatabaseOn) and starts no container, so it needs none of it.
//
// Control: import internal/testpg here again (or in testdb) and this fails, naming the path.
func TestStoretestLinksNoContainerRuntime(t *testing.T) {
	list := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".")
	out, err := list.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list -deps .: %v: %s", err, exit.Stderr)
		}
		t.Fatalf("go list -deps .: %v", err)
	}
	deps := strings.Fields(string(out))
	if len(deps) == 0 {
		t.Fatal("go list -deps . listed no package, so it read nothing this test can judge")
	}
	for _, dep := range deps {
		if dep == containerModule || strings.HasPrefix(dep, containerModule+"/") {
			t.Errorf("storetest links %s: every broker test binary would run testcontainers' process walk at start", dep)
		}
	}
}

// prereqRecorder is a testing.TB that keeps what requireServerURL's testprereq.Require asked of
// it instead of ending the test, so the test reads the failure or the skip a real test would get.
type prereqRecorder struct {
	testing.TB
	failed, skipped string
}

func (r *prereqRecorder) Helper() {}

func (r *prereqRecorder) Fatalf(format string, args ...any) { r.failed = fmt.Sprintf(format, args...) }

func (r *prereqRecorder) Skipf(format string, args ...any) { r.skipped = fmt.Sprintf(format, args...) }

// With BROKER_TEST_DATABASE_URL unset, requireServerURL fails the test on GitHub Actions, naming
// the variable and the jobs that must set it, and skips it, naming the variable, where
// GITHUB_ACTIONS is unset; with it set, it answers the URL and does neither. It calls the helper
// alone, never serverURL, which would bound an empty URL's connects by the recorder's deadline.
// Not parallel: it sets the process's variables.
func TestRequireServerURLFailsOnGitHubActionsAndSkipsElsewhere(t *testing.T) {
	const server = "postgres://storetest@127.0.0.1:1/postgres"
	t.Run("on GitHub Actions", func(t *testing.T) {
		t.Setenv("GITHUB_ACTIONS", "true")
		fixtureenv.Unset(t, DatabaseURLEnv)
		missing := &prereqRecorder{TB: t}
		requireServerURL(missing)
		if !strings.Contains(missing.failed, DatabaseURLEnv+" must be set") || !strings.Contains(missing.failed, "broker-multiprocess") || missing.skipped != "" {
			t.Errorf("with %s unset under GITHUB_ACTIONS=true the helper failed with %q and skipped with %q, want a failure naming the variable and the jobs, and no skip", DatabaseURLEnv, missing.failed, missing.skipped)
		}
		t.Setenv(DatabaseURLEnv, server)
		present := &prereqRecorder{TB: t}
		if got := requireServerURL(present); got != server || present.failed != "" || present.skipped != "" {
			t.Errorf("with %s set the helper answered %q, failed with %q and skipped with %q, want the URL and neither", DatabaseURLEnv, got, present.failed, present.skipped)
		}
	})
	t.Run("off GitHub Actions", func(t *testing.T) {
		fixtureenv.Unset(t, "GITHUB_ACTIONS", DatabaseURLEnv)
		missing := &prereqRecorder{TB: t}
		requireServerURL(missing)
		if !strings.Contains(missing.skipped, DatabaseURLEnv+" must be set") || missing.failed != "" {
			t.Errorf("with %s and GITHUB_ACTIONS unset the helper skipped with %q and failed with %q, want a skip naming the variable and no failure", DatabaseURLEnv, missing.skipped, missing.failed)
		}
		t.Setenv(DatabaseURLEnv, server)
		present := &prereqRecorder{TB: t}
		if got := requireServerURL(present); got != server || present.failed != "" || present.skipped != "" {
			t.Errorf("with %s set the helper answered %q, failed with %q and skipped with %q, want the URL and neither", DatabaseURLEnv, got, present.failed, present.skipped)
		}
	})
}
