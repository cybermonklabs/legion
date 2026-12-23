package launcher

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var helperChildVariables = []string{
	launcherChildEnv, launcherProcessEnv, launcherTermDialerEnv, namespaceHelperEnv, pidOneHelperEnv,
	roleInitEnv, roleProbeEnv, peerPlanEnv, peerStandInEnv,
}

var mainHelpers = map[string]func(){mainHelperProbeEnv: mainHelperProbe}

const (
	mainHelperProbeEnv  = "LEGION_LAUNCHER_TEST_MAIN_HELPER_PROBE"
	mainHelperProbeLine = "the main helper probe ran\n"
)

func mainHelperProbe() { fmt.Print(mainHelperProbeLine) }

var guardKeep []string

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
// that run them again. Each test that starts such a copy asks helperCopyRefusal first, and
// TestACopyStartedAsAMainHelperRunsAsTheHelper fails in such a build by name.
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
	fixtureenv.MustGuard(guardKeep...)
	for _, name := range []string{ompsessions.DSNFileVariable, ompsessions.StorageVariable} {
		if err := os.Unsetenv(name); err != nil {
			fmt.Fprintln(os.Stderr, "TestMain:", err)
			os.Exit(1)
		}
	}
	os.Exit(testwait.Run(m))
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

// helperCopyRefusal, which each start of a helper's copy asks first, refuses a process that has a
// main helper's marker, and one started as `worker-shim` with peerPlanEnv set, and no other. While
// TestMain is in the build no copy reaches it, so this test is what holds the refusal. It puts
// os.Args back when it ends.
func TestAProcessStartedAsAHelperStartsNoCopy(t *testing.T) {
	// Not parallel: it sets os.Args, and the helper markers' variables (t.Setenv).
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	fixtureenv.Unset(t, mainHelperProbeEnv, peerPlanEnv)
	if err := helperCopyRefusal(); err != nil {
		t.Fatalf("with no helper's marker: %v, want no refusal", err)
	}
	t.Setenv(mainHelperProbeEnv, "1")
	if err := helperCopyRefusal(); err == nil || !strings.Contains(err.Error(), mainHelperProbeEnv) {
		t.Fatalf("with %s=1: %v, want a refusal that names it", mainHelperProbeEnv, err)
	}
	fixtureenv.Unset(t, mainHelperProbeEnv)
	os.Args = []string{args[0], shimArgument}
	if err := helperCopyRefusal(); err != nil {
		t.Fatalf("as `%s` with no %s: %v, want no refusal", shimArgument, peerPlanEnv, err)
	}
	t.Setenv(peerPlanEnv, "{}")
	if err := helperCopyRefusal(); err == nil || !strings.Contains(err.Error(), peerPlanEnv) {
		t.Fatalf("as `%s` with %s set: %v, want a refusal that names it", shimArgument, peerPlanEnv, err)
	}
	os.Args = []string{args[0], "-test.run=^TestRoleInitAgentHelper$"}
	if err := helperCopyRefusal(); err != nil {
		t.Fatalf("with %s set and no `%s` argument: %v, want no refusal", peerPlanEnv, shimArgument, err)
	}
}

// A copy started with a main helper's marker runs as that helper: mainHelperProbe prints its line.
// The probe does not read -h. In a build without TestMain, the testing package reads -h before any
// test runs, prints its own flag usage and exits, so this test fails there by name and its copy
// starts no copy of its own. The session peer's shim stand-in takes `worker-shim` as its first
// argument, ahead of any -h, so no copy of that kind can be checked this way.
func TestACopyStartedAsAMainHelperRunsAsTheHelper(t *testing.T) {
	t.Parallel()
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), self, "-h")
	cmd.Env = append(os.Environ(), mainHelperProbeEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != mainHelperProbeLine {
		t.Fatalf("a copy started as a main helper with -h: %v, printed %q, want exit 0 and %q", err, out, mainHelperProbeLine)
	}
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

// No test of this package can reach the workspace of the pod it runs in. The first two cases fail
// without a Guard in a Legion issue pod, where LEGION_WORKSPACE names the pod's live workspace,
// and name the workspace whose clone a git lock sweep of this package's tests would have swept.
// The third holds whether or not a Guard ran: it checks only that fixtureenv.Isolated, which the
// git and jj fixtures of the sweep's tests build their environment from (fixturegit.Isolated),
// drops a workspace the process holds.
func TestNoTestOfThisPackageCanReachThePodsWorkspace(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	t.Run("the test process holds no workspace of the pod's", func(t *testing.T) {
		fixtureenv.RequireGuarded(t)
		if dir := os.Getenv("LEGION_WORKSPACE"); dir != "" {
			t.Errorf("the test process holds LEGION_WORKSPACE=%s, the workspace a sweep would work", dir)
		}
	})
	t.Run("a generation a start names no workspace in reaches none", func(t *testing.T) {
		started := mergeEnv(os.Environ(), []string{"TOLD=" + t.TempDir()})
		if dir := shimwire.EnvValue(started, "LEGION_WORKSPACE"); dir != "" {
			t.Errorf("a generation started by a test here would have the sweep work %s, the workspace of the process that runs the tests", dir)
		}
	})
	t.Run("a fixture's environment carries no workspace the process holds", func(t *testing.T) {
		decoy := filepath.Join(t.TempDir(), "not-the-pods-workspace")
		t.Setenv("LEGION_WORKSPACE", decoy)
		if got := shimwire.EnvValue(os.Environ(), "LEGION_WORKSPACE"); got != decoy {
			t.Fatalf("this case holds LEGION_WORKSPACE=%q, want the decoy %s it set: it proves nothing of Isolated", got, decoy)
		}
		if dir := shimwire.EnvValue(fixtureenv.Isolated(t.TempDir()), "LEGION_WORKSPACE"); dir != "" {
			t.Errorf("a fixture of this package would run its git and jj under LEGION_WORKSPACE=%s", dir)
		}
	})
}

// No test of this package can reach the session store of the pod it runs in. Both cases fail
// without TestMain's unset in a Legion issue pod, where OMP_SESSION_SQL_DSN_FILE and
// OMP_SESSION_STORAGE name the deployment's shared sessions database, and name the store a
// resume of this package's tests would have queried. A test that wants a session database names
// its own with testdb.DSNFile, in the start's own environment.
func TestNoTestOfThisPackageCanReachThePodsSessionStore(t *testing.T) {
	t.Parallel()
	t.Run("the test process holds no session store of the pod's", func(t *testing.T) {
		for _, name := range []string{ompsessions.DSNFileVariable, ompsessions.StorageVariable} {
			if value := os.Getenv(name); value != "" {
				t.Errorf("the test process holds %s=%s, the session store a resume would query", name, value)
			}
		}
	})
	t.Run("a generation a start names no session store in reaches none", func(t *testing.T) {
		started := mergeEnv(os.Environ(), []string{"TOLD=" + t.TempDir()})
		for _, name := range []string{ompsessions.DSNFileVariable, ompsessions.StorageVariable} {
			if value := shimwire.EnvValue(started, name); value != "" {
				t.Errorf("a generation started by a test here would resume against %s=%s, the session store of the deployment the test process runs in", name, value)
			}
		}
	})
}
