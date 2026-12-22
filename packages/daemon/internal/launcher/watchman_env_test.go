package launcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// A generation of a launcher that serves watchman is told the socket of that watchman, over a
// WATCHMAN_SOCK the container or the start command carried, so its jj asks this launcher's watchman
// and never starts one of its own; a generation of a launcher that serves none is told no socket at
// all, so it is never pointed at a watchman nothing in its pod runs.
func TestAGenerationIsToldTheSocketOfTheWatchmanItsLauncherServes(t *testing.T) {
	t.Parallel()
	carried := []string{"PATH=/usr/bin", WatchmanSockVariable + "=/elsewhere/sock", "LEGION_WORKSPACE=/legion/workspaces/acme/widgets/legion-208"}
	served := watchmanEnv(slices.Clone(carried), "/var/run/legion/watchman/sock")
	if got := shimwire.EnvValue(served, WatchmanSockVariable); got != "/var/run/legion/watchman/sock" {
		t.Errorf("a generation of a launcher serving watchman is told %s=%q, want the served socket", WatchmanSockVariable, got)
	}
	if got := shimwire.EnvValue(served, "LEGION_WORKSPACE"); got != "/legion/workspaces/acme/widgets/legion-208" {
		t.Errorf("the environment lost LEGION_WORKSPACE (%q)", got)
	}
	none := watchmanEnv(slices.Clone(carried), "")
	if slices.ContainsFunc(none, func(entry string) bool { return strings.HasPrefix(entry, WatchmanSockVariable+"=") }) {
		t.Errorf("a generation of a launcher serving no watchman is told %v, want no %s", none, WatchmanSockVariable)
	}
	if got := watchmanSocket("/var/run/legion/watchman"); got != WatchmanDir+"/sock" {
		t.Errorf("the socket of the image's watchman directory is %q, want %q", got, WatchmanDir+"/sock")
	}
}

// The launcher says jj kept watchman's clock only for a clock of the watchman that serves now: a
// clock an earlier watchman left in the tree state, which jj keeps while a file stays untracked,
// makes every jj command walk the tree, and so does no clock at all.
func TestTheClockCheckKnowsAClockOfThisWatchmanFromAnEarlierOnes(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".jj", "working_copy"), 0o755); err != nil {
		t.Fatal(err)
	}
	state := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(ws, ".jj", "working_copy", "tree_state"), []byte("\x0a\x12"+body+"\x22\x04"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const current = "c:1797660376:10:1:16"
	for _, tc := range []struct {
		kept string
		want bool
	}{
		{"c:1797660376:10:1:5", true},
		{"c:1797660376:10:1:16", true},
		{"c:1797660309:10:1:227", false},
		{"c:1797660376:11:1:5", false},
		{"c:1797660376:10:2:5", false},
		{"c:1797660376:10:12:5", false},
		{"no clock at all", false},
	} {
		state(tc.kept)
		if got := keptWatchmanClock(ws, current); got != tc.want {
			t.Errorf("a tree state holding %q, against watchman's clock %s: kept = %v, want %v", tc.kept, current, got, tc.want)
		}
	}
	state("c:1797660376:10:1:5")
	if keptWatchmanClock(ws, "") || keptWatchmanClock(filepath.Join(ws, "no-such-workspace"), current) {
		t.Errorf("a clock watchman did not answer, or a workspace with no tree state, read as kept")
	}
}

// The wait for watchman's listener gives up at once when watchman has ended, naming that, and when
// the container stops, with the stop's own error, rather than waiting out its bound.
func TestTheWaitForWatchmansListenerEndsWithWatchmanOrAStop(t *testing.T) {
	t.Parallel()
	sock := filepath.Join(t.TempDir(), "listener")
	ended := make(chan struct{})
	close(ended)
	began := time.Now()
	if err := awaitSocket(context.Background(), ended, sock, time.Minute); err == nil || !strings.Contains(err.Error(), "watchman ended before its socket") {
		t.Errorf("the wait after watchman ended answered %v, want that watchman ended", err)
	}
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	if err := awaitSocket(stopped, make(chan struct{}), sock, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("the wait after a stop answered %v, want the stop's own error", err)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the two waits took %s, want each to give up at once", took)
	}
}
