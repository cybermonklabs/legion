package launcher

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var helperChildVariables = []string{
	launcherChildEnv, launcherTermDialerEnv, namespaceHelperEnv, pidOneHelperEnv,
	roleInitEnv, roleProbeEnv, peerPlanEnv, peerStandInEnv,
}

var mainHelpers = map[string]func(){mainHelperProbeEnv: mainHelperProbe}

const (
	mainHelperProbeEnv  = "LEGION_LAUNCHER_TEST_MAIN_HELPER_PROBE"
	mainHelperProbeLine = "the main helper probe ran\n"
)

func mainHelperProbe() { fmt.Print(mainHelperProbeLine) }

var guardKeep []string

var runWithSandboxScratch func() error

// TestMain takes out of the process every variable that could lead git or jj to a workspace,
// remote or credential not the test's own (fixtureenv.Guard). The tests here run both, and the
// launcher starts every generation under the process's own environment merged with the start's
// (mergeEnv), which is where the pod's git lock sweep reads the workspace whose clone it sweeps
// (shimwire.EnvValue(env, "LEGION_WORKSPACE") in manager.start, gitLockSweep.learn). In a Legion
// issue pod that variable names the pod's live workspace, so without this a test whose start named
// no workspace of its own would have the sweep remove git locks from the clone the pod's own roles
// work in, under the first pass's rule, which removes every lock no process it can see holds,
// whatever its age (docs/testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md, "A test that starts jj or git inherits no pod's
// environment"). It keeps guardKeep, the gated live tests' own inputs.
//
// It takes out the two variables that name a session store as well, which Guard leaves: Guard
// takes out the LEGION_, GIT_, JJ_, GH_ and GITHUB_ variables and not these. A start's
// environment is mergeEnv(os.Environ(), command.Env) and a resume looks its session up through
// newSessionDial on that environment, so in a Legion issue pod, where OMP_SESSION_SQL_DSN_FILE
// and OMP_SESSION_STORAGE name the deployment's shared sessions database, a test of this package
// would connect to and query the store every agent of the deployment reads and writes. Each test
// here that needs a session database names its own (testdb.DSNFile).
//
// The shim stand-in of the session peer test is this binary run as `<binary> worker-shim`, the
// argv a shim has (roleShim). The test framework would read that argument as no test flag and run
// every test, so TestMain runs the stand-in before anything else, and only in a process that
// carries the test's marker (sessionPeerShim).
//
// Only TestMain makes a helper of a copy a test starts, a mainHelpers helper or the shim stand-in:
// in a build of these tests without it, such a copy runs the tests, each of which starts copies
// that run them again. Each test that starts such a copy asks helperCopyRefusal first.
func TestMain(m *testing.M) {
	if err := os.Setenv("GORACE", childRaceOptions(os.Getenv("GORACE"))); err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		os.Exit(1)
	}
	for name, helper := range mainHelpers {
		if os.Getenv(name) != "" {
			helper()
			os.Exit(0)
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
	for _, name := range []string{ompsessions.DSNFileVariable, ompsessions.StorageVariable} {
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

const reentrySpan = testwait.DefaultSpan + testwait.Margin

const reentryMargin = 5 * time.Second

func reentryEnd(t *testing.T) time.Time {
	end := time.Now().Add(reentrySpan)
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
