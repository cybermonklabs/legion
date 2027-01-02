package launcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type gcLoopLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *gcLoopLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *gcLoopLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func waitGcLoopStart(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the start of the gc loop did not end within 30 s")
	}
}

// fakeCodegraphBase writes a codegraph-base that records its arguments in calls and answers as a started loop.
func fakeCodegraphBase(t *testing.T) (base, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	base = filepath.Join(dir, "codegraph-base")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + calls + "'\nprintf '%s\\n' '{\"state\":\"started\",\"pid\":4242}'\n"
	if err := testexec.WriteFile(base, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return base, calls
}

const startedLoopLine = `launcher: codegraph gc loop: {"state":"started","pid":4242}`

func TestTheLauncherStartsThePodStoresGcLoopOnceAtItsStart(t *testing.T) {
	t.Parallel()
	base, calls := fakeCodegraphBase(t)
	var logs gcLoopLog
	waitGcLoopStart(t, startCodegraphGcLoop(context.Background(), Config{codegraphBase: base}, &pidGuard{}, logs.logf))
	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatalf("codegraph-base never ran: %v", err)
	}
	if string(got) != "gc-loop --ensure\n" {
		t.Fatalf("codegraph-base ran with %q, want one run of \"gc-loop --ensure\"", got)
	}
	if lines := logs.all(); len(lines) != 1 || lines[0] != startedLoopLine {
		t.Fatalf("the launcher logged %q, want [%q]", lines, startedLoopLine)
	}
}

// Run itself starts the loop, once, when a launcher of roles starts (a Legion pod's): the row above reads
// startCodegraphGcLoop alone.
func TestARunningLauncherHasStartedThePodStoresGcLoop(t *testing.T) {
	t.Parallel()
	base, calls := fakeCodegraphBase(t)
	f := newFleetOf(t, Config{StopGrace: time.Second, codegraphBase: base}, "tester")
	testwait.Eventually(t, "the launcher's line about the gc loop", func() bool {
		return strings.Contains(f.stderr.String(), startedLoopLine+"\n")
	})
	got, err := os.ReadFile(calls)
	if err != nil || string(got) != "gc-loop --ensure\n" {
		t.Fatalf("codegraph-base ran with %q (%v), want one run of \"gc-loop --ensure\"", got, err)
	}
}

func TestTheLauncherLogsWhyItStartsNoGcLoop(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var missing gcLoopLog
	absent := filepath.Join(dir, "codegraph-base")
	waitGcLoopStart(t, startCodegraphGcLoop(context.Background(), Config{codegraphBase: absent}, &pidGuard{}, missing.logf))
	if lines := missing.all(); len(lines) != 1 || !strings.HasPrefix(lines[0], "launcher: codegraph gc loop: off reason=") {
		t.Fatalf("the launcher logged %q, want one line saying why the loop is off", lines)
	}
	failing := filepath.Join(dir, "failing")
	if err := testexec.WriteFile(failing, []byte("#!/bin/sh\necho 'no node here' >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var failed gcLoopLog
	waitGcLoopStart(t, startCodegraphGcLoop(context.Background(), Config{codegraphBase: failing}, &pidGuard{}, failed.logf))
	if lines := failed.all(); len(lines) != 1 || !strings.Contains(lines[0], "gc-loop --ensure failed: exit status 3: no node here") {
		t.Fatalf("the launcher logged %q, want the failure and what codegraph-base said", lines)
	}
}
