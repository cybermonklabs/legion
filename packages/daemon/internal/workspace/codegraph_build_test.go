package workspace

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/envlisting"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func fakeCodegraphBundle(t *testing.T, callLog, version, cases string) {
	t.Helper()
	bundle := t.TempDir()
	if err := os.Mkdir(filepath.Join(bundle, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if version != "" {
		manifest := `{"name":"@colbymchenry/codegraph-linux-x64","version":"` + version + `"}` + "\n"
		if err := os.WriteFile(filepath.Join(bundle, "package.json"), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$1\" >> '" + callLog + "'\ncase \"$1\" in\n" + cases + "esac\n"
	if err := execfile.Write(filepath.Join(bundle, "bin", "codegraph"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(bundle, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func recordPath(dir string) string { return filepath.Join(dir, ".codegraph", warmBuildName) }

func writeWarmBuildRecord(t *testing.T, dir string, rec warmBuild) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".codegraph"), 0o700); err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordPath(dir), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readWarmBuildRecord(t *testing.T, dir string) (warmBuild, bool) {
	t.Helper()
	body, err := os.ReadFile(recordPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return warmBuild{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(body), "\n") != 1 || !strings.HasSuffix(string(body), "\n") {
		t.Fatalf("the build record is not one line: %q", body)
	}
	var rec warmBuild
	if err := json.Unmarshal(body, &rec); err != nil {
		t.Fatalf("the build record %q does not parse: %v", body, err)
	}
	return rec, true
}

func processEnded(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	return len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X")
}

//nolint:paralleltest // changes codegraphMemoryCap and PATH, and captures os.Stderr.
func TestWarmCodegraphIndexEndsABuildAtItsMemoryCap(t *testing.T) {
	saved := codegraphMemoryCap
	codegraphMemoryCap = 16 << 20
	t.Cleanup(func() { codegraphMemoryCap = saved })
	scratch := t.TempDir()
	callLog, pids, holding := filepath.Join(scratch, "calls.log"), filepath.Join(scratch, "pids"), filepath.Join(scratch, "holding")
	fakeCodegraphBundle(t, callLog, "1.5.0", `status) echo '{"initialized":false}' ;;
init)
  held=$(head -c 67108864 /dev/zero | tr '\0' x)
  sleep 86400 &
  set -- $(sed 's/.*) //' /proc/$$/stat)
  echo "$$ $! $3" > '`+pids+`'
  : > '`+holding+`'
  wait
  ;;
`)
	dir := t.TempDir()
	captured := captureStderr(t)
	c := clocktest.New(time.Date(2026, 11, 24, 15, 59, 0, 0, time.UTC))

	returned := make(chan struct{})
	go func() {
		defer close(returned)
		warmCodegraphIndexOn(context.Background(), c, procgroup.NoReaper, true, dir, time.Now(), "", "")
	}()
	var standIn, sleeper, group int
	t.Cleanup(func() {
		for _, pid := range []int{standIn, sleeper} {
			if pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		testwait.Receive(t, "the warm-up to return once its build was gone", returned)
	})
	testwait.Eventually(t, "the stand-in init to hold its 64 MiB", func() bool {
		_, err := os.Stat(holding)
		return err == nil
	})
	body, err := os.ReadFile(pids)
	if err != nil {
		t.Fatal(err)
	}
	if fields := strings.Fields(string(body)); len(fields) == 3 {
		standIn, _ = strconv.Atoi(fields[0])
		sleeper, _ = strconv.Atoi(fields[1])
		group, _ = strconv.Atoi(fields[2])
	}
	if standIn == 0 || sleeper == 0 || group == 0 {
		t.Fatalf("the stand-in recorded %q, want its pid, its sleep's pid and its process group", body)
	}
	if group != standIn {
		t.Errorf("the build ran in process group %d, want a group of its own led by the build (%d); this test's group is %d", group, standIn, syscall.Getpgrp())
	}

	if armed := c.Armed(); len(armed) < 2 {
		t.Fatalf("the fake clock holds %d timers (%v) once the build holds its memory, want the build's bound and the memory watch's first read", len(armed), armed)
	}
	c.Advance(codegraphMemoryPoll)
	select {
	case <-returned:
	case <-time.After(testwait.Bounded(t, 20*time.Second, 5*time.Second)):
		t.Fatalf("the warm-up was still building after the first read past its build's 64 MiB under a 16 MiB cap; stderr so far:\n%s", captured())
	}
	testwait.Eventually(t, "the build and the sleep in its group to have ended", func() bool {
		return processEnded(standIn) && processEnded(sleeper)
	})
	stderr := captured()
	line := regexp.MustCompile(`(?m)^\[legion\] codegraph init for ` + regexp.QuoteMeta(dir) + ` ended at its memory cap: its process group read ([0-9]+) MiB, over the cap of 16 MiB\b.*$`)
	found := line.FindStringSubmatch(stderr)
	if found == nil {
		t.Fatalf("stderr lacks the line naming the cap and the peak:\n%s", stderr)
	}
	peak, _ := strconv.Atoi(found[1])
	if peak < 16 {
		t.Errorf("the line names a peak of %d MiB, want one over the 16 MiB cap: %s", peak, found[0])
	}
	if _, err := os.Stat(filepath.Join(dir, ".codegraph", warmLeaseName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the lease is still held after the build was ended (stat: %v)", err)
	}
	rec, ok := readWarmBuildRecord(t, dir)
	if !ok {
		t.Fatal("the warm-up left no record of the build it ended at its cap")
	}
	if rec.Outcome != warmOutcomeMemoryCap || rec.Subcommand != "init" || rec.Cap != 16<<20 || rec.Peak>>20 != uint64(peak) {
		t.Errorf("the record is %+v, want init ended %q at the 16 MiB cap with the peak the line names (%d MiB)", rec, warmOutcomeMemoryCap, peak)
	}
}

//nolint:paralleltest // fakeCodegraphBundle changes the process PATH with t.Setenv.
func TestWarmCodegraphIndexBoundsCodegraphsParseWorkers(t *testing.T) {
	scratch := t.TempDir()
	callLog, seen := filepath.Join(scratch, "calls.log"), filepath.Join(scratch, "init.env")
	fakeCodegraphBundle(t, callLog, "1.5.0", `status) echo '{"initialized":false}' ;;
init) env > '`+seen+`' ;;
`)
	dir := t.TempDir()

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	listing, err := os.ReadFile(seen)
	if err != nil {
		t.Fatalf("the stand-in init recorded no environment: %v; calls %v", err, stubCalls(t, callLog))
	}
	vars := envlisting.Vars(string(listing))
	if got, set := vars["CODEGRAPH_PARSE_WORKERS"]; !set || got != "1" {
		t.Fatalf("the build's environment has CODEGRAPH_PARSE_WORKERS=%q (set: %v), want 1: %v", got, set, vars)
	}
}

//nolint:paralleltest // fakeCodegraphBundle changes the process PATH with t.Setenv.
func TestWarmCodegraphIndexEnvironmentCarriesNoWalDefer(t *testing.T) {
	scratch := t.TempDir()
	callLog, seen := filepath.Join(scratch, "calls.log"), filepath.Join(scratch, "index.env")
	fakeCodegraphBundle(t, callLog, "1.6.4", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index) env > '`+seen+`' ;;
`)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".codegraph"), 0o700); err != nil {
		t.Fatal(err)
	}

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	listing, err := os.ReadFile(seen)
	if err != nil {
		t.Fatalf("the stand-in index recorded no environment: %v; calls %v", err, stubCalls(t, callLog))
	}
	if got, set := envlisting.Vars(string(listing))["CODEGRAPH_NO_WAL_DEFER"]; !set || got != "1" {
		t.Fatalf("the repair's environment has CODEGRAPH_NO_WAL_DEFER=%q (set: %v), want 1", got, set)
	}
}

// The warm-up's build gets the full-build lock that the agents beside it take, as pi-codegraph reads it, and no
// XDG_STATE_HOME: an issue pod tells every role one CODEGRAPH_BUILD_LOCK and an XDG_STATE_HOME of its own.
//
//nolint:paralleltest // fakeCodegraphBundle changes the process PATH, and the rows change the environment with t.Setenv.
func TestWarmCodegraphIndexPassesOnTheBuildLockThatItsAgentsTake(t *testing.T) {
	home := t.TempDir()
	for _, tc := range []struct{ name, lock, state, want string }{
		{"an issue pod's role", "/legion/scratch/state/.codegraph/build.lock", "/legion/scratch/state/worker", "/legion/scratch/state/.codegraph/build.lock"},
		{"a host that sets XDG_STATE_HOME", "", "/srv/state", "/srv/state/codegraph/build.lock"},
		{"a host that sets HOME alone", "", "", home + "/.local/state/codegraph/build.lock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CODEGRAPH_BUILD_LOCK", tc.lock)
			t.Setenv("XDG_STATE_HOME", tc.state)
			t.Setenv("HOME", home)
			scratch := t.TempDir()
			callLog, seen := filepath.Join(scratch, "calls.log"), filepath.Join(scratch, "init.env")
			fakeCodegraphBundle(t, callLog, "1.6.4", `status) echo '{"initialized":false}' ;;
init) env > '`+seen+`' ;;
`)
			WarmCodegraphIndex(context.Background(), procgroup.NoReaper, t.TempDir(), time.Now())
			listing, err := os.ReadFile(seen)
			if err != nil {
				t.Fatalf("the stand-in init recorded no environment: %v; calls %v", err, stubCalls(t, callLog))
			}
			vars := envlisting.Vars(string(listing))
			if got := vars["CODEGRAPH_BUILD_LOCK"]; got != tc.want {
				t.Errorf("the warm-up's build ran with CODEGRAPH_BUILD_LOCK=%q, want %q, the lock its agents take", got, tc.want)
			}
			if got, set := vars["XDG_STATE_HOME"]; set {
				t.Errorf("the warm-up's build ran with XDG_STATE_HOME=%q, want none", got)
			}
		})
	}
}

func TestStopCodegraphGroupAnswersAGoneGroupAsDone(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid, waited := cmd.Process.Pid, false
	t.Cleanup(func() {
		if !waited {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = cmd.Wait()
		}
	})
	if err := stopCodegraphGroup(pid); err != nil {
		t.Fatalf("stopCodegraphGroup of a live group = %v, want nil", err)
	}
	err := cmd.Wait()
	waited = true
	if procgroup.Ended(err).Signal == "" {
		t.Fatalf("the group's leader ended with %v, want the SIGTERM", err)
	}
	if err := stopCodegraphGroup(pid); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("stopCodegraphGroup of a reaped group = %v, want os.ErrProcessDone", err)
	}
}

func recordedOutcomeStandIn(initEnd string) string {
	return `status) if [ -e .codegraph/begun ]; then echo '{"initialized":true,"index":{"state":"indexing"}}'; else echo '{"initialized":false}'; fi ;;
init) mkdir -p .codegraph; : > .codegraph/begun; ` + initEnd + ` ;;
index) exit 0 ;;
`
}

func warmUpTwiceAfterADeath(t *testing.T, initEnd, want string, first func(dir string)) {
	t.Helper()
	noStopSettle(t)
	callLog := filepath.Join(t.TempDir(), "calls.log")
	fakeCodegraphBundle(t, callLog, "1.5.0", recordedOutcomeStandIn(initEnd))
	dir := t.TempDir()

	first(dir)
	if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "init"}) {
		t.Fatalf("the first warm-up's calls = %v, want status then init", calls)
	}
	rec, ok := readWarmBuildRecord(t, dir)
	if !ok || rec.Outcome != want || rec.Subcommand != "init" || rec.CodeGraph != "1.5.0" || rec.Cap != codegraphMemoryCap {
		t.Fatalf("the first warm-up left the record %+v (present: %v), want init ended %q under CodeGraph 1.5.0 at the cap %d", rec, ok, want, codegraphMemoryCap)
	}
	indexed.Delete(dir)
	captured := captureStderr(t)

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	stderr := captured()
	if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "init", "status"}) {
		t.Fatalf("the calls across both warm-ups = %v, want the second to run status alone: the build died, and a repair would run it again on the same disk", calls)
	}
	if !strings.Contains(stderr, "codegraph init started "+rec.Started.Format(time.RFC3339)) || !strings.Contains(stderr, strconv.Quote(want)) {
		t.Errorf("the second warm-up's stderr lacks one line naming the build, its start and %q:\n%s", want, stderr)
	}
}

func warmUpOnce(dir string) {
	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
}

//nolint:paralleltest // fakeCodegraphBundle changes PATH, and captureStderr replaces os.Stderr.
func TestWarmCodegraphIndexHoldsTheSecondBuildInARowThatDiedUnseen(t *testing.T) {
	callLog := filepath.Join(t.TempDir(), "calls.log")
	fakeCodegraphBundle(t, callLog, "1.5.0", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index) exit 0 ;;
`)
	dir := t.TempDir()
	started := time.Date(2026, 11, 24, 15, 59, 0, 0, time.UTC)
	died := warmBuild{Subcommand: "init", Started: started, Outcome: warmOutcomeRunning, CodeGraph: "1.5.0", Cap: codegraphMemoryCap, Exits: 1, Run: "gone/tester/1"}
	writeWarmBuildRecord(t, dir, died)
	captured := captureStderr(t)

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	stderr := captured()
	if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status"}) {
		t.Fatalf("codegraph calls = %v, want status alone on a workspace where two builds in a row died unseen", calls)
	}
	want := regexp.MustCompile(`(?m)^\[legion\] codegraph warm-up for ` + regexp.QuoteMeta(dir) + ` skipped: its last build, codegraph init started 2026-11-24T15:59:00Z, ended "running", .*died unseen.*the last of 2 builds in a row.*$`)
	if lines := want.FindAllString(stderr, -1); len(lines) != 1 {
		t.Errorf("stderr holds %d lines naming the build that died unseen, want one:\n%s", len(lines), stderr)
	}
	if rec, ok := readWarmBuildRecord(t, dir); !ok || rec != died {
		t.Errorf("the record is %+v (present: %v), want it left as it was, %+v", rec, ok, died)
	}
	if _, err := os.Stat(filepath.Join(dir, ".codegraph", warmLeaseName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the lease is still held (stat: %v)", err)
	}
}

func aliveAs(t *testing.T, name string) int {
	t.Helper()
	process := exec.Command("/bin/bash", "-c", "exec -a "+name+" sleep 86400")
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = process.Process.Kill()
		_ = process.Wait()
	})
	testwait.Eventually(t, "the process to be named "+name, func() bool {
		cmdline, _ := os.ReadFile("/proc/" + strconv.Itoa(process.Process.Pid) + "/cmdline")
		return strings.HasPrefix(string(cmdline), name+"\x00")
	})
	return process.Process.Pid
}

var locksOfCodeGraph = []string{"codegraph.lock", "rebuild.pid", "writer.pid"}

func leaveLocks(t *testing.T, dir string, pid int, age time.Duration) {
	t.Helper()
	at, owner := time.Now().Add(-age), strconv.Itoa(pid)
	for _, name := range locksOfCodeGraph {
		path, body := filepath.Join(dir, ".codegraph", name), owner
		if name != "codegraph.lock" {
			body = `{"pid":` + owner + `,"mode":"rebuild","startedAt":1798743029129,"ready":false}` + "\n"
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

func locksLeft(t *testing.T, dir string) map[string]string {
	t.Helper()
	left := map[string]string{}
	for _, name := range locksOfCodeGraph {
		body, err := os.ReadFile(filepath.Join(dir, ".codegraph", name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		left[name] = string(body)
	}
	return left
}

func leaveKilledBuild(t *testing.T, rec warmBuild, lockAge time.Duration) (dir string) {
	t.Helper()
	dir = t.TempDir()
	rec.Subcommand, rec.Started, rec.Outcome = "init", time.Now().Add(-time.Hour), warmOutcomeRunning
	rec.CodeGraph, rec.Cap = "1.6.4", codegraphMemoryCap
	writeWarmBuildRecord(t, dir, rec)
	leaveLocks(t, dir, aliveAs(t, "codegraph"), lockAge)
	lease, touched := filepath.Join(dir, ".codegraph", warmLeaseName), time.Now().Add(-3*time.Minute)
	if err := os.WriteFile(lease, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(lease, touched, touched); err != nil {
		t.Fatal(err)
	}
	return dir
}

//nolint:paralleltest // fakeCodegraphBundle changes PATH.
func TestWarmCodegraphIndexRepairsABuildThatDied(t *testing.T) {
	for _, tc := range []struct {
		name         string
		by, now      string
		before, want int
	}{
		{"with its container or its pod", "gone/tester/2", "this/tester/3", 0, 1},
		{"under a shim or an earlier release, which name no run", "", "this/tester/3", 0, 1},
		{"at a stop, and the launcher lives", "this/tester/2", "this/tester/3", 0, 0},
		{"at a stop, after a build that failed", "this/tester/2", "this/tester/3", 1, 1},
		{"at the stop of another role", "this/reviewer/3", "this/tester/3", 0, 0},
		{"while its agent lives, as the memory guard ends one", "this/tester/3", "this/tester/3", 0, 1},
		{"under a launcher whose name only begins the same", "th/tester/2", "this/tester/3", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scratch := t.TempDir()
			callLog, seen := filepath.Join(scratch, "calls.log"), filepath.Join(scratch, "seen")
			fakeCodegraphBundle(t, callLog, "1.6.4", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index) [ -z "$(ls .codegraph | grep -e 'codegraph[.]lock' -e '[.]pid')" ] || exit 1; cp .codegraph/`+warmBuildName+` '`+seen+`' ;;
`)
			dir := leaveKilledBuild(t, warmBuild{Exits: tc.before, Run: tc.by}, 4*time.Minute)

			WarmCodegraphIndexUnder(context.Background(), procgroup.NoReaper, dir, tc.now)
			if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "index"}) {
				t.Fatalf("codegraph calls = %v, want status and then a repair", calls)
			}
			body, err := os.ReadFile(seen)
			if err != nil {
				t.Fatalf("the repair ran with the locks of the dead build, or found no record: %v", err)
			}
			var rec warmBuild
			if err := json.Unmarshal(body, &rec); err != nil {
				t.Fatal(err)
			}
			if rec.Exits != tc.want || rec.Run != tc.now {
				t.Errorf("the record of the repair is %+v, want %d failed builds before it, for the run %q", rec, tc.want, tc.now)
			}
			if rec, left := readWarmBuildRecord(t, dir); left {
				t.Errorf("a repair that ended well left the record %+v", rec)
			}
		})
	}
}

//nolint:paralleltest // fakeCodegraphBundle changes PATH.
func TestAWarmUpThatFindsADeadBuildRemovesItsLocksAlsoWhenItBuildsNothing(t *testing.T) {
	callLog := filepath.Join(t.TempDir(), "calls.log")
	fakeCodegraphBundle(t, callLog, "1.6.4", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
`)
	dir := leaveKilledBuild(t, warmBuild{Exits: 1, Run: "gone/tester/2"}, 4*time.Minute)

	WarmCodegraphIndexUnder(context.Background(), procgroup.NoReaper, dir, "this/tester/3")
	if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status"}) {
		t.Fatalf("codegraph calls = %v, want status alone after two builds in a row that died", calls)
	}
	if left := locksLeft(t, dir); len(left) != 0 {
		t.Errorf("the warm-up took the lease of the dead build and left its locks: %v", left)
	}
}

//nolint:paralleltest // noStopSettle changes codegraphStopSettle, and the rows change PATH and os.Stderr.
func TestWarmCodegraphIndexRemovesTheLocksOfItsOwnBuildThatFailed(t *testing.T) {
	noStopSettle(t)
	const lock = `echo $$ > .codegraph/codegraph.lock; for l in rebuild writer; do echo "{\"pid\":$$,\"mode\":\"rebuild\"}" > .codegraph/$l.pid; done; `
	// foreign is the lock that another process takes while the build runs: "taken" by a CodeGraph that runs on; the
	// others name nobody that holds it any more by the end of the build.
	for _, tc := range []struct {
		name, end string
		stopped   bool
		foreign   string
		outcome   string
		exits     int
	}{
		{name: "it exits", end: "exit 1", outcome: "exit 1", exits: 1},
		{name: "a signal ends it", end: "kill -KILL $$", outcome: warmOutcomeKilled},
		{name: "a stop ends it", end: "touch begun; exec sleep 86400", stopped: true},
		{name: "another CodeGraph has a lock", end: "exit 1", foreign: "taken", outcome: "exit 1"},
		{name: "a lock of a process that ended", end: "exit 1", foreign: "ended", outcome: "exit 1", exits: 1},
		{name: "a lock older than the process that has its number now", end: "exit 1", foreign: "reused", outcome: "exit 1", exits: 1},
		{name: "an old lock that names no process", end: "exit 1", foreign: "empty", outcome: "exit 1", exits: 1},
		{name: "a lock from before it that has its number", end: "exit 1", foreign: "older", outcome: "exit 1", exits: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callLog := filepath.Join(t.TempDir(), "calls.log")
			dir, want := t.TempDir(), map[string]string{}
			own, body, age := lock, "", time.Duration(0)
			switch tc.foreign {
			case "taken":
				body = strconv.Itoa(aliveAs(t, "codegraph"))
			case "ended":
				body = strconv.Itoa(endedProcess(t))
			case "reused":
				body, age = strconv.Itoa(aliveAs(t, "codegraph")), time.Minute
			case "empty":
				age = codegraphEmptyLockGrace + time.Minute
			}
			if tc.foreign != "" {
				want["codegraph.lock"] = body
				own = "printf '%s' '" + body + "' > .codegraph/codegraph.lock; "
				if tc.foreign == "older" {
					own, age = "echo $$ > .codegraph/codegraph.lock; ", time.Minute
				}
				if age > 0 {
					own += "touch -d @" + strconv.FormatInt(time.Now().Add(-age).Unix(), 10) + " .codegraph/codegraph.lock; "
				}
				own += "echo progress; echo 'Could not acquire file lock'; "
			}
			fakeCodegraphBundle(t, callLog, "1.6.4", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index) `+own+tc.end+` ;;
`)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.stopped {
				go func() {
					for ctx.Err() == nil {
						if _, err := os.Stat(filepath.Join(dir, "begun")); err == nil {
							cancel()
						}
						time.Sleep(10 * time.Millisecond)
					}
				}()
			}
			captured := captureStderr(t)
			WarmCodegraphIndex(ctx, procgroup.NoReaper, dir, time.Now())
			stderr := captured()
			if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "index"}) {
				t.Fatalf("codegraph calls = %v, want one repair:\n%s", calls, stderr)
			}
			left := locksLeft(t, dir)
			if tc.foreign == "older" {
				want["codegraph.lock"] = left["codegraph.lock"]
			}
			if !maps.Equal(left, want) {
				t.Errorf("the build left the locks %v, want %v", left, want)
			}
			if rec, _ := readWarmBuildRecord(t, dir); rec.Outcome != tc.outcome || rec.Exits != tc.exits {
				t.Errorf("the record is %+v, want the outcome %q and %d failed builds", rec, tc.outcome, tc.exits)
			}
			if tc.foreign != "" && !strings.Contains(stderr, "the next warm-up builds once more): Could not acquire file lock\n") {
				t.Errorf("the log does not say why CodeGraph refused the build:\n%s", stderr)
			}
		})
	}
}

//nolint:paralleltest // noStopSettle changes codegraphStopSettle, and the rows change PATH.
func TestWarmCodegraphIndexRemovesTheLocksThatNobodyHoldsBeforeItBuilds(t *testing.T) {
	noStopSettle(t)
	for _, tc := range []struct {
		name  string
		locks func(t *testing.T, dir string)
		left  []string
	}{
		{name: "of a process that ended", locks: func(t *testing.T, dir string) { leaveLocks(t, dir, endedProcess(t), time.Minute) }},
		{name: "older than the process that has their number now", locks: func(t *testing.T, dir string) {
			leaveLocks(t, dir, aliveAs(t, "codegraph"), time.Minute)
		}},
		{name: "that name no process and are old", locks: func(t *testing.T, dir string) {
			old := time.Now().Add(-codegraphEmptyLockGrace - time.Minute)
			for _, name := range locksOfCodeGraph {
				path := filepath.Join(dir, ".codegraph", name)
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{name: "of a CodeGraph that runs", locks: func(t *testing.T, dir string) {
			leaveLocks(t, dir, aliveAs(t, "codegraph"), 0)
			if err := os.Remove(filepath.Join(dir, ".codegraph", "codegraph.lock")); err != nil {
				t.Fatal(err)
			}
		}, left: []string{"rebuild.pid", "writer.pid"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callLog := filepath.Join(t.TempDir(), "calls.log")
			fakeCodegraphBundle(t, callLog, "1.6.4", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index) [ -z "$(ls .codegraph | grep -e 'codegraph[.]lock' -e '[.]pid')" ] || { echo 'Another index rebuild is already in progress.'; exit 1; } ;;
`)
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, ".codegraph"), 0o700); err != nil {
				t.Fatal(err)
			}
			tc.locks(t, dir)

			WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
			if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "index"}) {
				t.Fatalf("codegraph calls = %v, want status and then a repair", calls)
			}
			left := slices.Sorted(maps.Keys(locksLeft(t, dir)))
			if !slices.Equal(left, tc.left) {
				t.Errorf("the warm-up left the locks %v, want %v", left, tc.left)
			}
			rec, recorded := readWarmBuildRecord(t, dir)
			switch {
			case tc.left == nil && recorded:
				t.Errorf("the repair ran beside the locks that nobody holds: its record is %+v", rec)
			case tc.left != nil && (rec.Outcome != "exit 1" || rec.Exits != 0):
				t.Errorf("the record is %+v, want a refusal by the running CodeGraph that counts as no failed build", rec)
			}
		})
	}
}

// endedProcess gives the number of a process that ran and ended.
func endedProcess(t *testing.T) int {
	t.Helper()
	process := exec.Command("/bin/true")
	if err := process.Run(); err != nil {
		t.Fatal(err)
	}
	return process.Process.Pid
}

//nolint:paralleltest // fakeCodegraphBundle changes PATH.
func TestForgetStoppedCodegraphBuildKnowsTheLocksOfTheBuildByItsRecord(t *testing.T) {
	const run = "this/tester/3"
	callLog, other := filepath.Join(t.TempDir(), "calls.log"), strconv.Itoa(aliveAs(t, "codegraph"))
	fakeCodegraphBundle(t, callLog, "1.6.4", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index) echo $$ > .codegraph/codegraph.lock; echo "{\"pid\":$$}" > .codegraph/rebuild.pid; echo '{"pid":`+other+`}' > .codegraph/writer.pid
	touch begun; exec sleep 86400 ;;
`)
	dir := t.TempDir()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		WarmCodegraphIndexUnder(ctx, procgroup.NoReaper, dir, run)
	}()
	testwait.Eventually(t, "the build to have its locks and its record to name its process", func() bool {
		_, err := os.Stat(filepath.Join(dir, "begun"))
		rec, found, _ := readWarmBuild(recordPath(dir))
		return err == nil && found && rec.PID != 0
	})

	if err := ForgetStoppedCodegraphBuild(dir, run); err != nil {
		t.Errorf("ForgetStoppedCodegraphBuild = %v", err)
	}
	if left, want := locksLeft(t, dir), map[string]string{"writer.pid": `{"pid":` + other + "}\n"}; !maps.Equal(left, want) {
		t.Errorf("the stop left the locks %v, want only the one that another process wrote during the build: %v", left, want)
	}
	for _, name := range []string{warmBuildName, warmLeaseName} {
		if _, err := os.Stat(filepath.Join(dir, ".codegraph", name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the stop left %s (%v)", name, err)
		}
	}
	stop()
	testwait.Receive(t, "the warm-up to end with its context", ended)
}

// cliLocks is a stand-in for the worker image's codegraph (packages/daemon/docker/codegraph): it runs CodeGraph's CLI as
// its child, so CodeGraph's locks name the child, and tell is what it does with the child's PID in $cli.
func cliLocks(tell, cliEnd string) string {
	return `sh -c 'echo $$ > .codegraph/codegraph.lock; for l in rebuild writer; do echo "{\"pid\":$$}" > .codegraph/$l.pid; done; ` +
		cliEnd + `' & cli=$!; ` + tell + `; wait $cli`
}

// tellChild is what the worker image's codegraph does with the PID of CodeGraph's CLI for a build of the warm-up.
const tellChild = `echo $cli > "$CODEGRAPH_BUILD_CHILD_FILE"`

// The worker image's codegraph runs CodeGraph's CLI as its child, so the warm-up finds the locks of its build by the
// PID that the image's codegraph writes to CODEGRAPH_BUILD_CHILD_FILE, and removes them after a kill. A child file
// from before the build names the CLI of another build, and no child file names no process: the empty lock of a
// CodeGraph that starts stays.
//
//nolint:paralleltest // noStopSettle changes codegraphStopSettle, and the rows change PATH.
func TestWarmCodegraphIndexRemovesTheLocksOfTheCLIThatTheImagesCodegraphRan(t *testing.T) {
	noStopSettle(t)
	old := strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)
	for _, tc := range []struct {
		name, index string
		left        int
	}{
		{"the child file names the CLI", cliLocks(tellChild, "exit 0"), 0},
		{"CONTROL: no child file", cliLocks(":", "exit 0"), len(locksOfCodeGraph)},
		{"CONTROL: a child file from before the build", cliLocks(tellChild+`; touch -d @`+old+` "$CODEGRAPH_BUILD_CHILD_FILE"`, "exit 0"), len(locksOfCodeGraph)},
		{"CONTROL: the empty lock of a CodeGraph that starts, and no child file", ": > .codegraph/codegraph.lock", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callLog := filepath.Join(t.TempDir(), "calls.log")
			fakeCodegraphBundle(t, callLog, "1.6.4", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index) `+tc.index+`; kill -KILL $$ ;;
`)
			dir := t.TempDir()
			captured := captureStderr(t)
			WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
			stderr := captured()
			if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "index"}) {
				t.Fatalf("codegraph calls = %v, want one repair:\n%s", calls, stderr)
			}
			if left := locksLeft(t, dir); len(left) != tc.left {
				t.Errorf("the build left the locks %v, want %d of them", left, tc.left)
			}
			if _, err := os.Stat(filepath.Join(dir, ".codegraph", warmChildName)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the warm-up left %s (%v)", warmChildName, err)
			}
			if rec, _ := readWarmBuildRecord(t, dir); rec.Outcome != warmOutcomeKilled {
				t.Errorf("the record is %+v, want the outcome %q:\n%s", rec, warmOutcomeKilled, stderr)
			}
		})
	}
}

// A stop of the run removes the locks of the CLI that the worker image's codegraph ran, by the PID in its child file.
//
//nolint:paralleltest // fakeCodegraphBundle changes PATH.
func TestForgetStoppedCodegraphBuildKnowsTheLocksOfTheCLIThatTheImagesCodegraphRan(t *testing.T) {
	for _, tc := range []struct {
		name, tell string
		kept       bool
	}{
		{"the child file names the CLI", tellChild, false},
		{"CONTROL: no child file", ":", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const run = "this/tester/3"
			callLog := filepath.Join(t.TempDir(), "calls.log")
			fakeCodegraphBundle(t, callLog, "1.6.4", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index) `+cliLocks(tc.tell, "touch begun; exec sleep 86400")+` ;;
`)
			dir := t.TempDir()
			child := filepath.Join(dir, ".codegraph", warmChildName)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				WarmCodegraphIndexUnder(ctx, procgroup.NoReaper, dir, run)
			}()
			testwait.Eventually(t, "the CLI to have its locks and the record to name the build's process", func() bool {
				_, begun := os.Stat(filepath.Join(dir, "begun"))
				_, told := os.Stat(child)
				rec, found, _ := readWarmBuild(recordPath(dir))
				return begun == nil && (told == nil || tc.kept) && found && rec.PID != 0
			})

			if err := ForgetStoppedCodegraphBuild(dir, run); err != nil {
				t.Errorf("ForgetStoppedCodegraphBuild = %v", err)
			}
			if left, want := locksLeft(t, dir), map[bool]int{true: len(locksOfCodeGraph)}[tc.kept]; len(left) != want {
				t.Errorf("the stop left the locks %v, want %d of them", left, want)
			}
			if _, err := os.Stat(child); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the stop left %s (%v)", warmChildName, err)
			}
			stop()
			testwait.Receive(t, "the warm-up to end with its context", ended)
		})
	}
}

func TestForgetStoppedCodegraphBuildTakesBackOnlyTheBuildOfTheRun(t *testing.T) {
	t.Parallel()
	const run = "this/tester/3"
	for _, tc := range []struct {
		name      string
		rec       *warmBuild
		garbled   bool
		dirRecord bool
		leaseOf   string
		lockAge   time.Duration
		lockOf    int
		noProcess bool
		symlink   bool
		record    bool
		locks     int
		lease     bool
		failed    bool
	}{
		{name: "its build", rec: &warmBuild{Outcome: warmOutcomeRunning, Run: run, Exits: 1}, leaseOf: run},
		{name: "a lock from before its build", rec: &warmBuild{Outcome: warmOutcomeRunning, Run: run}, leaseOf: run, lockAge: 2 * time.Hour, locks: 3},
		{name: "a lock that another process wrote during its build", rec: &warmBuild{Outcome: warmOutcomeRunning, Run: run}, leaseOf: run, lockOf: os.Getpid() + 1, locks: 3},
		{name: "its build, before its record named the process", rec: &warmBuild{Outcome: warmOutcomeRunning, Run: run}, leaseOf: run, noProcess: true, locks: 3},
		{name: "the build of another run", rec: &warmBuild{Outcome: warmOutcomeRunning, Run: "this/tester/2"}, leaseOf: "this/tester/2", record: true, locks: 3, lease: true},
		{name: "a build that names no run", rec: &warmBuild{Outcome: warmOutcomeRunning}, record: true, locks: 3, lease: true},
		{name: "its build, which the memory guard ended", rec: &warmBuild{Outcome: warmOutcomeKilled, Run: run}, record: true, locks: 3, lease: true},
		{name: "its build, behind a symlink", rec: &warmBuild{Outcome: warmOutcomeRunning, Run: run}, leaseOf: run, symlink: true, record: true, locks: 3, lease: true, failed: true},
		{name: "its warm-up, stopped before it wrote its record", leaseOf: run, locks: 3},
		{name: "the warm-up of another run, before its record", leaseOf: "this/tester/2", locks: 3, lease: true},
		{name: "the warm-up of a run whose name begins as this one's", leaseOf: run + "0", locks: 3, lease: true},
		{name: "its build, which ended with an exit just before the stop", rec: &warmBuild{Outcome: exitOutcome(1), Run: run, Exits: 1}, leaseOf: run, record: true, locks: 3},
		{name: "a record that does not parse, beside its lease", garbled: true, leaseOf: run, record: true, locks: 3},
		{name: "a record that cannot be read, beside its lease", dirRecord: true, leaseOf: run, record: true, locks: 3, lease: true, failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, ".codegraph"), 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.rec != nil {
				tc.rec.Subcommand, tc.rec.Started, tc.rec.CodeGraph, tc.rec.Cap = "init", time.Now().Add(-time.Hour), "1.6.4", 1
				if !tc.noProcess {
					tc.rec.PID = os.Getpid()
				}
				writeWarmBuildRecord(t, dir, *tc.rec)
			}
			if tc.garbled {
				if err := os.WriteFile(recordPath(dir), []byte("{\"run\":\""+run+"\"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.dirRecord {
				if err := os.Mkdir(recordPath(dir), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			leaveLocks(t, dir, cmp.Or(tc.lockOf, os.Getpid()), tc.lockAge)
			lease, token := filepath.Join(dir, ".codegraph", warmLeaseName), "token"
			if tc.leaseOf != "" {
				token = tc.leaseOf + " " + token
			}
			if err := os.WriteFile(lease, []byte(token), 0o600); err != nil {
				t.Fatal(err)
			}
			asked := dir
			if tc.symlink {
				asked = t.TempDir()
				if err := os.Symlink(filepath.Join(dir, ".codegraph"), filepath.Join(asked, ".codegraph")); err != nil {
					t.Fatal(err)
				}
			}

			if err := ForgetStoppedCodegraphBuild(asked, run); (err != nil) != tc.failed {
				t.Errorf("ForgetStoppedCodegraphBuild = %v, want an error: %v", err, tc.failed)
			}
			if _, err := os.Stat(recordPath(dir)); (err == nil) != tc.record {
				t.Errorf("the record is left: %v, want %v", err == nil, tc.record)
			}
			if left := locksLeft(t, dir); len(left) != tc.locks {
				t.Errorf("the locks %v are left, want %d", left, tc.locks)
			}
			if _, err := os.Stat(lease); (err == nil) != tc.lease {
				t.Errorf("the lease is left: %v, want %v", err == nil, tc.lease)
			}
		})
	}
	if err := ForgetStoppedCodegraphBuild(t.TempDir(), run); err != nil {
		t.Errorf("a workspace without a build: %v", err)
	}
	if (warmBuild{}).wrote(time.Now(), 0) {
		t.Error("a record that names no process takes a lock that names none for its own")
	}
}

func TestTheLeaseOfAWarmUpThatAStopKilledIsTakenBackByItsRunAlone(t *testing.T) {
	t.Parallel()
	const run, other = "this/implementer/4", "this/tester/4"
	for _, tc := range []struct {
		name, holder, asker string
		taken               bool
	}{
		{"by its own run", run, run, true},
		{"by another run", run, other, false},
		{"a shim's warm-up, by a run", "", run, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			lease := filepath.Join(dir, ".codegraph", warmLeaseName)
			if err := os.Mkdir(filepath.Dir(lease), 0o700); err != nil {
				t.Fatal(err)
			}
			release, held := acquireWarmLease(dir, lease, tc.holder)
			if !held {
				t.Fatal("the warm-up did not take the free lease")
			}
			t.Cleanup(release)

			if err := ForgetStoppedCodegraphBuild(dir, tc.asker); err != nil {
				t.Fatalf("ForgetStoppedCodegraphBuild = %v", err)
			}
			if _, err := os.Stat(lease); errors.Is(err, os.ErrNotExist) != tc.taken {
				t.Fatalf("the lease after the stop is gone: %v, want %v", errors.Is(err, os.ErrNotExist), tc.taken)
			}
			next, held := acquireWarmLease(dir, lease, other)
			if held {
				next()
			}
			if held != tc.taken {
				t.Errorf("the next warm-up holds the lease at once: %v, want %v", held, tc.taken)
			}
		})
	}
}

//nolint:paralleltest // fakeCodegraphBundle changes PATH.
func TestWarmCodegraphIndexLeavesALockThatIsNotOfTheBuildThatDied(t *testing.T) {
	// The locks are written after their holder started, as those of a CodeGraph that runs on.
	for _, tc := range []struct {
		name    string
		noLease bool
		touched time.Duration
	}{
		{"another writer took it since", false, 3 * time.Minute},
		{"no lease tells when the build died", true, 0},
		{"its holder had it when the lease was last touched", false, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callLog := filepath.Join(t.TempDir(), "calls.log")
			fakeCodegraphBundle(t, callLog, "1.6.4", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
`)
			saved := warmLeaseStale
			warmLeaseStale = time.Second
			t.Cleanup(func() { warmLeaseStale = saved })
			dir := leaveKilledBuild(t, warmBuild{Run: "this/tester/2"}, 0)
			lease, touched := filepath.Join(dir, ".codegraph", warmLeaseName), time.Now().Add(-tc.touched)
			if err := os.Chtimes(lease, touched, touched); err != nil {
				t.Fatal(err)
			}
			if tc.noLease {
				if err := os.Remove(lease); err != nil {
					t.Fatal(err)
				}
			}
			before := locksLeft(t, dir)

			WarmCodegraphIndexUnder(context.Background(), procgroup.NoReaper, dir, "this")
			if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status"}) {
				t.Errorf("codegraph calls = %v, want status alone while another CodeGraph holds the lock", calls)
			}
			if after := locksLeft(t, dir); len(before) != len(locksOfCodeGraph) || !maps.Equal(after, before) {
				t.Errorf("the locks of the other writer are %v, want them left as %v", after, before)
			}
			if rec, ok := readWarmBuildRecord(t, dir); !ok || rec.Outcome != warmOutcomeRunning {
				t.Errorf("the record is %+v (present: %v), want it left for the next warm-up", rec, ok)
			}
		})
	}
}

//nolint:paralleltest // fakeCodegraphBundle changes PATH, and captureStderr replaces os.Stderr.
func TestWarmCodegraphIndexRepairsAfterAStopThatReachedTheBuildFirst(t *testing.T) {
	callLog := filepath.Join(t.TempDir(), "calls.log")
	fakeCodegraphBundle(t, callLog, "1.6.4", recordedOutcomeStandIn("kill -TERM $$"))
	dir := t.TempDir()
	captured := captureStderr(t)
	c := clocktest.New(time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		warmCodegraphIndexOn(ctx, c, procgroup.NoReaper, true, dir, time.Now(), "", "")
	}()
	settle := c.Now().Add(codegraphStopSettle)
	testwait.Until(t, "the build to end on its SIGTERM while the warm-up's context runs", func() (struct{}, bool) {
		select {
		case <-returned:
			return struct{}{}, true
		default:
		}
		return struct{}{}, slices.Contains(c.Armed(), settle)
	})
	cancel()
	testwait.Receive(t, "the warm-up to return once its context ended", returned)
	stderr := captured()
	if rec, ok := readWarmBuildRecord(t, dir); ok {
		t.Fatalf("the warm-up left the record %+v after a stop that reached the build first, want none: an orderly stop is repaired at the next launch", rec)
	}
	if want := "ended with its process before `codegraph init` finished"; !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderr)
	}
	indexed.Delete(dir)

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "init", "status", "index"}) {
		t.Fatalf("the calls across both warm-ups = %v, want the second to repair the index the stop left", calls)
	}
}

//nolint:paralleltest // warmUpTwiceAfterADeath changes codegraphStopSettle, PATH and os.Stderr.
func TestWarmCodegraphIndexDoesNotRepairABuildASignalEnded(t *testing.T) {
	warmUpTwiceAfterADeath(t, "kill -KILL $$", warmOutcomeKilled, warmUpOnce)
}

//nolint:paralleltest // warmUpTwiceAfterADeath changes codegraphStopSettle, PATH and os.Stderr.
func TestWarmCodegraphIndexDoesNotRepairABuildThatTimedOut(t *testing.T) {
	warmUpTwiceAfterADeath(t, "exec sleep 86400", warmOutcomeTimedOut, func(dir string) {
		c := clocktest.New(time.Date(2026, 11, 24, 15, 59, 0, 0, time.UTC))
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			warmCodegraphIndexOn(context.Background(), c, procgroup.NoReaper, true, dir, time.Now(), "", "")
		}()
		testwait.Eventually(t, "the stand-in init to have begun", func() bool {
			_, err := os.Stat(filepath.Join(dir, ".codegraph", "begun"))
			return err == nil
		})
		c.AwaitArmed(t, "the build's bound", 1)
		// The stand-in writes no child file, so its bound holds the wait for the pod's build lock too.
		c.Advance(codegraphLockWait + codegraphTimeout)
		testwait.Receive(t, "the warm-up to return once the build's bound ended it", returned)
	})
}

// The warm-up's build in a pod waits first for the pod's build lock, and its codegraphTimeout runs from the moment that
// the worker image's codegraph holds the lock, which it tells by writing the PID of CodeGraph's CLI to
// CODEGRAPH_BUILD_CHILD_FILE. So a build that waited 14 minutes for another build and then ran 29 more finishes, and
// the bound ends a build 30 minutes after the lock. A child file that an earlier build left starts no bound, and a
// build that writes no child file gets the wait and codegraphTimeout in one bound from its start.
//
//nolint:paralleltest // fakeCodegraphBundle changes PATH, and captureStderr replaces os.Stderr.
func TestWarmCodegraphIndexStartsTheBuildsBoundWhenTheImagesCodegraphHoldsTheLock(t *testing.T) {
	const queued = 14 * time.Minute
	for _, tc := range []struct {
		name            string
		stale, tells    bool
		finishes        bool
		wantTimedOutFor time.Duration
	}{
		{"a build that waited for the lock and then ran 29 minutes finishes", false, true, true, 0},
		{"the bound ends the build 30 minutes after the lock", false, true, false, codegraphTimeout},
		{"a child file that an earlier build left starts no bound", true, true, false, codegraphTimeout},
		{"CONTROL: a build that writes no child file gets the wait and the bound in one", false, false, false, codegraphLockWait + codegraphTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marks := t.TempDir()
			mark := func(name string) string { return shellprefix.Literal(filepath.Join(marks, name)) }
			tell, end := ":", "exec sleep 86400"
			if tc.tells {
				tell = `echo $$ > "$CODEGRAPH_BUILD_CHILD_FILE"`
			}
			if tc.finishes {
				end = "until [ -e " + mark("finish") + " ]; do sleep 0.05; done; exit 0"
			}
			fakeCodegraphBundle(t, filepath.Join(t.TempDir(), "calls.log"), "1.6.4", `status) echo '{"initialized":false}' ;;
init|index) printf %s "$CODEGRAPH_BUILD_WAIT" > `+mark("wait")+`; until [ -e `+mark("free")+` ]; do sleep 0.05; done; `+tell+`; touch `+mark("held")+`; `+end+` ;;
`)
			t.Cleanup(func() {
				for _, name := range []string{"free", "finish"} {
					_ = os.WriteFile(filepath.Join(marks, name), nil, 0o600)
				}
			})
			dir := t.TempDir()
			if tc.stale {
				stale := filepath.Join(dir, ".codegraph", warmChildName)
				if err := os.Mkdir(filepath.Dir(stale), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(stale, []byte("1\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				// An earlier build wrote it: an hour before this one.
				earlier := time.Now().Add(-time.Hour)
				if err := os.Chtimes(stale, earlier, earlier); err != nil {
					t.Fatal(err)
				}
			}
			captured := captureStderr(t)
			start := time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC)
			c := clocktest.New(start)
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				warmCodegraphIndexOn(context.Background(), c, procgroup.NoReaper, true, dir, time.Now(), "", "")
			}()
			testwait.Eventually(t, "the stand-in build to wait for the lock", func() bool {
				_, err := os.Stat(filepath.Join(marks, "wait"))
				return err == nil
			})
			if wait, err := os.ReadFile(filepath.Join(marks, "wait")); err != nil || string(wait) != "900" {
				t.Errorf("the build got CODEGRAPH_BUILD_WAIT=%q (%v), want 900, the seconds of codegraphLockWait", wait, err)
			}
			whole := start.Add(codegraphLockWait + codegraphTimeout)
			if armed := c.AwaitArmed(t, "the build's bound and the memory watch's first poll", 2); !slices.Contains(armed, whole) {
				t.Fatalf("the fake clock holds %v, want the build's bound at %v: codegraphLockWait and codegraphTimeout from its start", armed, whole)
			}
			c.Advance(queued)
			c.AwaitArmed(t, "the memory watch's next poll, while the build waits for the lock", 2)
			if err := os.WriteFile(filepath.Join(marks, "free"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the stand-in build to hold the lock", func() bool {
				_, err := os.Stat(filepath.Join(marks, "held"))
				return err == nil
			})
			c.Advance(codegraphMemoryPoll)
			bound := c.Now().Add(codegraphTimeout)
			if tc.tells {
				if armed := c.AwaitArmed(t, "the build's codegraphTimeout from the poll that saw its child file", 3); !slices.Contains(armed, bound) {
					t.Fatalf("the fake clock holds %v, want the build's codegraphTimeout at %v, %s after the poll that saw the child file", armed, bound, codegraphTimeout)
				}
			} else if armed := c.AwaitArmed(t, "the memory watch's next poll", 2); slices.Contains(armed, bound) {
				t.Fatalf("the fake clock holds %v, with a bound at %v, for a build that wrote no child file", armed, bound)
			}
			if tc.finishes {
				c.Advance(codegraphTimeout - time.Minute)
				if err := os.WriteFile(filepath.Join(marks, "finish"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			} else if tc.tells {
				c.Advance(bound.Sub(c.Now()))
			} else {
				c.Advance(whole.Sub(c.Now()))
			}
			testwait.Receive(t, "the warm-up to return", returned)
			stderr := captured()
			timedOut := strings.Contains(stderr, " timed out after ")
			switch {
			case tc.wantTimedOutFor == 0 && timedOut:
				t.Errorf("the build timed out %s after its start and %s after it held the lock, want it built:\n%s", c.Now().Sub(start), codegraphTimeout-time.Minute, stderr)
			case tc.wantTimedOutFor == 0 && !strings.Contains(stderr, "built the index"):
				t.Errorf("stderr lacks the built index:\n%s", stderr)
			case tc.wantTimedOutFor != 0 && !strings.Contains(stderr, " timed out after "+tc.wantTimedOutFor.String()+":"):
				t.Errorf("stderr lacks a timeout after %s:\n%s", tc.wantTimedOutFor, stderr)
			}
		})
	}
}

func noStopSettle(t *testing.T) {
	t.Helper()
	saved := codegraphStopSettle
	codegraphStopSettle = 0
	t.Cleanup(func() { codegraphStopSettle = saved })
}

//nolint:paralleltest // noStopSettle changes codegraphStopSettle, and the rows change PATH and os.Stderr.
func TestWarmCodegraphIndexHoldsASecondNonZeroExit(t *testing.T) {
	noStopSettle(t)
	for _, tc := range []struct {
		name, indexEnd string
		wantCalls      []string
		wantRecord     bool
	}{
		{"a second exit holds", "exit 1", []string{"status", "init", "status", "index", "status"}, true},
		{"an exit 0 after the first removes the record", "exit 0", []string{"status", "init", "status", "index"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callLog := filepath.Join(t.TempDir(), "calls.log")
			fakeCodegraphBundle(t, callLog, "1.5.0", `status) if [ -e .codegraph/begun ]; then echo '{"initialized":true,"index":{"state":"indexing"}}'; else echo '{"initialized":false}'; fi ;;
init) mkdir -p .codegraph; : > .codegraph/begun; echo 'database is locked' >&2; exit 1 ;;
index) `+tc.indexEnd+` ;;
`)
			dir := t.TempDir()

			warmUpOnce(dir)
			rec, ok := readWarmBuildRecord(t, dir)
			if !ok || rec.Subcommand != "init" || rec.Outcome != "exit 1" || rec.Exits != 1 {
				t.Fatalf("the first warm-up left the record %+v (present: %v), want init ended \"exit 1\", the first exit in a row", rec, ok)
			}
			indexed.Delete(dir)
			warmUpOnce(dir)
			if tc.wantRecord {
				rec, ok = readWarmBuildRecord(t, dir)
				if !ok || rec.Subcommand != "index" || rec.Outcome != "exit 1" || rec.Exits != 2 {
					t.Fatalf("the second warm-up left the record %+v (present: %v), want index ended \"exit 1\", the second exit in a row", rec, ok)
				}
				indexed.Delete(dir)
				captured := captureStderr(t)
				warmUpOnce(dir)
				if stderr := captured(); !strings.Contains(stderr, "the last of 2 non-zero exits in a row") {
					t.Errorf("the third warm-up's stderr lacks the line naming the two exits:\n%s", stderr)
				}
			} else if rec, ok := readWarmBuildRecord(t, dir); ok {
				t.Fatalf("the index that exited 0 left the record %+v, want none", rec)
			}
			if calls := stubCalls(t, callLog); !slices.Equal(calls, tc.wantCalls) {
				t.Fatalf("the calls across the warm-ups = %v, want %v", calls, tc.wantCalls)
			}
		})
	}
}

//nolint:paralleltest // noStopSettle changes codegraphStopSettle, and the rows change PATH.
func TestWarmCodegraphIndexCountsExitsAnewUnderAnotherRun(t *testing.T) {
	noStopSettle(t)
	for _, tc := range []struct {
		name, version string
		cap           uint64
		newWorkspace  bool
	}{
		{"another CodeGraph version", "1.4.0", codegraphMemoryCap, false},
		{"another cap", "1.5.0", codegraphMemoryCap + 1<<20, false},
		{"a workspace created after the exit", "1.5.0", codegraphMemoryCap, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callLog := filepath.Join(t.TempDir(), "calls.log")
			fakeCodegraphBundle(t, callLog, "1.5.0", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index) exit 1 ;;
`)
			dir := t.TempDir()
			exited := time.Now().Add(-time.Hour).UTC()
			if tc.newWorkspace {
				if err := os.Mkdir(filepath.Join(dir, ".jj"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := RecordCreated(dir, exited.Add(time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			writeWarmBuildRecord(t, dir, warmBuild{Subcommand: "index", Started: exited, Outcome: "exit 1", CodeGraph: tc.version, Cap: tc.cap, Exits: 1})

			warmUpOnce(dir)
			rec, ok := readWarmBuildRecord(t, dir)
			if !ok || rec.Outcome != "exit 1" || rec.Exits != 1 || rec.CodeGraph != "1.5.0" || rec.Cap != codegraphMemoryCap {
				t.Fatalf("the warm-up left the record %+v (present: %v), want exit 1 counted as the first of this run", rec, ok)
			}
			indexed.Delete(dir)
			warmUpOnce(dir)
			if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "index", "status", "index"}) {
				t.Fatalf("the calls across both warm-ups = %v, want the second to build again after one exit of this run", calls)
			}
		})
	}
}

// The worker image's codegraph exits 75 and builds nothing when another build held the pod's build lock for all its
// wait. That is no exit of a build: the warm-up keeps the record and the repair as they were, so a later warm-up
// builds. It counts only the refusal of its own action in its own checkout, which the image's codegraph names without
// symbolic links; an exit 75 without that line is a build's own exit, and counts.
//
//nolint:paralleltest // noStopSettle changes codegraphStopSettle, and the rows change PATH and os.Stderr.
func TestWarmCodegraphIndexCountsNoExitWhenTheImagesCodegraphFindsTheLockHeld(t *testing.T) {
	noStopSettle(t)
	const lock = "/home/legion/.local/state/codegraph/build.lock"
	refusal := `echo "codegraph: waits up to 900s for the pod's build lock ` + lock + ` to index $PWD: PID 7 has run codegraph init of /elsewhere" >&2
  echo "codegraph: did not index $PWD: another build held the pod's build lock ` + lock + ` for all 900s it waited (PID 7 has run codegraph init of /elsewhere)" >&2
  exit 75`
	for _, tc := range []struct {
		name, indexEnd, wantLine string
		linked                   bool
		wantExits                int
		wantCalls                []string
	}{
		{"a refusal for the pod's build lock", refusal, "built nothing: the image's codegraph did not start `codegraph index` (exit 75; the next warm-up builds once more)",
			false, 1, []string{"status", "index", "status", "index"}},
		{"a refusal that names the checkout without the symbolic link the warm-up was given", refusal, "built nothing: the image's codegraph did not start `codegraph index` (exit 75; the next warm-up builds once more)",
			true, 1, []string{"status", "index", "status", "index"}},
		{"CONTROL: an exit 75 that names no refusal", `echo 'database is locked' >&2; exit 75`, "failed for", false, 2, []string{"status", "index", "status"}},
		{"CONTROL: an exit 75 that names the refusal of another checkout", `echo "codegraph: did not index /other/checkout: another build held the pod's build lock ` + lock + ` for all 900s it waited" >&2; exit 75`,
			"failed for", false, 2, []string{"status", "index", "status"}},
		{"CONTROL: an exit 75 that names the refusal of another action", `echo "codegraph: did not init $PWD: another build held the pod's build lock ` + lock + ` for all 900s it waited" >&2; exit 75`,
			"failed for", false, 2, []string{"status", "index", "status"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callLog := filepath.Join(t.TempDir(), "calls.log")
			fakeCodegraphBundle(t, callLog, "1.5.0", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index)
  `+tc.indexEnd+` ;;
`)
			dir := t.TempDir()
			warmed := dir
			if tc.linked {
				warmed = filepath.Join(t.TempDir(), "linked")
				if err := os.Symlink(dir, warmed); err != nil {
					t.Fatal(err)
				}
			}
			before := warmBuild{Subcommand: "index", Started: time.Now().Add(-time.Hour).UTC(), Outcome: "exit 1", CodeGraph: "1.5.0", Cap: codegraphMemoryCap, Exits: 1}
			writeWarmBuildRecord(t, dir, before)
			indexed.Delete(warmed)

			captured := captureStderr(t)
			warmUpOnce(warmed)
			if stderr := captured(); !strings.Contains(stderr, tc.wantLine) {
				t.Errorf("the warm-up's stderr lacks %q:\n%s", tc.wantLine, stderr)
			}
			rec, ok := readWarmBuildRecord(t, dir)
			if !ok || rec.Exits != tc.wantExits {
				t.Fatalf("the warm-up left the record %+v (present: %v), want %d exits in a row", rec, ok, tc.wantExits)
			}
			if tc.wantExits == before.Exits && (rec.Outcome != before.Outcome || !rec.Started.Equal(before.Started)) {
				t.Errorf("the warm-up left the record %+v, want the one before it, %+v", rec, before)
			}
			// No indexed.Delete: a refusal undoes the warm-up's repair, so the next warm-up of this process repairs.
			warmUpOnce(warmed)
			if calls := stubCalls(t, callLog); !slices.Equal(calls, tc.wantCalls) {
				t.Fatalf("the calls across both warm-ups = %v, want %v", calls, tc.wantCalls)
			}
		})
	}
}

//nolint:paralleltest // fakeCodegraphBundle changes the process PATH with t.Setenv.
func TestWarmCodegraphIndexInBackgroundRunsAHostsBuildWithoutThePodsGuard(t *testing.T) {
	scratch := t.TempDir()
	callLog, seen := filepath.Join(scratch, "calls.log"), filepath.Join(scratch, "init.env")
	fakeCodegraphBundle(t, callLog, "1.6.4", `status) echo '{"initialized":false}' ;;
init) { env; echo "PGRP=$(cut -d' ' -f5 /proc/$$/stat)"; } > '`+seen+`'; exit 1 ;;
`)
	dir := t.TempDir()
	warmOnHost := func(want int) {
		t.Helper()
		WarmCodegraphIndexInBackground(procgroup.NoReaper, dir)
		testwait.Eventually(t, "the host's warm-up to end", func() bool {
			_, busy := warming.Load(dir)
			return !busy && len(stubCalls(t, callLog)) == want
		})
	}

	warmOnHost(2)
	if rec, ok := readWarmBuildRecord(t, dir); ok {
		t.Fatalf("the host's build that exited 1 left the record %+v, want none", rec)
	}
	listing, err := os.ReadFile(seen)
	if err != nil {
		t.Fatalf("the stand-in init recorded no environment: %v", err)
	}
	vars := envlisting.Vars(string(listing))
	if got, set := vars["CODEGRAPH_PARSE_WORKERS"]; set {
		t.Errorf("the host's build ran with CODEGRAPH_PARSE_WORKERS=%q, want CodeGraph's own pool", got)
	}
	if got, want := vars["PGRP"], strconv.Itoa(syscall.Getpgrp()); got != want {
		t.Errorf("the host's build ran in process group %s, want the daemon's own, %s", got, want)
	}
	if got := vars["CODEGRAPH_NO_WAL_DEFER"]; got != "1" {
		t.Errorf("the host's build ran with CODEGRAPH_NO_WAL_DEFER=%q, want 1, which a host's warm-up keeps", got)
	}
	warmOnHost(4)
	if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "init", "status", "init"}) {
		t.Fatalf("the calls across both host warm-ups = %v, want the second to build again", calls)
	}
}

//nolint:paralleltest // each row calls fakeCodegraphBundle, which changes the process PATH.
func TestWarmCodegraphIndexWritesItsRecordBeforeTheBuild(t *testing.T) {
	t.Run("a build that exits 0", func(t *testing.T) {
		scratch := t.TempDir()
		callLog, seen := filepath.Join(scratch, "calls.log"), filepath.Join(scratch, "seen")
		fakeCodegraphBundle(t, callLog, "1.5.0", `status) echo '{"initialized":false}' ;;
init) cp .codegraph/`+warmBuildName+` '`+seen+`' ;;
`)
		dir := t.TempDir()
		before := time.Now().Add(-time.Second)

		WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
		body, err := os.ReadFile(seen)
		if err != nil {
			t.Fatalf("the build found no record when it started: %v", err)
		}
		var rec warmBuild
		if err := json.Unmarshal(body, &rec); err != nil {
			t.Fatalf("the record the build found, %q, does not parse: %v", body, err)
		}
		if rec.Subcommand != "init" || rec.Outcome != warmOutcomeRunning || rec.CodeGraph != "1.5.0" || rec.Cap != codegraphMemoryCap || rec.Started.Before(before) || rec.Started.After(time.Now()) {
			t.Errorf("the record the build found is %+v, want init %q under CodeGraph 1.5.0 at the cap %d, started during this warm-up", rec, warmOutcomeRunning, codegraphMemoryCap)
		}
		if rec, ok := readWarmBuildRecord(t, dir); ok {
			t.Errorf("a build that exited 0 left the record %+v", rec)
		}
	})
	t.Run("a build the warm-up's own stop ended", func(t *testing.T) {
		scratch := t.TempDir()
		callLog, begun := filepath.Join(scratch, "calls.log"), filepath.Join(scratch, "begun")
		fakeCodegraphBundle(t, callLog, "1.5.0", `status) echo '{"initialized":false}' ;;
init) : > '`+begun+`'; exec sleep 30 ;;
`)
		dir := t.TempDir()
		ctx, stop := context.WithCancel(context.Background())
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			WarmCodegraphIndex(ctx, procgroup.NoReaper, dir, time.Now())
		}()
		testwait.Eventually(t, "the stand-in init to have begun", func() bool {
			_, err := os.Stat(begun)
			return err == nil
		})
		if rec, ok := readWarmBuildRecord(t, dir); !ok || rec.Outcome != warmOutcomeRunning {
			t.Errorf("the record during the build is %+v (present: %v), want %q", rec, ok, warmOutcomeRunning)
		}
		stop()
		testwait.Receive(t, "the warm-up's return once its context ended", returned)
		if rec, ok := readWarmBuildRecord(t, dir); ok {
			t.Errorf("a build the warm-up's own stop ended left the record %+v; the next launch must build it again", rec)
		}
	})
}

//nolint:paralleltest // fakeCodegraphBundle changes the process PATH with t.Setenv.
func TestWarmCodegraphIndexClearsItsRecordOnACompleteIndex(t *testing.T) {
	callLog := filepath.Join(t.TempDir(), "calls.log")
	fakeCodegraphBundle(t, callLog, "1.5.0", `status) echo '{"initialized":true,"index":{"state":"complete"}}' ;;
`)
	dir := t.TempDir()
	writeWarmBuildRecord(t, dir, warmBuild{Subcommand: "init", Started: time.Now().Add(-time.Hour).UTC(), Outcome: warmOutcomeKilled, CodeGraph: "1.5.0", Cap: codegraphMemoryCap})

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status"}) {
		t.Fatalf("codegraph calls = %v, want status alone on a complete index", calls)
	}
	if rec, ok := readWarmBuildRecord(t, dir); ok {
		t.Errorf("a complete index left the record %+v", rec)
	}
}

//nolint:paralleltest // noStopSettle changes codegraphStopSettle, and the rows change PATH.
func TestWarmCodegraphIndexRetriesOnceWhenTheCodegraphPinChanged(t *testing.T) {
	noStopSettle(t)
	for _, tc := range []struct {
		name    string
		version string
		cap     uint64
	}{
		{"another CodeGraph version", "1.4.0", codegraphMemoryCap},
		{"another cap", "1.5.0", codegraphMemoryCap + 1<<20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callLog := filepath.Join(t.TempDir(), "calls.log")
			fakeCodegraphBundle(t, callLog, "1.5.0", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index) kill -KILL $$ ;;
`)
			dir := t.TempDir()
			writeWarmBuildRecord(t, dir, warmBuild{Subcommand: "init", Started: time.Now().Add(-time.Hour).UTC(), Outcome: warmOutcomeKilled, CodeGraph: tc.version, Cap: tc.cap})

			WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
			if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "index"}) {
				t.Fatalf("codegraph calls = %v, want status then index: %s allows one new attempt", calls, tc.name)
			}
			rec, ok := readWarmBuildRecord(t, dir)
			if !ok || rec.Subcommand != "index" || rec.Outcome != warmOutcomeKilled || rec.CodeGraph != "1.5.0" || rec.Cap != codegraphMemoryCap {
				t.Fatalf("the attempt left the record %+v (present: %v), want index %q under the image's CodeGraph 1.5.0 at the cap %d", rec, ok, warmOutcomeKilled, codegraphMemoryCap)
			}
			indexed.Delete(dir)

			WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
			if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "index", "status"}) {
				t.Fatalf("codegraph calls = %v, want the next warm-up to run status alone: the one new attempt died too", calls)
			}
		})
	}
}

//nolint:paralleltest // fakeCodegraphBundle changes the process PATH with t.Setenv.
func TestWarmCodegraphIndexBuildsAWorkspaceNewerThanItsRecord(t *testing.T) {
	callLog := filepath.Join(t.TempDir(), "calls.log")
	fakeCodegraphBundle(t, callLog, "1.5.0", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index) exit 0 ;;
`)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".jj"), 0o700); err != nil {
		t.Fatal(err)
	}
	died := time.Now().Add(-time.Hour).UTC()
	if err := RecordCreated(dir, died.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	writeWarmBuildRecord(t, dir, warmBuild{Subcommand: "init", Started: died, Outcome: warmOutcomeMemoryCap, CodeGraph: "1.5.0", Cap: codegraphMemoryCap})

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "index"}) {
		t.Fatalf("codegraph calls = %v, want status then index on a workspace created after its record's build", calls)
	}
	if rec, ok := readWarmBuildRecord(t, dir); ok {
		t.Errorf("the build that exited 0 left the record %+v", rec)
	}
}

//nolint:paralleltest // fakeCodegraphBundle changes PATH, and captureStderr replaces os.Stderr.
func TestWarmCodegraphIndexReadsAnUnreadableRecordAsNone(t *testing.T) {
	callLog := filepath.Join(t.TempDir(), "calls.log")
	fakeCodegraphBundle(t, callLog, "1.5.0", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index) exit 0 ;;
`)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".codegraph"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordPath(dir), []byte(`{"subcommand":"init","outc`), 0o600); err != nil {
		t.Fatal(err)
	}
	captured := captureStderr(t)

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	stderr := captured()
	if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "index"}) {
		t.Fatalf("codegraph calls = %v, want status then index: an unreadable record holds nothing", calls)
	}
	if want := "[legion] codegraph warm-up for " + dir + " reads its build record " + recordPath(dir) + " as none: "; !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks the line %q:\n%s", want, stderr)
	}
}

func TestAWarmBuildRecordHolds(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 11, 24, 15, 59, 0, 0, time.UTC)
	rec := warmBuild{Subcommand: "init", Started: started, Outcome: warmOutcomeMemoryCap, CodeGraph: "1.5.0", Cap: 2 << 30}
	for _, tc := range []struct {
		name               string
		version            string
		cap                uint64
		created            time.Time
		createdOK, holding bool
	}{
		{"the same CodeGraph and cap, the workspace created before the build: holds", "1.5.0", 2 << 30, started.Add(-time.Hour), true, true},
		{"the same CodeGraph and cap, no creation record: holds", "1.5.0", 2 << 30, time.Time{}, false, true},
		{"another CodeGraph: one new attempt", "1.6.0", 2 << 30, started.Add(-time.Hour), true, false},
		{"a CodeGraph that could not be read: one new attempt", "", 2 << 30, started.Add(-time.Hour), true, false},
		{"another cap: one new attempt", "1.5.0", 3 << 30, started.Add(-time.Hour), true, false},
		{"a workspace created after the build started: a new workspace", "1.5.0", 2 << 30, started.Add(time.Second), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := rec.holds(tc.version, tc.cap, tc.created, tc.createdOK, ""); got != tc.holding {
				t.Fatalf("holds(%q, %d, %s, %v) = %v, want %v", tc.version, tc.cap, tc.created, tc.createdOK, got, tc.holding)
			}
		})
	}
}

//nolint:paralleltest // fakeCodegraphBundle changes the process PATH with t.Setenv. warmAsItsOwnProcess is one build as `legion worker-shim host warm-codegraph-run` runs it: a process whose indexed holds nothing.
func TestWarmCodegraphIndexNowRepairsOnceForEachDaemon(t *testing.T) {
	warmAsItsOwnProcess := func(dir, repairer string) {
		indexed.Delete(dir)
		WarmCodegraphIndexNow(context.Background(), procgroup.NoReaper, dir, repairer)
	}
	markers := func(t *testing.T, dir string) []string {
		t.Helper()
		entries, err := os.ReadDir(filepath.Join(dir, ".codegraph"))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), repairMarkerPrefix) {
				names = append(names, entry.Name())
			}
		}
		return names
	}

	t.Run("an index left partial", func(t *testing.T) {
		callLog := filepath.Join(t.TempDir(), "calls.log")
		fakeCodegraphBundle(t, callLog, "1.5.0", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index) exit 0 ;;
`)
		dir := t.TempDir()

		warmAsItsOwnProcess(dir, "DAEMONA")
		warmAsItsOwnProcess(dir, "DAEMONA")
		if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "index", "status"}) {
			t.Fatalf("codegraph calls = %v, want one repair for the daemon and status alone at its second warm-up", calls)
		}
		if got := markers(t, dir); !slices.Equal(got, []string{repairMarkerPrefix + "DAEMONA"}) {
			t.Errorf("the markers under .codegraph are %q, want the one of the daemon that repaired", got)
		}

		warmAsItsOwnProcess(dir, "DAEMONB")
		if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "index", "status", "status", "index"}) {
			t.Fatalf("codegraph calls = %v, want one repair for a daemon started again", calls)
		}
	})

	t.Run("a workspace never initialized", func(t *testing.T) {
		callLog := filepath.Join(t.TempDir(), "calls.log")
		fakeCodegraphBundle(t, callLog, "1.5.0", `status) echo '{"initialized":false}' ;;
init) exit 0 ;;
`)
		dir := t.TempDir()

		warmAsItsOwnProcess(dir, "DAEMONA")
		warmAsItsOwnProcess(dir, "DAEMONA")
		if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status", "init", "status", "init"}) {
			t.Fatalf("codegraph calls = %v, want an init at each warm-up: no repair is spent on one", calls)
		}
		if got := markers(t, dir); len(got) != 0 {
			t.Errorf("the markers under .codegraph are %q, want none after an init", got)
		}
	})
}
