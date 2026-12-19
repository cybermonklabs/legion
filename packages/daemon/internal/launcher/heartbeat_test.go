package launcher

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// stuckWriter is a container log whose reader stopped reading: it takes no write until release is
// closed, and entered is closed once a write waits in it.
type stuckWriter struct {
	entered, release chan struct{}
	once             sync.Once
}

func newStuckWriter() *stuckWriter {
	return &stuckWriter{entered: make(chan struct{}), release: make(chan struct{})}
}

func (w *stuckWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(p), nil
}

// heartbeatOf is a heartbeat over log and managers whose file is in a directory of the test's own.
func heartbeatOf(t *testing.T, log *roleLog, managers ...*manager) *heartbeat {
	t.Helper()
	return &heartbeat{path: filepath.Join(t.TempDir(), HeartbeatFile), log: log, managers: managers, now: time.Now}
}

// beatAt is the moment the heartbeat file at path holds, and false where it holds none.
func beatAt(t *testing.T, path string) (time.Time, bool) {
	t.Helper()
	body, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return time.Time{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(body)))
	if err != nil {
		t.Fatalf("the heartbeat file holds %q: %v", body, err)
	}
	return at, true
}

// The control: a launcher whose log takes every write and whose roles handle no command beats at
// once and keeps beating, so the file a liveness probe reads stays fresh.
func TestAHealthyLaunchersHeartbeatStaysFresh(t *testing.T) {
	t.Parallel()
	log := &roleLog{stdout: io.Discard, stderr: io.Discard}
	beat := heartbeatOf(t, log, &manager{role: "tester", log: log}, &manager{role: "reviewer", log: log})
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		beat.run(ctx, 5*time.Millisecond)
	}()
	t.Cleanup(func() {
		cancel()
		<-ran
	})
	first := testwait.Until(t, "the first heartbeat", func() (time.Time, bool) { return beatAt(t, beat.path) })
	testwait.Eventually(t, "a later heartbeat", func() bool {
		at, _ := beatAt(t, beat.path)
		return at.After(first)
	})
	if err := HeartbeatAlive(beat.path, time.Minute, time.Now()); err != nil {
		t.Fatalf("a fresh heartbeat reads as %v, want alive", err)
	}
}

// A write to the container's log that does not return holds the role log's lock, and with it
// every line any role or the launcher would write next: the beat waits on that lock and writes
// nothing while the write is stuck, and beats again once the log takes the write.
func TestAStuckWriteToTheContainersLogStopsTheHeartbeat(t *testing.T) {
	t.Parallel()
	stuck := newStuckWriter()
	log := &roleLog{stdout: stuck, stderr: io.Discard}
	beat := heartbeatOf(t, log, &manager{role: "tester", log: log})
	stdout, _ := log.writers("tester")
	written := make(chan struct{})
	go func() {
		defer close(written)
		_, _ = stdout.Write([]byte("a line the container's log does not take\n"))
	}()
	testwait.Receive(t, "the write to the stuck log", stuck.entered)

	beaten := make(chan error, 1)
	go func() {
		_, err := beat.beat()
		beaten <- err
	}()
	select {
	case err := <-beaten:
		t.Fatalf("the beat ended (%v) while a write to the container's log was stuck, want it held", err)
	case <-time.After(200 * time.Millisecond):
	}
	if at, ok := beatAt(t, beat.path); ok {
		t.Fatalf("a heartbeat of %s was written while a write to the container's log was stuck", at)
	}
	close(stuck.release)
	testwait.Receive(t, "the stuck write's return", written)
	if err := testwait.Receive(t, "the held beat", beaten); err != nil {
		t.Fatal(err)
	}
	if _, ok := beatAt(t, beat.path); !ok {
		t.Fatal("no heartbeat was written once the log took the write")
	}
}

// A role whose command loop has been on one command longer than that command's allowance
// (commandAllowance) stops the heartbeat, and says so once in the container's log; the same
// command within its allowance, and a role that has answered its command, do not.
func TestARoleInsideOneCommandPastItsAllowanceStopsTheHeartbeat(t *testing.T) {
	t.Parallel()
	lines := &testlog.Buffer{}
	log := &roleLog{stdout: io.Discard, stderr: lines}
	idle := &manager{role: "reviewer", log: log, cfg: Config{StopGrace: time.Second}}
	busy := &manager{role: "tester", log: log, cfg: Config{StopGrace: time.Second}}
	stop := shimwire.LauncherStop{ID: "stop-3", Generation: 3, GraceMs: 1000}
	allowance, ok := busy.commandAllowance(stop)
	if !ok {
		t.Fatal("a stop has no allowance")
	}
	busy.handling(stop)
	began := time.Now()
	beat := heartbeatOf(t, log, idle, busy)

	beat.now = func() time.Time { return began.Add(allowance / 2) }
	if wrote, err := beat.beat(); err != nil || !wrote {
		t.Fatalf("a beat with the stop within its allowance wrote %t (%v), want a heartbeat", wrote, err)
	}
	within, _ := beatAt(t, beat.path)

	past := began.Add(allowance + time.Minute)
	beat.now = func() time.Time { return past }
	for range 2 {
		if wrote, err := beat.beat(); err != nil || wrote {
			t.Fatalf("a beat with the stop past its allowance wrote %t (%v), want no heartbeat", wrote, err)
		}
	}
	if at, _ := beatAt(t, beat.path); !at.Equal(within) {
		t.Fatalf("the heartbeat reads %s, want it left at %s", at, within)
	}
	if got := strings.Count(lines.String(), "role tester has been on one command"); got != 1 {
		t.Fatalf("the container's log holds the overdue command %d times, want once: %q", got, lines.String())
	}

	busy.handled()
	if wrote, err := beat.beat(); err != nil || !wrote {
		t.Fatalf("a beat after the role answered its command wrote %t (%v), want a heartbeat", wrote, err)
	}
	if at, _ := beatAt(t, beat.path); !at.Equal(past) {
		t.Fatalf("the heartbeat reads %s, want %s", at, past)
	}
}

// The command loop marks a command while it handles it: a start that waits for its role's gh
// files is a command under way for that whole wait, and its role is no longer on a command once
// the stop that ends the wait has been answered.
func TestAStartWaitingForItsCredentialIsACommandUnderWay(t *testing.T) {
	t.Parallel()
	token := ownToken("launcher-token")
	end := listenForLauncher(t, token)
	m := &manager{cfg: Config{Sandbox: "legion-legion-legion-208", PodUID: "pod-1", StopGrace: time.Second}, role: "tester", token: token,
		private: shortTempDir(t), launcherID: randomID(), requests: map[string]request{}, acknowledged: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = m.serve(ctx, end.Addr().String())
	}()
	t.Cleanup(func() {
		cancel()
		<-served
		m.stopActive()
	})
	conn := acceptRole(t, end)
	conn.acknowledge()
	start := shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"/bin/true"},
		Env: []string{"LEGION_GH_OWNERS_DIR=" + t.TempDir()}, GitHubCredential: credentialFor("ghs_never_written", 10*time.Minute)}
	allowance, ok := m.commandAllowance(start)
	if !ok || allowance < 10*time.Minute {
		t.Fatalf("the start's allowance is %s (%t), want at least its credential's wait of 10m", allowance, ok)
	}
	conn.send(start)
	testwait.Eventually(t, "the start marked as the command under way", func() bool {
		_, over := m.overdue(time.Now().Add(allowance + time.Minute))
		return over
	})
	if mark, over := m.overdue(time.Now()); over {
		t.Fatalf("the start is overdue at once: %+v", mark)
	}
	conn.send(shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 1000})
	if got, ok := conn.reply().(shimwire.LauncherStartResult); !ok || got.OK {
		t.Fatalf("the start answered %#v, want its refusal for the stop", got)
	}
	if got, ok := conn.reply().(shimwire.LauncherStopResult); !ok || !got.OK {
		t.Fatalf("the stop answered %#v, want it done", got)
	}
	if mark, over := m.overdue(time.Now().Add(24 * time.Hour)); over {
		t.Fatalf("the role is still on %+v once both commands were answered", mark)
	}
}

// HeartbeatAlive is what `legion launcher alive` asks: a heartbeat file written within maxAge of
// now is alive, and a missing, stale or unreadable one is not, each with a reason that names it.
func TestHeartbeatAliveReadsTheFileAgainstItsMaxAge(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 5, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	stamp := func(at time.Time) string { return at.Format(time.RFC3339Nano) + "\n" }
	for _, tc := range []struct {
		name, path string
		want       string
	}{
		{"fresh", write("fresh", stamp(now.Add(-30*time.Second))), ""},
		{"missing", filepath.Join(dir, "missing"), "no heartbeat"},
		{"stale", write("stale", stamp(now.Add(-90*time.Second))), "1m30s old"},
		{"unreadable", write("unreadable", "not a time\n"), "cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := HeartbeatAlive(tc.path, time.Minute, now)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("HeartbeatAlive = %v, want alive", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("HeartbeatAlive = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
	if err := HeartbeatAlive(filepath.Join(dir, "fresh"), 0, now); err == nil {
		t.Fatal("a max age of no time is taken")
	}
}
