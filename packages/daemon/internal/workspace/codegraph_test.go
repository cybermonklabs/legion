package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/envlisting"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func stubCodegraph(t *testing.T, callLog string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$*" >> ` + shellprefix.Literal(callLog) + `
env >"$(mktemp ` + shellprefix.Literal(callLog+".env.XXXXXX") + `)"
marker=".codegraph/.codegraph-initialized"
case "$1" in
status)
  if [ -f "$marker" ]; then
    echo '{"initialized":true,"index":{"state":"complete"}}'
  else
    echo '{"initialized":false}'
  fi
  ;;
init)
  mkdir -p .codegraph
  touch "$marker"
  ;;
esac
`
	path := filepath.Join(dir, "codegraph")
	if err := execfile.Write(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func codegraphEnvironments(t *testing.T, callLog string) []map[string]string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(callLog))
	if err != nil {
		t.Fatal(err)
	}
	prefix := filepath.Base(callLog) + ".env."
	var envs []map[string]string
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		listing, err := os.ReadFile(filepath.Join(filepath.Dir(callLog), entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		envs = append(envs, envlisting.Vars(string(listing)))
	}
	return envs
}

//nolint:paralleltest // stubCodegraph changes the process PATH with t.Setenv.
func TestWarmCodegraphIndexBuildsAnIndexWhenTheCliIsOnPath(t *testing.T) {
	callLog := filepath.Join(t.TempDir(), "calls.log")
	stubCodegraph(t, callLog)
	dir := t.TempDir()

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	if _, err := os.Stat(filepath.Join(dir, ".codegraph", ".codegraph-initialized")); err != nil {
		t.Fatalf("workspace left uninitialized after warming: %v", err)
	}
	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read codegraph call log: %v", err)
	}
	if !strings.Contains(string(calls), "status --json") || !strings.Contains(string(calls), "init") {
		t.Fatalf("codegraph calls = %q, want both status --json and init", calls)
	}

	before := len(strings.Split(strings.TrimSpace(string(calls)), "\n"))
	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	calls, err = os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read codegraph call log after the second warm-up: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if len(lines) != before+1 || lines[len(lines)-1] != "status --json" {
		t.Fatalf("codegraph calls after a second warm-up = %v, want exactly one more status --json call", lines)
	}
}

func TestWarmCodegraphIndexInBackgroundNeverWaitsAndBuildsOncePerWorkspace(t *testing.T) {
	scratch := t.TempDir()
	callLog := filepath.Join(scratch, "calls.log")
	hold := newPipeLifeline(t)
	start := withLifeline(hold, procgroup.NoReaper)
	bin := filepath.Join(scratch, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
echo "$1" >> ` + shellprefix.Literal(callLog) + `
case "$1" in
status) echo '{"initialized":false}' ;;
init) read -r hold <&3; exit 0 ;;
esac
`
	if err := execfile.Write(filepath.Join(bin, "codegraph"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := t.TempDir()

	testwait.Receive(t, "WarmCodegraphIndexInBackground to return while codegraph init still runs", inFlight(func() struct{} {
		WarmCodegraphIndexInBackground(start, dir)
		return struct{}{}
	}))
	waitFor(t, func() bool {
		calls, _ := os.ReadFile(callLog)
		return strings.Contains(string(calls), "init")
	}, "codegraph init to start")
	WarmCodegraphIndexInBackground(start, dir)
	if err := hold.write.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		_, busy := warming.Load(dir)
		return !busy
	}, "the background warm-up to finish")
	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(calls), "init"); got != 1 {
		t.Fatalf("codegraph init ran %d times for one workspace, want 1; calls: %q", got, calls)
	}
}

func waitFor(t *testing.T, done func() bool, what string) {
	t.Helper()
	testwait.Eventually(t, what, done)
}

func TestWarmCodegraphIndexGivesCodegraphNoSecretLikeVariable(t *testing.T) {
	logDir := filepath.Join(t.TempDir(), "tmp-glob[x")
	if err := os.Mkdir(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	callLog := filepath.Join(logDir, "calls.log")
	stubCodegraph(t, callLog)
	token, grant := envlisting.Unique("ghs_"), envlisting.Unique("grant-")
	t.Setenv("GH_TOKEN", token)
	t.Setenv("LEGION_GRANT", grant)
	dir := t.TempDir()

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read codegraph call log: %v", err)
	}
	if len(calls) == 0 {
		t.Fatal("codegraph was never invoked")
	}
	for _, planted := range []string{token, grant} {
		if strings.Contains(string(calls), planted) {
			t.Fatalf("codegraph's argv carried a secret: %q", calls)
		}
	}
	envs := codegraphEnvironments(t, callLog)
	if len(envs) != len(strings.Split(strings.TrimSpace(string(calls)), "\n")) {
		t.Fatalf("%d environments recorded for the calls %q", len(envs), calls)
	}
	for _, vars := range envs {
		for _, name := range []string{"GH_TOKEN", "LEGION_GRANT"} {
			if _, set := vars[name]; set {
				t.Fatalf("codegraph's environment carried %s: %v", name, vars)
			}
		}
		if name, leaked := envlisting.Carrying(vars, token, grant); leaked {
			t.Fatalf("codegraph's environment carried a secret in %s: %v", name, vars)
		}
		if vars["DO_NOT_TRACK"] != "1" {
			t.Fatalf("codegraph's environment did not carry DO_NOT_TRACK=1: %v", vars)
		}
	}
}

func TestWarmCodegraphIndexRepairsAPartialIndex(t *testing.T) {
	callLog := filepath.Join(t.TempDir(), "calls.log")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".codegraph"), 0o700); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$1" >> ` + shellprefix.Literal(callLog) + `
case "$1" in
status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
esac
`
	if err := execfile.Write(filepath.Join(binDir, "codegraph"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read codegraph call log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if !slices.Equal(lines, []string{"status", "index"}) {
		t.Fatalf("codegraph calls = %v, want exactly status then index (never init)", lines)
	}
}

func TestWarmCodegraphIndexInitializesAnUntrackedCodegraphDirectory(t *testing.T) {
	callLog := filepath.Join(t.TempDir(), "calls.log")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".codegraph"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".codegraph", ".gitignore"), []byte("*\n!.gitignore\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$1" >> ` + shellprefix.Literal(callLog) + `
case "$1" in
status) echo '{"initialized":false}' ;;
index) echo 'CodeGraph not initialized' >&2; exit 1 ;;
esac
`
	if err := execfile.Write(filepath.Join(binDir, "codegraph"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read codegraph call log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if !slices.Equal(lines, []string{"status", "init"}) {
		t.Fatalf("codegraph calls = %v, want exactly status then init (never index, which refuses on an untracked directory)", lines)
	}
}

func TestWarmCodegraphIndexInitializesAnUntrackedCodegraphDirectoryAgainstTheRealCli(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("codegraph"); err != nil {
		t.Skip("the machine lacks the codegraph CLI: codegraph is not on PATH")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".codegraph"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".codegraph", ".gitignore"), []byte("*\n!.gitignore\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.js"), []byte("console.log(1);\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())

	codegraphPath, err := exec.LookPath("codegraph")
	if err != nil {
		t.Fatal(err)
	}
	status, err := runCodegraph(context.Background(), clock.Real(), procgroup.NoReaper, true, codegraphPath, dir, nil, "status", "--json")
	if err != nil {
		t.Fatal(err)
	}
	initialized, current := codegraphStatus(status.stdout)
	if !initialized || !current {
		t.Fatalf("status after warming = %q, want initialized and current", status.stdout)
	}
}

func TestWarmCodegraphIndexSkipsRepairWhileABuildIsLive(t *testing.T) {
	callLog := filepath.Join(t.TempDir(), "calls.log")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".codegraph"), 0o700); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$1" >> ` + shellprefix.Literal(callLog) + `
case "$1" in
status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
esac
`
	if err := execfile.Write(filepath.Join(binDir, "codegraph"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	builderScript := filepath.Join(binDir, "codegraph-builder")
	if err := execfile.Write(builderScript, []byte("#!/bin/bash\nexec -a codegraph sleep 86400\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	builder := exec.Command(builderScript)
	if err := builder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = builder.Process.Kill() })
	waitFor(t, func() bool {
		cmdline, _ := os.ReadFile("/proc/" + strconv.Itoa(builder.Process.Pid) + "/cmdline")
		argv0, _, _ := strings.Cut(string(cmdline), "\x00")
		return argv0 == "codegraph"
	}, "the stand-in builder to exec as codegraph")
	lock := filepath.Join(dir, ".codegraph", "codegraph.lock")
	if err := os.WriteFile(lock, []byte(strconv.Itoa(builder.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read codegraph call log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if !slices.Equal(lines, []string{"status"}) {
		t.Fatalf("codegraph calls = %v, want exactly status alone (no index or init while the lock names a live process)", lines)
	}
}

func TestWarmCodegraphIndexJudgesAnEmptyLockByItsAge(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		want []string
	}{
		{"fresh empty lock: a build about to write its PID holds it, no repair", 0, []string{"status"}},
		{"empty lock older than the grace: a dead builder's, repaired", codegraphEmptyLockGrace + time.Minute, []string{"status", "index"}},
		{"empty lock dated past the grace in the future: stale, repaired", -codegraphEmptyLockGrace - time.Minute, []string{"status", "index"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callLog := filepath.Join(t.TempDir(), "calls.log")
			dir := t.TempDir()
			lock := filepath.Join(dir, ".codegraph", "codegraph.lock")
			if err := os.Mkdir(filepath.Dir(lock), 0o700); err != nil {
				t.Fatal(err)
			}
			takeLock := ""
			if tc.age == 0 {
				takeLock = " : > .codegraph/codegraph.lock;"
			} else {
				if err := os.WriteFile(lock, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				mtime := time.Now().Add(-tc.age)
				if err := os.Chtimes(lock, mtime, mtime); err != nil {
					t.Fatal(err)
				}
			}
			binDir := t.TempDir()
			script := `#!/bin/sh
printf '%s\n' "$1" >> ` + shellprefix.Literal(callLog) + `
case "$1" in
status)` + takeLock + ` echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
esac
`
			if err := execfile.Write(filepath.Join(binDir, "codegraph"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

			WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
			calls, err := os.ReadFile(callLog)
			if err != nil {
				t.Fatalf("read codegraph call log: %v", err)
			}
			if lines := strings.Split(strings.TrimSpace(string(calls)), "\n"); !slices.Equal(lines, tc.want) {
				t.Fatalf("codegraph calls = %v, want %v", lines, tc.want)
			}
		})
	}
}

func TestWarmCodegraphIndexRepairsOncePerWorkspace(t *testing.T) {
	callLog := filepath.Join(t.TempDir(), "calls.log")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".codegraph"), 0o700); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$1" >> ` + shellprefix.Literal(callLog) + `
case "$1" in
status) echo '{"initialized":true,"index":{"state":"indexing"}}' ;;
esac
`
	if err := execfile.Write(filepath.Join(binDir, "codegraph"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read codegraph call log: %v", err)
	}
	if got := strings.Count(string(calls), "index"); got != 1 {
		t.Fatalf("codegraph index ran %d times across two warm-ups of the same workspace, want 1; calls: %q", got, calls)
	}
}

func stubCalls(t *testing.T, callLog string) []string {
	t.Helper()
	calls, err := os.ReadFile(callLog)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read codegraph call log: %v", err)
	}
	var argv []string
	for line := range strings.Lines(strings.TrimSpace(string(calls))) {
		argv = append(argv, strings.TrimSuffix(line, "\n"))
	}
	return argv
}

//nolint:paralleltest // stubCodegraph changes the process PATH with t.Setenv.
func TestWarmCodegraphIndexHoldsACrossProcessLease(t *testing.T) {
	leaseOf := func(t *testing.T, dir string, age time.Duration) string {
		t.Helper()
		lease := filepath.Join(dir, ".codegraph", warmLeaseName)
		if err := os.Mkdir(filepath.Dir(lease), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lease, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		mtime := time.Now().Add(-age)
		if err := os.Chtimes(lease, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return lease
	}
	leaseFiles := func(t *testing.T, dir string) []string {
		t.Helper()
		entries, err := os.ReadDir(filepath.Join(dir, ".codegraph"))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), warmLeaseName) {
				names = append(names, entry.Name())
			}
		}
		return names
	}

	t.Run("a lease whose holder lives skips the warm-up", func(t *testing.T) {
		callLog := filepath.Join(t.TempDir(), "calls.log")
		stubCodegraph(t, callLog)
		dir := t.TempDir()
		lease := leaseOf(t, dir, 0)
		t.Cleanup(holdWarmLease(lease, "", 100*time.Millisecond))

		WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
		if calls := stubCalls(t, callLog); calls != nil {
			t.Fatalf("codegraph calls = %v, want none while another process holds the lease", calls)
		}
		if _, err := os.Stat(lease); err != nil {
			t.Fatalf("the holder's lease: %v, want it left in place", err)
		}
	})
	t.Run("a lease that nobody touches is waited out, and the build runs", func(t *testing.T) {
		callLog := filepath.Join(t.TempDir(), "calls.log")
		stubCodegraph(t, callLog)
		dir := t.TempDir()
		leaseOf(t, dir, warmLeaseStale-2*time.Second)

		WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
		if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status --json", "init"}) {
			t.Fatalf("codegraph calls = %v, want status --json then init once the lease of a dead build is stale", calls)
		}
	})
	t.Run("a stop ends the wait for a lease that nobody touches", func(t *testing.T) {
		callLog := filepath.Join(t.TempDir(), "calls.log")
		stubCodegraph(t, callLog)
		dir := t.TempDir()
		leaseOf(t, dir, 0)
		ctx, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer stop()
		before := time.Now()

		WarmCodegraphIndex(ctx, procgroup.NoReaper, dir, time.Now())
		if took := time.Since(before); took > 10*time.Second {
			t.Errorf("the warm-up went on for %s after its stop", took)
		}
		if calls := stubCalls(t, callLog); calls != nil {
			t.Errorf("codegraph calls = %v, want none", calls)
		}
	})
	t.Run("a stale lease is taken over and the build runs", func(t *testing.T) {
		callLog := filepath.Join(t.TempDir(), "calls.log")
		stubCodegraph(t, callLog)
		dir := t.TempDir()
		leaseOf(t, dir, warmLeaseStale+time.Minute)

		WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
		if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status --json", "init"}) {
			t.Fatalf("codegraph calls = %v, want status --json then init behind the taken-over lease", calls)
		}
		if left := leaseFiles(t, dir); left != nil {
			t.Fatalf(".codegraph/ holds %v after the warm-up, want neither the lease nor the takeover marker", left)
		}
	})
	t.Run("the lease is released after a run", func(t *testing.T) {
		callLog := filepath.Join(t.TempDir(), "calls.log")
		stubCodegraph(t, callLog)
		dir := t.TempDir()

		WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
		if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status --json", "init"}) {
			t.Fatalf("codegraph calls = %v, want status --json then init", calls)
		}
		if left := leaseFiles(t, dir); left != nil {
			t.Fatalf(".codegraph/ holds %v after the warm-up, want the lease released", left)
		}
	})
}

//nolint:paralleltest // replaces the package's warmLeaseStep hook.
func TestTwoContendersThatJudgedOneLeaseStaleCannotBothHoldIt(t *testing.T) {
	staleLease := func(t *testing.T) (dir, lease string) {
		t.Helper()
		dir = t.TempDir()
		lease = filepath.Join(dir, ".codegraph", warmLeaseName)
		if err := os.Mkdir(filepath.Dir(lease), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lease, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		mtime := time.Now().Add(-warmLeaseStale - time.Minute)
		if err := os.Chtimes(lease, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return dir, lease
	}
	at := func(t *testing.T, step string, f func()) {
		t.Helper()
		warmLeaseStep = func(s string) {
			if s == step {
				warmLeaseStep = nil
				f()
			}
		}
		t.Cleanup(func() { warmLeaseStep = nil })
	}
	holdsAlone := func(t *testing.T, lease string, releaseA, releaseB func(), heldA, heldB bool) {
		t.Helper()
		if heldA == heldB {
			t.Fatalf("A holds = %v, B holds = %v; want exactly one holder", heldA, heldB)
		}
		if _, err := os.Stat(lease); err != nil {
			t.Fatalf("the lease: %v, want the holder's lease in place", err)
		}
		if _, err := os.Stat(lease + ".takeover"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the takeover marker: %v, want it gone once the takeover ended", err)
		}
		for _, release := range []func(){releaseA, releaseB} {
			if release != nil {
				release()
			}
		}
		if _, err := os.Stat(lease); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the lease after the holder's release: %v, want it gone", err)
		}
	}

	t.Run("the first to act holds; the second, judging the same stale lease, finds a fresh one", func(t *testing.T) {
		dir, lease := staleLease(t)
		var releaseA func()
		var heldA bool
		at(t, "judged stale", func() { releaseA, heldA = acquireWarmLease(dir, lease, "") })
		releaseB, heldB := acquireWarmLease(dir, lease, "")
		if !heldA || heldB {
			t.Fatalf("A holds = %v, B holds = %v; want A, which acted first, to hold and B to skip", heldA, heldB)
		}
		holdsAlone(t, lease, releaseA, releaseB, heldA, heldB)
	})
	t.Run("a contender inside its takeover holds the marker; the other leaves the takeover to it", func(t *testing.T) {
		dir, lease := staleLease(t)
		var releaseA func()
		var heldA bool
		at(t, "marker held", func() { releaseA, heldA = acquireWarmLease(dir, lease, "") })
		releaseB, heldB := acquireWarmLease(dir, lease, "")
		if heldA || !heldB {
			t.Fatalf("A holds = %v, B holds = %v; want B, whose takeover was under way, to hold and A to skip", heldA, heldB)
		}
		holdsAlone(t, lease, releaseA, releaseB, heldA, heldB)
	})
	t.Run("a dead contender's marker is removed and the takeover proceeds", func(t *testing.T) {
		dir, lease := staleLease(t)
		marker := lease + ".takeover"
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		mtime := time.Now().Add(-warmLeaseStale - time.Minute)
		if err := os.Chtimes(marker, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		release, held := acquireWarmLease(dir, lease, "")
		if !held {
			t.Fatal("the contender skipped behind a dead contender's marker, want it to take the lease over")
		}
		holdsAlone(t, lease, release, nil, held, false)
	})
	t.Run("a live contender's marker makes the other skip", func(t *testing.T) {
		dir, lease := staleLease(t)
		if err := os.WriteFile(lease+".takeover", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if release, held := acquireWarmLease(dir, lease, ""); held {
			release()
			t.Fatal("the contender took the lease over behind a live contender's marker")
		}
	})
	t.Run("a lease released between the stat and the takeover is retried, not skipped", func(t *testing.T) {
		dir, lease := staleLease(t)
		at(t, "judged stale", func() {
			if err := os.Remove(lease); err != nil {
				t.Fatal(err)
			}
		})
		release, held := acquireWarmLease(dir, lease, "")
		if !held {
			t.Fatal("the contender skipped after the holder released, want it to take the free lease")
		}
		holdsAlone(t, lease, release, nil, held, false)
	})
}

//nolint:paralleltest // replaces the package's warmLeaseStep hook.
func TestATakeoverLeavesAFreshLeaseThatReusedTheStaleOnesInode(t *testing.T) {
	dir := t.TempDir()
	lease := filepath.Join(dir, ".codegraph", warmLeaseName)
	if err := os.Mkdir(filepath.Dir(lease), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lease, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-warmLeaseStale - time.Minute)
	if err := os.Chtimes(lease, stale, stale); err != nil {
		t.Fatal(err)
	}
	warmLeaseStep = func(step string) {
		if step != "judged stale" {
			return
		}
		warmLeaseStep = nil
		kept := lease + ".kept"
		for _, err := range []error{os.Link(lease, kept), os.Remove(lease), os.Link(kept, lease), os.Remove(kept)} {
			if err != nil {
				t.Fatal(err)
			}
		}
		now := time.Now()
		if err := os.Chtimes(lease, now, now); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { warmLeaseStep = nil })

	release, held := acquireWarmLease(dir, lease, "")
	if held {
		release()
		t.Fatal("B took the lease over although A, acting first, holds a fresh lease at the path: two builds would run on one index")
	}
	current, err := os.Stat(lease)
	if err != nil {
		t.Fatalf("A's fresh lease after B's takeover: %v, want it still in place", err)
	}
	if current.ModTime().Before(time.Now().Add(-warmLeaseStale)) {
		t.Fatalf("the lease at the path is stale again after B's takeover (mtime %s), want A's fresh one untouched", current.ModTime())
	}
	if _, err := os.Stat(lease + ".takeover"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the takeover marker: %v, want it gone once the takeover ended", err)
	}
}

func TestAStalledHoldersReleaseLeavesItsSuccessorsLeaseAtTheSameInode(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lease := filepath.Join(dir, ".codegraph", warmLeaseName)
	if err := os.Mkdir(filepath.Dir(lease), 0o700); err != nil {
		t.Fatal(err)
	}
	releaseA, heldA := acquireWarmLease(dir, lease, "")
	if !heldA {
		t.Fatal("A did not take the free lease")
	}
	kept := lease + ".kept"
	for _, err := range []error{os.Link(lease, kept), os.Remove(lease), os.Link(kept, lease), os.Remove(kept)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(lease, []byte("the-successors-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	successor, err := os.Stat(lease)
	if err != nil {
		t.Fatal(err)
	}

	releaseA()
	current, err := os.Stat(lease)
	if err != nil {
		t.Fatalf("the stalled holder's release removed its successor's live lease: %v", err)
	}
	if !os.SameFile(successor, current) {
		t.Fatal("the lease at the path is not the successor's after the stalled holder's release")
	}
	if body, err := os.ReadFile(lease); err != nil || string(body) != "the-successors-token" {
		t.Fatalf("the successor's lease reads %q (%v) after the stalled holder's release, want its token untouched", body, err)
	}
}

func TestAStalledHoldersHeartbeatLeavesItsSuccessorsLeaseAtTheSameInode(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		lease := filepath.Join(dir, ".codegraph", warmLeaseName)
		if err := os.Mkdir(filepath.Dir(lease), 0o700); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-30 * time.Second)
		if err := os.WriteFile(lease, []byte("A"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(lease, past, past); err != nil {
			t.Fatal(err)
		}
		release := sync.OnceFunc(holdWarmLease(lease, "A", warmLeaseHeartbeat))
		t.Cleanup(release)
		time.Sleep(warmLeaseHeartbeat)
		synctest.Wait()
		if info, err := os.Stat(lease); err != nil || !info.ModTime().After(past) {
			t.Fatalf("A's lease after a tick of its own heartbeat: %v (%v), want its mtime past %s", info, err, past)
		}

		kept := lease + ".kept"
		for _, err := range []error{os.Link(lease, kept), os.Remove(lease), os.Link(kept, lease), os.Remove(kept)} {
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(lease, []byte("the-successors-token"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(lease, past, past); err != nil {
			t.Fatal(err)
		}
		successor, err := os.Stat(lease)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * warmLeaseHeartbeat)
		synctest.Wait()
		current, err := os.Stat(lease)
		if err != nil {
			t.Fatalf("the successor's lease after ten of the stalled holder's ticks: %v, want it in place", err)
		}
		if !os.SameFile(successor, current) {
			t.Fatal("the lease at the path is not the successor's after the stalled holder's ticks")
		}
		if !current.ModTime().Before(past.Add(time.Second)) {
			t.Fatalf("the stalled holder's heartbeat refreshed its successor's lease (mtime %s), want it left as old as it was, %s", current.ModTime(), past)
		}
		if body, err := os.ReadFile(lease); err != nil || string(body) != "the-successors-token" {
			t.Fatalf("the successor's lease reads %q (%v) after the stalled holder's ticks, want its token untouched", body, err)
		}

		release()
		if body, err := os.ReadFile(lease); err != nil || string(body) != "the-successors-token" {
			t.Fatalf("the successor's lease reads %q (%v) after the stalled holder's release, want it still in place with its token", body, err)
		}
	})
}

func TestALiveHoldersHeartbeatOutlivesAnUnreadableLease(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		lease := filepath.Join(dir, ".codegraph", warmLeaseName)
		if err := os.Mkdir(filepath.Dir(lease), 0o700); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-30 * time.Second)
		if err := os.WriteFile(lease, []byte("A"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(lease, past, past); err != nil {
			t.Fatal(err)
		}
		release := sync.OnceFunc(holdWarmLease(lease, "A", warmLeaseHeartbeat))
		t.Cleanup(release)
		refreshedAfterATick := func(what string) {
			t.Helper()
			time.Sleep(warmLeaseHeartbeat)
			synctest.Wait()
			if info, err := os.Stat(lease); err != nil || !info.ModTime().After(past) {
				t.Fatalf("%s: the lease is %v (%v), want its mtime past %s", what, info, err, past)
			}
		}
		refreshedAfterATick("A's heartbeat on its own lease")

		away := lease + ".away"
		if err := os.Rename(lease, away); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * warmLeaseHeartbeat)
		synctest.Wait()
		if err := os.Rename(away, lease); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(lease, past, past); err != nil {
			t.Fatal(err)
		}
		refreshedAfterATick("A's heartbeat after three ticks that could not read the lease")

		release()
		if _, err := os.Stat(lease); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stat after the release of a lease carrying this holder's token: %v, want it gone", err)
		}
	})
}

func TestRefreshWarmLease(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		content string
		missing bool
		want    bool
	}{
		{"own token: refreshed", "A", false, true},
		{"another token: left as old as it was", "the-successors-token", false, false},
		{"no file: nothing to refresh, the heartbeat goes on", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lease := filepath.Join(t.TempDir(), warmLeaseName)
			past := time.Now().Add(-30 * time.Second)
			if !tc.missing {
				if err := os.WriteFile(lease, []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(lease, past, past); err != nil {
					t.Fatal(err)
				}
			}
			before := time.Now()
			if got := refreshWarmLease(lease, "A"); got != tc.want {
				t.Fatalf("refreshWarmLease = %t, want %t", got, tc.want)
			}
			if tc.missing {
				if _, err := os.Stat(lease); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("stat after refreshing a missing lease: %v, want it still absent", err)
				}
				return
			}
			info, err := os.Stat(lease)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want && info.ModTime().Before(before.Truncate(time.Second)) {
				t.Fatalf("mtime %s after refreshing this holder's lease, want about now (%s)", info.ModTime(), before)
			}
			if !tc.want && !info.ModTime().Before(time.Now().Add(-20*time.Second)) {
				t.Fatalf("mtime %s after a tick on a lease that is not this holder's, want it left at %s", info.ModTime(), past)
			}
			if body, err := os.ReadFile(lease); err != nil || string(body) != tc.content {
				t.Fatalf("lease reads %q (%v) after the tick, want %q untouched", body, err, tc.content)
			}
		})
	}
}

func TestWarmCodegraphIndexStillInitializesAFreshWorkspaceWhenStatusFails(t *testing.T) {
	callLog := filepath.Join(t.TempDir(), "calls.log")
	dir := t.TempDir()
	binDir := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$1" >> ` + shellprefix.Literal(callLog) + `
case "$1" in
status) echo 'database disk image is malformed' >&2; exit 1 ;;
index) echo 'CodeGraph not initialized' >&2; exit 1 ;;
esac
`
	if err := execfile.Write(filepath.Join(binDir, "codegraph"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read codegraph call log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if !slices.Equal(lines, []string{"status", "init"}) {
		t.Fatalf("codegraph calls = %v, want exactly status then init (the lease's directory must not read as an index to repair)", lines)
	}
}

func captureStderr(t *testing.T) func() string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = w
	var buf bytes.Buffer
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		_, _ = io.Copy(&buf, r)
		_ = r.Close()
	}()
	restored := false
	captured := func() string {
		if !restored {
			restored = true
			os.Stderr = saved
			_ = w.Close()
			testwait.Receive(t, "the captured stderr to drain", drained)
		}
		return buf.String()
	}
	t.Cleanup(func() { captured() })
	return captured
}

func TestWarmCodegraphIndexLogsOneSuccessLine(t *testing.T) {
	success := regexp.MustCompile(`(?m)^\[legion\] codegraph warm-up for (.*) built the index: codegraph init took .*, done .* after launch$`)
	t.Run("a fresh workspace built: one line", func(t *testing.T) {
		callLog := filepath.Join(t.TempDir(), "calls.log")
		stubCodegraph(t, callLog)
		dir := t.TempDir()
		captured := captureStderr(t)

		WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
		stderr := captured()
		lines := success.FindAllStringSubmatch(stderr, -1)
		if len(lines) != 1 {
			t.Fatalf("success lines = %d, want exactly one in:\n%s", len(lines), stderr)
		}
		if lines[0][1] != dir {
			t.Fatalf("the success line names %q, want the workspace %q:\n%s", lines[0][1], dir, stderr)
		}
	})
	t.Run("an index already complete: no line", func(t *testing.T) {
		callLog := filepath.Join(t.TempDir(), "calls.log")
		stubCodegraph(t, callLog)
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, ".codegraph"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".codegraph", ".codegraph-initialized"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		captured := captureStderr(t)

		WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
		if stderr := captured(); success.MatchString(stderr) {
			t.Fatalf("a warm-up that built nothing logged a success line:\n%s", stderr)
		}
		if calls := stubCalls(t, callLog); !slices.Equal(calls, []string{"status --json"}) {
			t.Fatalf("codegraph calls = %v, want status --json alone on a complete index", calls)
		}
	})
	t.Run("an init that failed: no line", func(t *testing.T) {
		noStopSettle(t)
		dir := t.TempDir()
		binDir := t.TempDir()
		script := `#!/bin/sh
case "$1" in
status) echo '{"initialized":false}' ;;
init) echo 'no database could be created' >&2; exit 1 ;;
esac
`
		if err := execfile.Write(filepath.Join(binDir, "codegraph"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		captured := captureStderr(t)

		WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
		stderr := captured()
		if success.MatchString(stderr) {
			t.Fatalf("a warm-up whose init failed logged a success line:\n%s", stderr)
		}
		if want := "[legion] codegraph init failed for " + dir + " (exit 1; the next warm-up builds once more): no database could be created\n"; !strings.Contains(stderr, want) {
			t.Fatalf("stderr lacks the failure line %q:\n%s", want, stderr)
		}
	})
}

//nolint:paralleltest // changes the process PATH and captures os.Stderr.
func TestWarmCodegraphIndexReadsACodegraphASignalEndedAsOneThatAnsweredNothing(t *testing.T) {
	fake := func(t *testing.T, callLog, cases string) {
		t.Helper()
		binDir := t.TempDir()
		script := "#!/bin/sh\nprintf '%s\\n' \"$1\" >> " + shellprefix.Literal(callLog) + "\ncase \"$1\" in\n" + cases + "esac\n"
		if err := execfile.Write(filepath.Join(binDir, "codegraph"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	t.Run("a status a signal ended: the fallback's repair", func(t *testing.T) {
		callLog := filepath.Join(t.TempDir(), "calls.log")
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, ".codegraph"), 0o700); err != nil {
			t.Fatal(err)
		}
		fake(t, callLog, "status) kill -KILL $$ ;;\nindex) exit 0 ;;\n")

		WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
		calls, err := os.ReadFile(callLog)
		if err != nil {
			t.Fatalf("read codegraph call log: %v", err)
		}
		if lines := strings.Split(strings.TrimSpace(string(calls)), "\n"); !slices.Equal(lines, []string{"status", "index"}) {
			t.Fatalf("codegraph calls = %v, want status then index: a status a signal ended answered nothing, as one that exited non-zero", lines)
		}
	})
	t.Run("a build a signal ended: the signal named", func(t *testing.T) {
		noStopSettle(t)
		callLog := filepath.Join(t.TempDir(), "calls.log")
		dir := t.TempDir()
		fake(t, callLog, "status) echo '{\"initialized\":false}' ;;\ninit) echo 'parsing 512 files' >&2; kill -KILL $$ ;;\n")
		captured := captureStderr(t)

		WarmCodegraphIndex(context.Background(), procgroup.NoReaper, dir, time.Now())
		want := "[legion] codegraph init for " + dir + " was ended by signal: killed: parsing 512 files\n"
		if stderr := captured(); !strings.Contains(stderr, want) {
			t.Fatalf("stderr lacks the line %q:\n%s", want, stderr)
		}
	})
	t.Run("a build its own bound ended: the timeout named", func(t *testing.T) {
		r := newBoundRow(t, fake, "echo 'parsing 512 files' >&2; : > %[1]s/printed; exec sleep 86400", procgroup.NoReaper, nil)
		r.reached("the stub's init to print its line", "printed")
		r.endTheBound()
		r.answered("timed out after " + (codegraphLockWait + codegraphTimeout).String() + ": parsing 512 files")
	})
	t.Run("a build a signal ended before its bound, its pipes held past it: the signal named", func(t *testing.T) {
		grace := codegraphStopGrace
		codegraphStopGrace = testwait.Remaining(t)
		t.Cleanup(func() { codegraphStopGrace = grace })
		killLeader, releaseChild := newPipeLifeline(t), newPipeLifeline(t)
		start := func(cmd *exec.Cmd) (func(), error) {
			cmd.ExtraFiles = []*os.File{killLeader.read, releaseChild.read}
			return procgroup.NoReaper(cmd)
		}
		r := newBoundRow(t, fake, "echo 'parsing 512 files' >&2; : > %[1]s/printed; read -r go <&3; "+
			"( while kill -0 $$ 2>/dev/null; do sleep 0.01; done; : > %[1]s/gone; read -r release <&4; : > %[1]s/left ) & kill -KILL $$", start, func() {
			_ = killLeader.write.Close()
			_ = releaseChild.write.Close()
		})
		r.reached("the stub's init to print its line", "printed")
		r.c.AwaitArmed(t, "the init's bound, while the build's shell still runs", 1)
		if err := killLeader.write.Close(); err != nil {
			t.Fatal(err)
		}
		r.reached("the build's shell to be gone with its pipes still held", "gone")
		r.endTheBound()
		if err := releaseChild.write.Close(); err != nil {
			t.Fatal(err)
		}
		r.settle()
		r.answered("was ended by signal: killed: parsing 512 files")
		r.reached("the stub's child to leave once released", "left")
	})
}

type boundRow struct {
	t        *testing.T
	c        *clocktest.Fake
	dir      string
	marks    string
	done     chan struct{}
	captured func() string
}

func newBoundRow(t *testing.T, fake func(t *testing.T, callLog, cases string), script string, start procgroup.Starter, release func()) *boundRow {
	t.Helper()
	bound := codegraphTimeout
	codegraphTimeout = time.Second
	t.Cleanup(func() { codegraphTimeout = bound })
	r := &boundRow{t: t, c: clocktest.New(time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)), dir: t.TempDir(), marks: t.TempDir(), done: make(chan struct{})}
	fake(t, filepath.Join(t.TempDir(), "calls.log"), "status) echo '{\"initialized\":false}' ;;\ninit) "+fmt.Sprintf(script, shellprefix.Literal(r.marks))+" ;;\n")
	r.captured = captureStderr(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		if release != nil {
			release()
		}
		testwait.Receive(t, "the warm-up to return once its context ended and its stub was released", r.done)
	})
	go func() {
		defer close(r.done)
		warmCodegraphIndexOn(ctx, r.c, start, true, r.dir, time.Now(), "", "")
	}()
	return r
}

func (r *boundRow) reached(what, name string) {
	r.t.Helper()
	testwait.Eventually(r.t, what, func() bool { _, err := os.Stat(filepath.Join(r.marks, name)); return err == nil })
}

// endTheBound ends the build's bound: codegraphLockWait and codegraphTimeout in one, as the stand-ins write no child
// file.
func (r *boundRow) endTheBound() {
	r.t.Helper()
	r.c.AwaitArmed(r.t, "the build's bound", 1)
	r.c.Advance(codegraphLockWait + codegraphTimeout)
}

func (r *boundRow) settle() {
	r.t.Helper()
	at := r.c.Now().Add(codegraphStopSettle)
	testwait.Until(r.t, "the warm-up's wait for its context after the build's signal", func() (struct{}, bool) {
		return struct{}{}, slices.Contains(r.c.Armed(), at)
	})
	r.c.Advance(codegraphStopSettle)
}

func (r *boundRow) answered(end string) {
	r.t.Helper()
	testwait.Receive(r.t, "the warm-up to return", r.done)
	want := "[legion] codegraph init for " + r.dir + " " + end + "\n"
	if stderr := r.captured(); !strings.Contains(stderr, want) {
		r.t.Fatalf("stderr lacks the line %q:\n%s", want, stderr)
	}
}

func TestNextCodegraphStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                      string
		dirExists, lockLive, held bool
		statusExitCode            int
		statusStdout              string
		want                      codegraphStep
	}{
		{"status valid, not initialized, no directory: init", false, false, false, 0, `{"initialized":false}`, codegraphStepInit},
		{"status valid, not initialized, directory exists: init (untracked .codegraph)", true, false, false, 0, `{"initialized":false}`, codegraphStepInit},
		{"status valid, complete: none", true, false, false, 0, `{"initialized":true,"index":{"state":"complete"}}`, codegraphStepNone},
		{"status valid, complete, lock live: none (complete wins, lock irrelevant)", true, true, false, 0, `{"initialized":true,"index":{"state":"complete"}}`, codegraphStepNone},
		{"status valid, partial, no live lock: index", true, false, false, 0, `{"initialized":true,"index":{"state":"indexing"}}`, codegraphStepIndex},
		{"status valid, partial, live lock: none", true, true, false, 0, `{"initialized":true,"index":{"state":"indexing"}}`, codegraphStepNone},
		{"status valid, complete, built by another version, no live lock: index", true, false, false, 0, `{"initialized":true,"version":"1.6.4","index":{"state":"complete","builtWithVersion":"1.5.0","reindexRecommended":false}}`, codegraphStepIndex},
		{"status valid, complete, built by another version, live lock: none", true, true, false, 0, `{"initialized":true,"version":"1.6.4","index":{"state":"complete","builtWithVersion":"1.5.0","reindexRecommended":false}}`, codegraphStepNone},
		{"status valid, complete, built by this version: none", true, false, false, 0, `{"initialized":true,"version":"1.6.4","index":{"state":"complete","builtWithVersion":"1.6.4","reindexRecommended":false}}`, codegraphStepNone},
		{"status valid, complete, builtWithVersion null (a build that indexed no file), version set: none", true, false, false, 0, `{"initialized":true,"version":"1.6.4","index":{"state":"complete","builtWithVersion":null}}`, codegraphStepNone},
		{"status failed, directory exists, no live lock: index", true, false, false, 1, ``, codegraphStepIndex},
		{"status failed, directory exists, live lock: none", true, true, false, 1, ``, codegraphStepNone},
		{"status failed, no directory: init", false, false, false, 1, ``, codegraphStepInit},
		{"status unparseable, directory exists: index", true, false, false, 0, `not json`, codegraphStepIndex},
		{"status unparseable, no directory: init", false, false, false, 0, `not json`, codegraphStepInit},
		{"record holds, status valid, not initialized: none (no init)", true, false, true, 0, `{"initialized":false}`, codegraphStepNone},
		{"record holds, status valid, partial, no live lock: none (no repair)", true, false, true, 0, `{"initialized":true,"index":{"state":"indexing"}}`, codegraphStepNone},
		{"record holds, status valid, complete: none", true, false, true, 0, `{"initialized":true,"index":{"state":"complete"}}`, codegraphStepNone},
		{"record holds, status valid, complete, built by another version: none (no repair)", true, false, true, 0, `{"initialized":true,"version":"1.6.4","index":{"state":"complete","builtWithVersion":"1.5.0","reindexRecommended":false}}`, codegraphStepNone},
		{"record holds, status failed, directory exists: none (no repair)", true, false, true, 1, ``, codegraphStepNone},
		{"record holds, status unparseable, no directory: none (no init)", false, false, true, 0, `not json`, codegraphStepNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextCodegraphStep(tc.dirExists, tc.lockLive, tc.held, tc.statusExitCode, tc.statusStdout); got != tc.want {
				t.Fatalf("nextCodegraphStep(%v, %v, %v, %d, %q) = %v, want %v", tc.dirExists, tc.lockLive, tc.held, tc.statusExitCode, tc.statusStdout, got, tc.want)
			}
		})
	}
}

func TestTheWarmUpLeaseReadsAsStaleAfterOneMinuteAndIsRefreshedBefore(t *testing.T) {
	t.Parallel()
	if warmLeaseStale != time.Minute {
		t.Errorf("warmLeaseStale is %s: `find -mmin -1` reads a file as fresh for under one minute, so the lease must go stale at one minute", warmLeaseStale)
	}
	if warmLeaseHeartbeat >= warmLeaseStale {
		t.Errorf("warmLeaseHeartbeat is %s and warmLeaseStale is %s: a holder must refresh its lease before another process reads it as stale", warmLeaseHeartbeat, warmLeaseStale)
	}
}
