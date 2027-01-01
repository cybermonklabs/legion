package daemon

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/testtransport"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const daemonTestParallelism = 4

const (
	killWorldVariable     = "LEGION_KILL_WORLD_DAEMON"
	killWorldRoleVariable = "LEGION_KILL_WORLD_ROLE"
)

var killWorldRoles = map[string]func() int{}

var processDSN string

func TestMain(m *testing.M) {
	if play := killWorldRoles[os.Getenv(killWorldRoleVariable)]; play != nil {
		os.Exit(play())
	}
	if err := flag.Set("test.parallel", strconv.Itoa(daemonTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	if os.Getenv(idleRigURLVariable) != "" || os.Getenv(replyOrderCopy) != "" || os.Getenv(killWorldVariable) != "" {
		os.Exit(testnats.Main(m))
	}
	testtransport.Install()
	// fixtureenv unsets every LEGION_ key a test does not name (internal/fixtureenv, Guard), so the
	// payload export's two inputs are named here with the package's other test inputs.
	fixtureenv.MustGuard("LEGION_KEPT_PROPERTY_SEED", "LEGION_KEPT_PROPERTY_RUNS", "LEGION_KEPT_PROPERTY_STEPS",
		"LEGION_NEWS_MODEL_SEED", "LEGION_NEWS_MODEL_RUNS", "LEGION_NEWS_MODEL_STEPS", "LEGION_NEWS_MODEL_TRACE",
		"LEGION_CLAIMS_MEASURE",
		"LEGION_REASON802_WRITE", "LEGION_REASON802_DIR")
	for _, key := range []string{"TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX", "TEST_SHARD_STATUS_FILE"} {
		if err := os.Unsetenv(key); err != nil {
			fmt.Fprintf(os.Stderr, "TestMain: unset %s for child test processes: %v\n", key, err)
			os.Exit(1)
		}
	}
	processDSN = os.Getenv("LEGION_TEST_PG_DSN")
	executable, err := os.Executable()
	if err == nil {
		err = os.Setenv("LEGION_GH_PATH", executable)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: name this test binary as every daemon's gh (LEGION_GH_PATH): %v\n", err)
		os.Exit(1)
	}
	if processDSN != "" {
		cfg, err := pgconn.ParseConfig(processDSN)
		if err == nil && cfg.Password != "" {
			err = os.Setenv("PGPASSWORD", cfg.Password)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "TestMain: name LEGION_TEST_PG_DSN's password as PGPASSWORD for the idle rig's launchers: %v\n", err)
			os.Exit(1)
		}
	}
	status := testpg.Main("legion_daemon_test", func() int {
		return testbuild.Main(func() int {
			return scratchDispatchTemplateMain(func() int { return testnats.Main(m) })
		})
	})
	if evidence := os.Getenv("LEGION_E2E_STEP_MODELS_EVIDENCE"); status == 0 && evidence != "" {
		if err := checkStepModelsEvidence(evidence); err != nil {
			fmt.Fprintln(os.Stderr, err)
			status = 1
		}
	}
	os.Exit(status)
}

func checkStepModelsEvidence(directory string) error {
	path := filepath.Join(directory, "passed.txt")
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("TestMain: %s: %w", path, err)
	}
	if info.Size() == 0 {
		return fmt.Errorf("TestMain: %s is empty: the step-models chain did not pass", path)
	}
	return nil
}
