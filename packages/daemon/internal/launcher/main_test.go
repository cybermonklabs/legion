package launcher

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var helperChildVariables = []string{
	launcherChildEnv, launcherTermDialerEnv, namespaceHelperEnv, pidOneHelperEnv,
	roleInitEnv, roleProbeEnv, peerPlanEnv, peerStandInEnv, shardHelperEnv,
}

var mainHelpers = map[string]func(){mainHelperProbeEnv: mainHelperProbe}

// shimStandIns run in place of the worker shim: a process started with the shim's argument whose
// environment holds one of these names runs that stand-in and exits with its status.
var shimStandIns = map[string]func() int{}

func startedAsTheAgentProgram() bool {
	return len(os.Args) > 1 && os.Args[1] == agentProgramArgument
}

const (
	mainHelperProbeEnv  = "LEGION_LAUNCHER_TEST_MAIN_HELPER_PROBE"
	mainHelperProbeLine = "the main helper probe ran\n"
)

func mainHelperProbe() { fmt.Print(mainHelperProbeLine) }

var guardKeep []string

var runWithSandboxScratch func() error

func TestMain(m *testing.M) {
	if err := os.Setenv("GORACE", childRaceOptions(os.Getenv("GORACE"))); err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		os.Exit(1)
	}
	if startedAsTheAgentProgram() {
		if slices.Contains(os.Args, unshownAgentArgument) {
			unshownAgentProgram()
		}
		agentruntest.Main()
		os.Exit(0)
	}
	if slices.Equal(os.Args[1:], []string{"launcher", HomeCommandSubcommand}) {
		if err := HomeCommand(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	for name, helper := range mainHelpers {
		if os.Getenv(name) != "" {
			helper()
			os.Exit(0)
		}
	}
	if len(os.Args) > 1 && os.Args[1] == shimArgument {
		for name, standIn := range shimStandIns {
			if os.Getenv(name) != "" {
				os.Exit(standIn())
			}
		}
	}
	if startedAsThePeerShim() {
		os.Exit(sessionPeerShim())
	}
	for _, name := range helperChildVariables {
		if os.Getenv(name) != "" {
			os.Exit(testwait.Run(m))
		}
	}
	if runWithSandboxScratch != nil && os.Getenv("LEGION_TEST_LAUNCHER_SHORT_SCRATCH") == "1" && !listsOnly() {
		if err := runWithSandboxScratch(); err != nil {
			if status, ok := err.(*exec.ExitError); ok {
				os.Exit(status.ExitCode())
			}
			fmt.Fprintln(os.Stderr, "TestMain:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	fixtureenv.MustGuard(guardKeep...)
	for _, name := range []string{ompsessions.DSNFileVariable, ompsessions.StorageVariable, "TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX", "TEST_SHARD_STATUS_FILE"} {
		if err := os.Unsetenv(name); err != nil {
			fmt.Fprintln(os.Stderr, "TestMain:", err)
			os.Exit(1)
		}
	}
	os.Exit(testwait.Run(m))
}

func listsOnly() bool {
	return slices.ContainsFunc(os.Args[1:], func(arg string) bool {
		return strings.HasPrefix(strings.TrimLeft(arg, "-"), "test.list")
	})
}

func childRaceOptions(options string) string {
	const noSleep = "atexit_sleep_ms=0"
	if fields := strings.Fields(options); len(fields) > 0 && fields[len(fields)-1] == noSleep {
		return options
	}
	if strings.TrimSpace(options) == "" {
		return noSleep
	}
	return options + " " + noSleep
}

func startedAsThePeerShim() bool {
	return len(os.Args) > 1 && os.Args[1] == shimArgument && os.Getenv(peerPlanEnv) != ""
}

func helperCopyRefusal() error {
	if startedAsTheAgentProgram() {
		return fmt.Errorf("this process has %s as its first argument, so a test started it as the agent program of a run, but it runs the tests: this build of the tests has no TestMain that runs the program, and a copy started here would run the tests again", agentProgramArgument)
	}
	for name := range mainHelpers {
		if os.Getenv(name) != "" {
			return fmt.Errorf("this process has %s set, so a test started it as one of TestMain's helpers, but it runs the tests: this build of the tests has no TestMain that runs the helper, and a copy started here would run the tests again", name)
		}
	}
	if startedAsThePeerShim() {
		return fmt.Errorf("this process is `%s` with %s set, so a test started it as the session peer's shim stand-in, but it runs the tests: this build of the tests has no TestMain that runs the stand-in, and a copy started here would run the tests again", shimArgument, peerPlanEnv)
	}
	return nil
}

func reentry(t *testing.T, helper string) []string {
	return reentryUntil(reentryEnd(t), helper)
}

func reentrySpan() time.Duration { return testwait.DefaultSpan + testwait.Margin() }

const reentryMargin = 5 * time.Second

func reentryEnd(t *testing.T) time.Time {
	end := time.Now().Add(reentrySpan())
	if deadline, ok := t.Deadline(); ok && deadline.Add(-reentryMargin).Before(end) {
		return deadline.Add(-reentryMargin)
	}
	return end
}

func reentryUntil(end time.Time, helper string) []string {
	return []string{"-test.run=^" + helper + "$", "-test.timeout=" + max(time.Until(end).Truncate(time.Second), time.Second).String()}
}

func exitHelper(t *testing.T) {
	if t.Failed() {
		t.FailNow()
	}
	os.Exit(0)
}

const runsAloneVariable = "LAUNCHER_TEST_RUNS_ALONE"

func requireRunsAlone(t *testing.T, what string) {
	t.Helper()
	if refused := runsBeside(t); refused != nil {
		t.Fatalf("%s reads the whole process, so its caller must run beside no other test, and this test runs in parallel: %v", what, refused)
	}
}

func runsBeside(t *testing.T) (refused any) {
	defer func() { refused = recover() }()
	t.Setenv(runsAloneVariable, "1")
	return nil
}

const (
	shardedParentEnv = "LAUNCHER_TEST_SHARDED_PARENT"
	shardHelperEnv   = "LAUNCHER_TEST_SHARD_HELPER"
)

// TestAHelperOutsideItsParentsShardStillRuns starts this binary as wrapper.sh starts a shard of
// it, in a shard that holds this test and not TestShardedParentsHelper, and that copy starts the
// helper as every test here starts one, under its own environment. Only a test main that shards
// by TEST_TOTAL_SHARDS, as rules_go's does, has such a shard; under go test the test skips.
func TestAHelperOutsideItsParentsShardStillRuns(t *testing.T) {
	t.Parallel()
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv(shardedParentEnv) != "" {
		marker := filepath.Join(t.TempDir(), "ran")
		helper := exec.Command(self, reentry(t, "TestShardedParentsHelper")...)
		helper.Env = append(os.Environ(), shardHelperEnv+"="+marker)
		out, err := helper.CombinedOutput()
		if _, statErr := os.Stat(marker); err != nil || statErr != nil {
			t.Fatalf("the helper, started under this shard's environment, did not run (exit %v, marker %v):\n%s", err, statErr, out)
		}
		return
	}
	total, index := shardWithout(t, self, "TestAHelperOutsideItsParentsShardStillRuns", "TestShardedParentsHelper")
	parent := exec.Command(self, append(reentry(t, "TestAHelperOutsideItsParentsShardStillRuns"), "-test.v")...)
	parent.Env = append(shardEnv(t, total, index), shardedParentEnv+"=1")
	out, err := parent.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestAHelperOutsideItsParentsShardStillRuns") {
		t.Fatalf("shard %d of %d, which holds this test and not its helper, failed (%v):\n%s", index, total, err, out)
	}
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestShardedParentsHelper(t *testing.T) {
	marker := os.Getenv(shardHelperEnv)
	if marker == "" {
		return
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// shardWithout finds a shard, by the count and index wrapper.sh gives, whose list holds test and
// not helper. It skips when every listing holds both: the binary's test main does not shard.
func shardWithout(t *testing.T, self, test, helper string) (total, index int) {
	t.Helper()
	shards := false
	listing := testwait.Context(t)
	for total := 2; total <= 8; total++ {
		for index := range total {
			list := exec.CommandContext(listing, self, "-test.list", "^("+test+"|"+helper+")$")
			list.Env = shardEnv(t, total, index)
			out, err := list.Output()
			if err != nil {
				var stderr []byte
				if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
					stderr = exit.Stderr
				}
				t.Fatalf("list shard %d of %d: %v\n%s", index, total, err, stderr)
			}
			names := strings.Fields(string(out))
			holdsTest, holdsHelper := slices.Contains(names, test), slices.Contains(names, helper)
			if holdsTest && !holdsHelper {
				return total, index
			}
			shards = shards || !holdsTest || !holdsHelper
		}
	}
	if !shards {
		t.Skip("this binary's test main lists every test whatever TEST_TOTAL_SHARDS says, so it has no shard to start a helper outside")
	}
	t.Fatalf("no shard of 2 to 8 holds %s without %s", test, helper)
	return 0, 0
}

// shardEnv is this process's environment with the shard variables wrapper.sh gives a shard:
// rules_go's test main touches TEST_SHARD_STATUS_FILE before it picks the shard's tests, and
// stops the binary where that file cannot be made.
func shardEnv(t *testing.T, total, index int) []string {
	return append(os.Environ(), "TEST_TOTAL_SHARDS="+strconv.Itoa(total), "TEST_SHARD_INDEX="+strconv.Itoa(index),
		"TEST_SHARD_STATUS_FILE="+filepath.Join(t.TempDir(), "shard-status"))
}
