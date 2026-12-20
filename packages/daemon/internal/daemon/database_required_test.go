package daemon

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A Bazel run that loses its PostgreSQL service must fail rather than cache skipped tests.
func TestBazelDaemonTestRequiresPostgres(t *testing.T) {
	t.Parallel()
	if os.Getenv("DAEMON_TEST_MISSING_POSTGRES_CHILD") == "1" {
		testDSN(t)
		return
	}
	child := exec.Command(os.Args[0], "-test.run=^TestBazelDaemonTestRequiresPostgres$", "-test.count=1")
	child.Env = append(os.Environ(), "DAEMON_TEST_MISSING_POSTGRES_CHILD=1", "LEGION_TEST_PG_DSN=")
	if os.Getenv("TEST_SRCDIR") == "" {
		child.Env = append(child.Env, "TEST_SRCDIR="+t.TempDir(), "GO_TEST_RUN_FROM_BAZEL=")
	}
	out, err := child.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "LEGION_TEST_PG_DSN is unset in a Bazel test") {
		t.Fatalf("test without PostgreSQL = %v, output %s; want a failure naming the missing service", err, out)
	}
}
