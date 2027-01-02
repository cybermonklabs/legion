package workspace

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/envlisting"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestWarmCodegraphRetirementReportsMissingConfiguration(t *testing.T) {
	for _, missing := range []string{"CODEGRAPH_SHARED_CONFIG", "CODEGRAPH_BASES_BUCKETS"} {
		t.Run(missing, func(t *testing.T) {
			dir := t.TempDir()
			calls := filepath.Join(dir, "calls")
			fakeCodegraphBundle(t, calls, "", `status) printf '%s\n' '{"initialized":false}' ;; init) : ;;`)
			t.Setenv("CODEGRAPH_SHARED_CONFIG", filepath.Join(dir, "shared.json"))
			t.Setenv("CODEGRAPH_BASES_BUCKETS", "region=example")
			t.Setenv(missing, "")
			retired := filepath.Join(dir, "retired")
			base := filepath.Join(strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0], "codegraph-bases")
			if err := os.WriteFile(base, []byte("#!/bin/sh\n: > "+strconv.Quote(retired)+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(base, "retire-index").CombinedOutput(); err != nil {
				t.Fatalf("recorder control: %v: %s", err, out)
			}
			if err := os.Remove(retired); err != nil {
				t.Fatalf("recorder control wrote nothing: %v", err)
			}
			t.Log("recorder observed the control retirement invocation")
			captured := captureStderr(t)
			WarmCodegraphIndexNow(t.Context(), procgroup.NoReaper, dir, "")
			if log := captured(); !strings.Contains(log, "retirement") || !strings.Contains(log, missing) {
				t.Errorf("missing %s produced no retirement diagnostic: %s", missing, log)
			}
			if _, err := os.Stat(retired); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("retirement was attempted without %s: marker stat: %v", missing, err)
			}
		})
	}
}

func TestCodegraphCollectorRetriesOnHalfHourCadence(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "codegraph-bases")
	script := `#!/bin/sh
set -eu
[ "$2" = --store ] && [ "$3" = "$PWD" ]
printf '%s\n' "$1" >> commands
`
	if err := os.WriteFile(tool, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	readCalls := func() []string {
		return stubCalls(t, filepath.Join(dir, "commands"))
	}
	control := exec.Command(tool, "gc", "--store", dir)
	control.Dir = dir
	if out, err := control.CombinedOutput(); err != nil || !slices.Equal(readCalls(), []string{"gc"}) {
		t.Fatalf("collector command recorder failed its positive control: %v: %s", err, out)
	}
	t.Log("collector recorder observed its control gc")
	if err := os.Remove(filepath.Join(dir, "commands")); err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Unix(0, 0))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		collectCodegraphBasesOn(ctx, fake, procgroup.NoReaper, tool, dir, dir)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "collector stops when its role ends", done)
	}()
	awaitCodegraphCollection(t, dir, fake.Now())
	fake.AwaitArmedAt(t, "next collection after startup", fake.Now().Add(30*time.Minute))
	fake.Advance(29 * time.Minute)
	if got := readCalls(); !slices.Equal(got, []string{"marks", "gc"}) {
		t.Fatalf("ran another collection before 30 minutes: %q", got)
	}
	fake.Advance(time.Minute)
	awaitCodegraphCollection(t, dir, fake.Now())
	if got := readCalls(); !slices.Equal(got, []string{"marks", "gc", "marks", "gc"}) {
		t.Fatalf("first tick calls = %q", got)
	}
	fake.AwaitArmedAt(t, "second tick", fake.Now().Add(30*time.Minute))
	fake.Advance(30 * time.Minute)
	awaitCodegraphCollection(t, dir, fake.Now())
	if got := readCalls(); !slices.Equal(got, []string{"marks", "gc", "marks", "gc", "marks", "gc"}) {
		t.Fatalf("second tick calls = %q", got)
	}
}

func TestCodegraphCollectorRetiresLastWaveWithinOneHourOfReaderClose(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "codegraph-bases")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(dir, "legacy.db")
	if err := os.WriteFile(legacy, []byte("legacy"), 0600); err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Unix(0, 0))
	type outcome struct {
		closed, deleted time.Time
		err             error
	}
	results := make(chan outcome, 2)
	var closed time.Time
	passes := 0
	start := func(cmd *exec.Cmd) (func(), error) {
		done, err := procgroup.NoReaper(cmd)
		if err != nil {
			return nil, err
		}
		return func() {
			done()
			timers := fake.Armed()
			soon := fake.Now().Add(time.Second)
			command := slices.IndexFunc(timers, func(at time.Time) bool { return at.After(soon) })
			if command < 0 {
				results <- outcome{err: fmt.Errorf("no command deadline armed for %s", cmd.Args[1])}
				return
			}
			deadline := timers[command]
			if cmd.Args[1] == "marks" {
				if completes := fake.Now().Add(4*time.Minute + 59*time.Second); completes.Before(deadline) {
					deadline = completes
				}
				fake.Set(deadline)
				return
			}
			passes++
			if passes > 2 {
				return
			}
			if passes == 1 {
				closed = fake.Now().Add(time.Nanosecond)
			}
			for wave := 1; wave <= 5; wave++ {
				end := fake.Now().Add(5*time.Minute + 30*time.Second)
				if !end.Before(deadline) {
					fake.Set(deadline)
					results <- outcome{err: fmt.Errorf("collection deadline interrupted verifier wave %d", wave)}
					return
				}
				fake.Set(end)
			}
			result := outcome{closed: closed, deleted: fake.Now()}
			if passes == 2 {
				result.err = os.Remove(legacy)
			}
			results <- result
		}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		collectCodegraphBasesOn(ctx, fake, start, tool, dir, dir)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "collector stops after the deadline control", done)
	}()
	if first := testwait.Receive(t, "complete the first five verifier waves", results); first.err != nil {
		t.Fatal(first.err)
	} else if elapsed := first.deleted.Sub(time.Unix(0, 0)); elapsed > 27*time.Minute+42*time.Second {
		t.Fatalf("marks and five verifier waves took %v, limit 27m42s", elapsed)
	}
	awaitCodegraphCollection(t, dir, time.Unix(0, 0))
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("busy first pass changed the fixture: %v", err)
	}
	testwait.Eventually(t, "next pass timer", func() bool { return len(fake.Armed()) == 1 })
	fake.Set(fake.Armed()[0])
	got := testwait.Receive(t, "last verifier group retires the released fixture", results)
	if elapsed := got.deleted.Sub(got.closed); got.err != nil || got.closed.IsZero() || elapsed < 0 || elapsed > time.Hour {
		t.Fatalf("last-wave retirement took %v after the reader closed, limit 1h: %v", elapsed, got.err)
	}
}

func awaitCodegraphCollection(t *testing.T, store string, started time.Time) {
	t.Helper()
	testwait.Eventually(t, "record the completed collection", func() bool {
		paths, err := filepath.Glob(filepath.Join(store, "legion-collection-*.lock"))
		if err != nil || len(paths) != 1 {
			return false
		}
		stamp, err := os.ReadFile(paths[0])
		return err == nil && len(stamp) == 8 && int64(binary.LittleEndian.Uint64(stamp)) == started.UnixNano()
	})
}

func TestCodegraphCollectorCatchesUpAcrossRoleRestarts(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "codegraph-bases")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" >> commands\n"), 0700); err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Unix(0, 0))
	restart := func(lifetime time.Duration) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			collectCodegraphBasesOn(ctx, fake, procgroup.NoReaper, tool, dir, dir)
		}()
		defer func() {
			cancel()
			testwait.Receive(t, "collector stops during role replacement", done)
		}()
		started := time.Unix(0, 0)
		awaitCodegraphCollection(t, dir, started)
		fake.AwaitArmedAt(t, "collector ready for the original half-hour tick", started.Add(30*time.Minute))
		fake.Advance(lifetime)
	}
	restart(10 * time.Minute)
	restart(10 * time.Minute)
	if got := stubCalls(t, filepath.Join(dir, "commands")); !slices.Equal(got, []string{"marks", "gc"}) {
		t.Fatalf("two short-lived roles ran %q, want one startup collection", got)
	}
}

func TestCodegraphCollectorDoesNotRepeatATickOnRestart(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "codegraph-bases")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" >> commands\n"), 0700); err != nil {
		t.Fatal(err)
	}
	calls := func() []string { return stubCalls(t, filepath.Join(dir, "commands")) }
	fake := clocktest.New(time.Unix(0, 0))
	first, stopFirst := context.WithCancel(t.Context())
	defer stopFirst()
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		collectCodegraphBasesOn(first, fake, procgroup.NoReaper, tool, dir, dir)
	}()
	awaitCodegraphCollection(t, dir, fake.Now())
	fake.AwaitArmedAt(t, "collector ready for first tick", fake.Now().Add(30*time.Minute))
	fake.Advance(30 * time.Minute)
	awaitCodegraphCollection(t, dir, fake.Now())
	stopFirst()
	testwait.Receive(t, "first collector stops", firstDone)
	second, stopSecond := context.WithCancel(t.Context())
	defer stopSecond()
	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		collectCodegraphBasesOn(second, fake, procgroup.NoReaper, tool, dir, dir)
	}()
	fake.AwaitArmedAt(t, "replacement collector ready for the next tick", fake.Now().Add(30*time.Minute))
	stopSecond()
	testwait.Receive(t, "replacement collector stops", secondDone)
	if got := calls(); !slices.Equal(got, []string{"marks", "gc", "marks", "gc"}) {
		t.Fatalf("replacement role repeated a completed collection: %q", got)
	}
}

func TestWarmCodegraphPreparesListedCheckoutBeforeRetirement(t *testing.T) {
	t.Run("standalone", func(t *testing.T) { testWarmCodegraphPreparesListedCheckout(t, false) })
	t.Run("supervised", func(t *testing.T) { testWarmCodegraphPreparesListedCheckout(t, true) })
}

func testWarmCodegraphPreparesListedCheckout(t *testing.T, supervised bool) {
	t.Helper()
	dir := t.TempDir()
	callLog := filepath.Join(dir, "calls")
	config := filepath.Join(dir, "shared.json")
	t.Setenv(CodegraphSharedConfigVariable, config)
	t.Setenv(CodegraphBasesBucketsVariable, "us-west1=example-west,us-central1=example-central")
	t.Setenv("CODEGRAPH_R8_TEST_SETTING", "forwarded")
	t.Setenv("CODEGRAPH_NO_WAL_DEFER", "0")
	t.Setenv("CODEGRAPH_PARSE_WORKERS", "2")
	t.Setenv("CODEGRAPH_R8_TEST_RETIREMENT_SUPERVISED", strconv.FormatBool(supervised))
	fakeCodegraphBundle(t, callLog, "", `
status) printf '%s\n' '{"initialized":false,"mode":"shared","state":"base-missing"}' ;;
init)
  [ "$2" = --base ] && [ "$3" = 12345678-abcd-4321-abcd-1234567890ab ] &&
    [ "$CODEGRAPH_R8_TEST_SETTING" = forwarded ] &&
    [ "$CODEGRAPH_NO_WAL_DEFER" = 0 ] && [ "$CODEGRAPH_PARSE_WORKERS" = 2 ] &&
    [ -s .codegraph/legion-warm.lock ] &&
    touch build-complete
  ;;
`)
	bin := strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0]
	script := `#!/bin/sh
set -eu
if [ "$1" = gc ]; then
  [ "$2" = --store ] && [ "$3" = "$PWD" ]
else
  [ "$2" = --checkout ] && [ "$3" = "$PWD" ] && [ "$4" = --store ] && [ "$5" = "$PWD" ]
fi
[ "$CODEGRAPH_SHARED_CONFIG" = "$PWD/shared.json" ] && [ -n "$CODEGRAPH_BASES_BUCKETS" ]
[ -s .codegraph/legion-warm.lock ]
printf '%s\n' "$1" >> calls
case "$1" in
  prepare)
    if [ "$CODEGRAPH_R8_TEST_RETIREMENT_SUPERVISED" = true ]; then
      [ "$#" = 6 ]
      [ "$6" = --skip-gc ]
    else
      [ "$#" = 5 ]
    fi
    printf '%s\n' '{"generation":"12345678-abcd-4321-abcd-1234567890ab"}'
    ;;
  gc) [ -f build-complete ] ;;
  retire-index)
    [ -f build-complete ]
    if [ "$CODEGRAPH_R8_TEST_RETIREMENT_SUPERVISED" = true ]; then
      [ "$6" = --enqueue-only ]
    else
      [ "$#" = 5 ]
    fi
    touch retired
    ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "codegraph-bases"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	warmCodegraphIndexWithRetirementOwner(t.Context(), clocktest.New(time.Now()), procgroup.NoReaper, true, dir, time.Now(), "", supervised)
	wantCalls := []string{"prepare", "status", "init", "gc", "retire-index"}
	if supervised {
		wantCalls = []string{"prepare", "status", "init", "retire-index"}
	}
	if got := stubCalls(t, callLog); !slices.Equal(got, wantCalls) {
		t.Fatalf("listed warm-up calls = %q, want %q", got, wantCalls)
	}
	if _, err := os.Stat(filepath.Join(dir, "retired")); err != nil {
		t.Fatalf("listed warm-up did not record retirement after a completed shared init: %v", err)
	}
}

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
		warmCodegraphIndexOn(context.Background(), c, procgroup.NoReaper, true, dir, time.Now(), "")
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
func TestWarmCodegraphIndexDoesNotRepairABuildThatDiedUnseen(t *testing.T) {
	callLog := filepath.Join(t.TempDir(), "calls.log")
	fakeCodegraphBundle(t, callLog, "1.5.0", `status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
index) exit 0 ;;
`)
	dir := t.TempDir()
	started := time.Date(2026, 11, 24, 15, 59, 0, 0, time.UTC)
	died := warmBuild{Subcommand: "init", Started: started, Outcome: warmOutcomeRunning, CodeGraph: "1.5.0", Cap: codegraphMemoryCap}
	writeWarmBuildRecord(t, dir, died)
	captured := captureStderr(t)

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	stderr := captured()
	if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status"}) {
		t.Fatalf("codegraph calls = %v, want status alone on a workspace whose last build died unseen", calls)
	}
	want := regexp.MustCompile(`(?m)^\[legion\] codegraph warm-up for ` + regexp.QuoteMeta(dir) + ` skipped: its last build, codegraph init started 2026-11-24T15:59:00Z, ended "running", .*died unseen.*$`)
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
		warmCodegraphIndexOn(ctx, c, procgroup.NoReaper, true, dir, time.Now(), "")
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
			warmCodegraphIndexOn(context.Background(), c, procgroup.NoReaper, true, dir, time.Now(), "")
		}()
		testwait.Eventually(t, "the stand-in init to have begun", func() bool {
			_, err := os.Stat(filepath.Join(dir, ".codegraph", "begun"))
			return err == nil
		})
		c.AwaitArmed(t, "the build's bound", 1)
		c.Advance(codegraphTimeout)
		testwait.Receive(t, "the warm-up to return once the build's bound ended it", returned)
	})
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
			if got := rec.holds(tc.version, tc.cap, tc.created, tc.createdOK); got != tc.holding {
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
