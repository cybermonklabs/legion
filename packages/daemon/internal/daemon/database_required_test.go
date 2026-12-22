package daemon

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A Bazel run that loses its PostgreSQL service must fail rather than cache skipped tests, through
// each helper the race targets open their databases with: testDSN, and isolatedOutboxPool, the
// kept-decision property test's only one.
func TestBazelDaemonTestRequiresPostgres(t *testing.T) {
	t.Parallel()
	helpers := map[string]func(*testing.T){
		"testDSN":            func(t *testing.T) { testDSN(t) },
		"isolatedOutboxPool": func(t *testing.T) { isolatedOutboxPool(t) },
	}
	if name := os.Getenv("DAEMON_TEST_MISSING_POSTGRES_CHILD"); name != "" {
		helpers[name](t)
		return
	}
	for name := range helpers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			child := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^TestBazelDaemonTestRequiresPostgres$", "-test.count=1")
			child.Env = append(os.Environ(), "DAEMON_TEST_MISSING_POSTGRES_CHILD="+name, "LEGION_TEST_PG_DSN=")
			if os.Getenv("TEST_SRCDIR") == "" {
				child.Env = append(child.Env, "TEST_SRCDIR="+t.TempDir(), "GO_TEST_RUN_FROM_BAZEL=")
			}
			out, err := child.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "LEGION_TEST_PG_DSN is unset in a Bazel test") {
				t.Fatalf("%s without PostgreSQL = %v, output %s; want a failure naming the missing service", name, err, out)
			}
		})
	}
}
