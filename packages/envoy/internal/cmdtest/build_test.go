//go:build unix

package cmdtest

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
	"golang.org/x/sys/unix"
)

const (
	// buildPathsEnv names the file TestBuildChild appends each path it was handed to.
	buildPathsEnv = "CMDTEST_BUILD_PATHS"
	// buildSecondEnvEnv makes TestBuildChild's second build ask for another environment.
	buildSecondEnvEnv = "CMDTEST_BUILD_SECOND_ENV"
	// buildLockProbeEnv makes TestBuildChild first try to take the lock of its process's directory
	// of builds (requireOwnDirLocked).
	buildLockProbeEnv = "CMDTEST_BUILD_LOCK_PROBE"
	// buildEarlyEnv makes TestBuildChild first start hello's build early, under nice
	// (startNicedHello): "ask" before its two tests ask for it, "unasked" to stop it as a TestMain
	// does once its tests have ended (stopUnaskedHello), in place of those tests.
	buildEarlyEnv = "CMDTEST_BUILD_EARLY"
	// goLogEnv names the file the go stand-in (goStandIn) appends each build it is asked for to,
	// goRealEnv the go it then runs, and goFailOnceEnv a file whose presence makes it fail the next
	// build, once, removing the file. The nice stand-in (niceStandIn) sets goNicedEnv for the
	// command it runs.
	goLogEnv      = "CMDTEST_GO_LOG"
	goRealEnv     = "CMDTEST_GO_REAL"
	goFailOnceEnv = "CMDTEST_GO_FAIL_ONCE"
	goNicedEnv    = "CMDTEST_GO_NICED"
)

// TestBuildChild is the test the build rows' processes run: two subtests, each a test of its own,
// each asking BuildCommand for hello, running it, and appending the path it was handed to
// buildPathsEnv's file. Where buildEarlyEnv is set it first starts hello's build early, under nice
// (startNicedHello), and where that is "unasked" it stops that build (stopUnaskedHello) in place
// of the subtests. It is skipped where buildChildEnv is unset.
func TestBuildChild(t *testing.T) {
	t.Parallel()
	if os.Getenv(buildChildEnv) == "" {
		t.Skip("subprocess of the build rows")
	}
	if os.Getenv(buildLockProbeEnv) == "1" {
		requireOwnDirLocked(t)
	}
	switch os.Getenv(buildEarlyEnv) {
	case "ask":
		wait := startNicedHello(t)
		defer wait()
	case "unasked":
		stopUnaskedHello(t, startNicedHello(t))
		return
	}
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			c := helloCommand()
			if name == "second" && os.Getenv(buildSecondEnvEnv) == "1" {
				c.Env = append(os.Environ(), "CMDTEST_VARIANT=1")
			}
			binary := BuildCommand(t, c)
			if out, err := exec.Command(binary).Output(); err != nil || string(out) != "hello\n" {
				t.Fatalf("%s printed %q (%v); want hello", binary, out, err)
			}
			f, err := os.OpenFile(os.Getenv(buildPathsEnv), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString(binary + "\n"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// helloCommand is the build of testdata/hello that TestBuildChild's rows ask for.
func helloCommand() Command {
	return Command{Name: "hello", Dir: filepath.Join("testdata", "hello")}
}

// startNicedHello starts hello's build early (StartBuild), as a TestMain does, and waits until the
// go stand-in has been asked for it under nice, where the stand-in blocks until it is killed. It
// returns StartBuild's wait.
func startNicedHello(t *testing.T) func() {
	t.Helper()
	wait := StartBuild(helloCommand())
	testwait.Until(t, "the go stand-in to be asked for hello's build under nice", func() ([]string, bool) {
		builds := readLines(t, os.Getenv(goLogEnv))
		return builds, len(builds) == 1 && strings.HasPrefix(builds[0], "niced build ")
	})
	return wait
}

// stopUnaskedHello stops hello's niced build as a TestMain does once its tests have ended
// (StopUnaskedBuilds), waits for it (wait, StartBuild's), then starts a build of hello with another
// environment, and fails t unless both builds end with no binary and the stop's failure.
func stopUnaskedHello(t *testing.T, wait func()) {
	t.Helper()
	StopUnaskedBuilds()
	testwait.Returns(t, "hello's niced build to end once StopUnaskedBuilds stopped it", wait)
	later := helloCommand()
	later.Env = append(os.Environ(), "CMDTEST_VARIANT=1")
	testwait.Returns(t, "a build of hello started after StopUnaskedBuilds to end", StartBuild(later))
	for _, build := range []struct {
		name string
		c    Command
	}{{"the niced build no test asked for", helloCommand()}, {"the build started after StopUnaskedBuilds", later}} {
		_, _, entry, err := buildEntry(build.c)
		if err != nil {
			t.Fatal(err)
		}
		if entry.path != "" || entry.failure != errUnasked.Error() {
			t.Errorf("%s ended with the binary %q and the failure %q; want no binary and %q", build.name, entry.path, entry.failure, errUnasked.Error())
		}
	}
}

// requireOwnDirLocked fails t unless the directory of this process's builds is locked: a lock taken
// through another open of it, as another process's sweep takes one, would block (EWOULDBLOCK).
func requireOwnDirLocked(t *testing.T) {
	t.Helper()
	dir := builds
	if dir == "" {
		t.Fatal("the process has no directory of builds: its tests do not run under Main")
	}
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatalf("taking the lock of %s answered %v; want EWOULDBLOCK, the lock its process holds", dir, err)
	}
	t.Log("the process's directory of builds is locked")
}

// buildRun is what one run of a build row's process left: the paths its tests were handed, the
// builds the go stand-in was asked for, the process's pid, exit code and output.
type buildRun struct {
	paths, builds []string
	pid, exit     int
	out           string
}

// runBuildChild runs this test binary's TestBuildChild as a process of its own, with mode as
// buildChildEnv, the go and nice stand-ins first on PATH, and env added to its environment. It
// kills the process where this test's waits give up (testwait.Context), and fails t then.
func runBuildChild(t *testing.T, mode string, env ...string) buildRun {
	t.Helper()
	real, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	stand := filepath.Join(dir, "bin")
	if err := os.Mkdir(stand, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{"go": goStandIn, "nice": niceStandIn} {
		if err := testexec.WriteFile(filepath.Join(stand, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	paths, log := filepath.Join(dir, "paths"), filepath.Join(dir, "builds")
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBuildChild$", "-test.v", "-test.count=1")
	cmd.Env = append(os.Environ(), buildChildEnv+"="+mode, buildPathsEnv+"="+paths, goLogEnv+"="+log, goRealEnv+"="+real,
		"PATH="+stand+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("the build row's process was still running where this test's waits give up, so it was killed (%v):\n%s", err, out)
	}
	run := buildRun{pid: cmd.Process.Pid, out: string(out)}
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		run.exit = exitErr.ExitCode()
	case err != nil:
		t.Fatalf("run the build row's process: %v", err)
	}
	run.paths, run.builds = readLines(t, paths), readLines(t, log)
	return run
}

// goStandIn is a go that appends each build it is asked for to goLogEnv's file, after "niced "
// where it runs under the nice stand-in (goNicedEnv). Under nice it then blocks until it is
// killed: exec makes the sleep the stand-in's own process, which the kill of its group ends, and
// so does the parent-death signal of a test process that ended. Otherwise it fails the build once
// where goFailOnceEnv's file is there, and runs goRealEnv's go.
const goStandIn = `#!/bin/sh
if [ "$1" = build ]; then
  echo "${` + goNicedEnv + `:+niced }$*" >>"$` + goLogEnv + `"
  if [ -n "$` + goNicedEnv + `" ]; then
    exec sleep 3600
  fi
  if [ -n "$` + goFailOnceEnv + `" ] && [ -e "$` + goFailOnceEnv + `" ]; then
    rm -f "$` + goFailOnceEnv + `"
    echo "go stand-in: this build fails, once" >&2
    exit 1
  fi
fi
exec "$` + goRealEnv + `" "$@"
`

// niceStandIn is a nice that runs the command after its "-n <n>" at its own priority, with
// goNicedEnv set, so the go stand-in knows it runs under nice and no row depends on how the
// machine schedules a niced process.
const niceStandIn = `#!/bin/sh
shift 2
export ` + goNicedEnv + `=1
exec "$@"
`

// readLines is path's lines, none where it does not exist.
func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	if text := strings.TrimSpace(string(data)); text != "" {
		return strings.Split(text, "\n")
	}
	return nil
}

// requireGone fails t where path is still there.
func requireGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s is still there after its process ended (%v)", path, err)
	}
}

// TestATestProcessUnderMainBuildsEachCommandOnce: under Main, two tests that ask for one build are
// handed one binary, which go built once, in a subdirectory of the process's own directory
// (cmdtest-<pid>-*), and that directory is gone once the process has ended.
func TestATestProcessUnderMainBuildsEachCommandOnce(t *testing.T) {
	t.Parallel()
	run := runBuildChild(t, "main")
	if run.exit != 0 || len(run.paths) != 2 {
		t.Fatalf("the process exited %d with paths %q; want 0 and two:\n%s", run.exit, run.paths, run.out)
	}
	if run.paths[0] != run.paths[1] || len(run.builds) != 1 {
		t.Fatalf("two tests were handed %q after %d builds; want one binary, built once", run.paths, len(run.builds))
	}
	processDir := filepath.Dir(filepath.Dir(run.paths[0]))
	if want := processDirPrefix + strconv.Itoa(run.pid) + "-"; !strings.HasPrefix(filepath.Base(processDir), want) {
		t.Fatalf("the binary is under %s; want a directory named %s*", processDir, want)
	}
	requireGone(t, processDir)
}

// TestABuildWithoutMainFailsNamingMain: a test process whose TestMain does not run Main or Run has
// no directory of builds, so a build fails the test that asked, naming cmdtest.Main, and runs no go
// build.
func TestABuildWithoutMainFailsNamingMain(t *testing.T) {
	t.Parallel()
	run := runBuildChild(t, "plain")
	if run.exit != 1 || len(run.paths) != 0 || len(run.builds) != 0 || !strings.Contains(run.out, "does not run its tests through cmdtest.Main or cmdtest.Run") {
		t.Fatalf("the process exited %d with paths %q after %d builds; want 1, no path, no build, and the failure naming cmdtest.Main:\n%s", run.exit, run.paths, len(run.builds), run.out)
	}
}

// TestAnotherEnvironmentIsAnotherBuildUnderMain: under Main, a test that asks for the build with
// another environment is handed another binary, built again, in a directory of its own, so the
// directory of each binary holds that binary alone.
func TestAnotherEnvironmentIsAnotherBuildUnderMain(t *testing.T) {
	t.Parallel()
	run := runBuildChild(t, "main", buildSecondEnvEnv+"=1")
	if run.exit != 0 || len(run.paths) != 2 {
		t.Fatalf("the process exited %d with paths %q; want 0 and two:\n%s", run.exit, run.paths, run.out)
	}
	if filepath.Dir(run.paths[0]) == filepath.Dir(run.paths[1]) || len(run.builds) != 2 {
		t.Fatalf("builds of two environments were handed %q after %d builds; want two binaries in two directories, two builds", run.paths, len(run.builds))
	}
}

// TestAFailedBuildFailsEveryTestThatAsksUnderMain: under Main, a build that fails fails the test
// that asked with go's own output, and every later test that asks for the same build with that
// output too, without building it again.
func TestAFailedBuildFailsEveryTestThatAsksUnderMain(t *testing.T) {
	t.Parallel()
	failOnce := filepath.Join(t.TempDir(), "fail-once")
	if err := os.WriteFile(failOnce, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	run := runBuildChild(t, "main", goFailOnceEnv+"="+failOnce)
	if run.exit != 1 || !strings.Contains(run.out, "--- FAIL: TestBuildChild/first") || !strings.Contains(run.out, "--- FAIL: TestBuildChild/second") || strings.Count(run.out, "go stand-in: this build fails, once") != 2 {
		t.Fatalf("the process exited %d; want 1, both tests failing, each with go's output:\n%s", run.exit, run.out)
	}
	if len(run.builds) != 1 || len(run.paths) != 0 {
		t.Fatalf("%d builds, paths %q; want one build and no path", len(run.builds), run.paths)
	}
}

// TestATestThatAsksForANicedEarlyBuildStopsItUnderMain: under Main, a test that asks for a build
// StartBuild runs under nice stops that build and builds it again without nice. The go stand-in,
// which blocks while it runs under nice, is asked for hello under nice and then without, the
// process logs that the niced build ended as a test asked for it, and BuildCommand hands both
// tests the second build's binary once the stop has ended the first.
func TestATestThatAsksForANicedEarlyBuildStopsItUnderMain(t *testing.T) {
	t.Parallel()
	run := runBuildChild(t, "main", buildEarlyEnv+"=ask")
	if run.exit != 0 || len(run.paths) != 2 || run.paths[0] != run.paths[1] {
		t.Fatalf("the process exited %d with paths %q; want 0 and one binary handed to both tests:\n%s", run.exit, run.paths, run.out)
	}
	if len(run.builds) != 2 || !strings.HasPrefix(run.builds[0], "niced build ") || !strings.HasPrefix(run.builds[1], "build ") {
		t.Fatalf("the go stand-in was asked for %q; want hello's build under nice, then again without:\n%s", run.builds, run.out)
	}
	if want := "cmdtest: early build hello ended under nice as a test asks for it: building it again without nice"; !strings.Contains(run.out, want) {
		t.Fatalf("the process did not log %q:\n%s", want, run.out)
	}
}

// TestStopUnaskedBuildsStopsANicedEarlyBuildNoTestAskedForUnderMain: under Main, StopUnaskedBuilds,
// which a TestMain calls once its tests have ended, stops a build StartBuild runs under nice that no
// test asked for, and keeps a build no test asked for from starting after it: the process's test
// finds both ended with no binary and the stop's failure, the go stand-in was asked for the first
// alone, and StartBuild logs each failure.
func TestStopUnaskedBuildsStopsANicedEarlyBuildNoTestAskedForUnderMain(t *testing.T) {
	t.Parallel()
	run := runBuildChild(t, "main", buildEarlyEnv+"=unasked")
	if run.exit != 0 || len(run.paths) != 0 {
		t.Fatalf("the process exited %d with paths %q; want 0 and none:\n%s", run.exit, run.paths, run.out)
	}
	if len(run.builds) != 1 || !strings.HasPrefix(run.builds[0], "niced build ") {
		t.Fatalf("the go stand-in was asked for %q; want hello's build under nice alone:\n%s", run.builds, run.out)
	}
	if want := "failed: " + errUnasked.Error(); strings.Count(run.out, want) != 2 {
		t.Fatalf("the process logged %q %d times; want twice, once for each build:\n%s", want, strings.Count(run.out, want), run.out)
	}
}

// TestMainRemovesTheBuildsOfEndedProcesses: before the tests, Main removes each directory of
// builds whose lock no process holds and whose pid runs nowhere here, and keeps one whose lock a
// running process holds, whatever pid its name carries, and a directory whose name only looks like
// one. otherNamespace is what a process in another PID namespace sharing this temporary directory
// and user leaves, as each role container of a Legion pod does: its name carries a pid that runs
// nowhere here, and its process holds its lock.
func TestMainRemovesTheBuildsOfEndedProcesses(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	ended := exec.Command("true")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	gone := strconv.Itoa(ended.Process.Pid)
	dead := filepath.Join(tmp, processDirPrefix+gone+"-left")
	otherNamespace := filepath.Join(tmp, processDirPrefix+gone+"-otherns")
	live := filepath.Join(tmp, processDirPrefix+strconv.Itoa(os.Getpid())+"-running")
	other := filepath.Join(tmp, processDirPrefix+"notapid-x")
	for _, dir := range []string{dead, otherNamespace, live, other} {
		if err := os.MkdirAll(filepath.Join(dir, "build-1"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if processRuns(ended.Process.Pid) {
		t.Skipf("pid %d runs again: another process took it", ended.Process.Pid)
	}
	holdLock(t, otherNamespace)
	holdLock(t, live)
	run := runBuildChild(t, "main", "TMPDIR="+tmp)
	if run.exit != 0 {
		t.Fatalf("the process exited %d:\n%s", run.exit, run.out)
	}
	requireGone(t, dead)
	for _, dir := range []string{otherNamespace, live, other} {
		if _, err := os.Stat(filepath.Join(dir, "build-1")); err != nil {
			t.Fatalf("%s was removed (%v); want it kept", dir, err)
		}
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("TMPDIR holds %d entries after the process; want the three kept, its own directory removed", len(entries))
	}
}

// TestMainKeepsAnUnlockedDirectoryOfAProcessThatRuns: this branch's cmdtest from before the lock
// makes its directory of builds with no lock. Main keeps such a directory while its name's pid runs
// here, so a sweep beside that process does not remove the builds it is still making. (#5123's
// directories, cmdtest-<digits>, are kept by the name check before any of this.)
func TestMainKeepsAnUnlockedDirectoryOfAProcessThatRuns(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	unlocked := filepath.Join(tmp, processDirPrefix+strconv.Itoa(os.Getpid())+"-nolock")
	if err := os.MkdirAll(filepath.Join(unlocked, "build-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	run := runBuildChild(t, "main", "TMPDIR="+tmp)
	if run.exit != 0 {
		t.Fatalf("the process exited %d:\n%s", run.exit, run.out)
	}
	if _, err := os.Stat(filepath.Join(unlocked, "build-1")); err != nil {
		t.Fatalf("%s, unlocked and named for a pid that runs here, was removed (%v); want it kept", unlocked, err)
	}
}

// TestAProcessHoldsTheLockOfItsDirectoryOfBuilds: under Main, the directory of the process's
// builds is locked while its tests run, so no other process's sweep can take it.
func TestAProcessHoldsTheLockOfItsDirectoryOfBuilds(t *testing.T) {
	t.Parallel()
	run := runBuildChild(t, "main", buildLockProbeEnv+"=1")
	if run.exit != 0 || len(run.paths) != 2 {
		t.Fatalf("the process exited %d with paths %q; want 0 and two:\n%s", run.exit, run.paths, run.out)
	}
	if !strings.Contains(run.out, "the process's directory of builds is locked") {
		t.Fatalf("the process did not find its directory of builds locked while its tests ran:\n%s", run.out)
	}
}

// holdLock holds a flock on dir for the rest of t, as a running process holds its directory of
// builds' (makeProcessDir).
func holdLock(t *testing.T, dir string) {
	t.Helper()
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatalf("lock %s: %v", dir, err)
	}
}
