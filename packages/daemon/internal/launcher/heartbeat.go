package launcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// heartbeatInterval is how often an issue pod's launcher beats (heartbeat.run): six beats in the
// minute the roles container's liveness probe takes for the most a heartbeat may age
// (internal/runtime/sandbox's livenessProbe), so a beat late by a slow disk or a busy node is never
// what fails the probe.
const heartbeatInterval = 10 * time.Second

// heartbeat is an issue pod's launcher's liveness heartbeat: the moment of each beat, written to
// path, the role homes volume's HeartbeatFile, which `legion launcher alive`, the roles container's
// liveness probe, reads (HeartbeatAlive). The launcher is the roles container's PID 1 and serves
// every role of the pod, so a launcher that cannot serve them must be restarted with its
// container, and nothing else would restart it: the container stays Ready while its processes
// stand still. A beat is written only while the launcher can still serve its roles (beat): no write
// to the container's log is stuck, and no role's command loop has been on one command past that
// command's allowance. The kubelet then restarts the container alone, so the pod, its volumes and
// its disk stay, and the daemon's waits on its launchers end with the launchers' reconnection.
type heartbeat struct {
	path     string
	log      *roleLog
	managers []*manager
	now      func() time.Time
	// overdue is the role whose command the last beat found past its allowance, "" where it found
	// none, so the container's log says once that a command holds the heartbeat.
	overdue string
}

// serveHeartbeat runs an issue pod's launcher's heartbeat (heartbeat) for managers until ctx ends,
// and answers a channel closed once its loop has returned, so Run can wait for it as it waits for
// the test database's ticker. Only a launcher that is its container's first process beats
// (containerInit), as only that one runs the memory guard and the cache trimmer: the liveness
// probe asks after the container's PID 1, and a launcher run by hand inside a role would write
// nothing a probe reads anyway, since the role's namespace covers the roles directory. Any other
// logs a line and answers a channel already closed. The project controller's pod runs the
// roles-dir form too where the session database names a writer audience, and beats as well; no
// probe of that pod reads its heartbeat.
func serveHeartbeat(ctx context.Context, cfg Config, managers []*manager) <-chan struct{} {
	done := make(chan struct{})
	log := managers[0].log
	if !containerInit() {
		log.linef("launcher: heartbeat: off reason=the launcher is pid %d, not the container's first process, which the liveness probe asks after", os.Getpid())
		close(done)
		return done
	}
	beat := &heartbeat{path: filepath.Join(cfg.RolesDir, RoleHomesDir, HeartbeatFile), log: log, managers: managers, now: time.Now}
	go func() {
		defer close(done)
		beat.run(ctx, heartbeatInterval)
	}()
	return done
}

// run beats at once, so a container the kubelet restarted replaces the heartbeat its last
// incarnation left on the role homes volume before anything else of the launcher runs, and then
// every interval until ctx ends. A heartbeat it cannot write is said once in the container's log,
// and again once it is written again: the probe reads such a launcher as stopped.
func (h *heartbeat) run(ctx context.Context, interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	failed := ""
	for {
		_, err := h.beat()
		switch {
		case err != nil && err.Error() != failed:
			failed = err.Error()
			h.log.linef("launcher: heartbeat: %s cannot be written, so the container's liveness probe reads the launcher as stopped: %v", h.path, err)
		case err == nil && failed != "":
			failed = ""
			h.log.linef("launcher: heartbeat: %s is written again", h.path)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// beat is one beat, and answers whether it wrote the heartbeat, with the write's failure.
//
// It first takes the role log's lock, and reads the clock under it. Every line a role's child or
// the launcher writes to the container's log is written under that lock (roleLog), so one write
// the log does not take holds the lock, and with it every writer of the pod: each role's output
// pipe fills, and every child, PID 1's own lines and its connections' handling stand still behind
// it. The beat waits on the lock with them, so no heartbeat is written while such a write is stuck.
//
// It then reads each role's command (manager.overdue): a role whose command loop has been on one
// command past that command's allowance (commandAllowance) answers its daemon nothing more, since
// its loop takes one command at a time, and holds the heartbeat too, which the container's log
// says once (overdue). Otherwise the moment it read is written (writeHeartbeat).
func (h *heartbeat) beat() (bool, error) {
	h.log.mu.Lock()
	now := h.now()
	h.log.mu.Unlock()
	for _, m := range h.managers {
		if mark, over := m.overdue(now); over {
			if h.overdue != m.role {
				h.overdue = m.role
				h.log.linef("launcher: heartbeat: role %s has been on one command, its %s, for %s, past its allowance of %s, so no heartbeat is written and the container's liveness probe restarts the container",
					m.role, mark.command, now.Sub(mark.since).Round(time.Second), mark.allowance)
			}
			return false, nil
		}
	}
	h.overdue = ""
	return true, writeHeartbeat(h.path, now)
}

// writeHeartbeat writes at to path, in RFC 3339 with its nanoseconds and a newline, through a
// temporary file beside it renamed over it, so a reader reads the last whole heartbeat or the one
// before it and never a part of one. A temporary file that cannot be put in place is removed.
func writeHeartbeat(path string, at time.Time) error {
	file, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, err = file.WriteString(at.UTC().Format(time.RFC3339Nano) + "\n")
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		_ = os.Remove(file.Name())
	}
	return err
}

// heartbeatBytes is the most of a heartbeat file HeartbeatAlive reads: a heartbeat is one RFC 3339
// time with nanoseconds and a newline, 31 bytes.
const heartbeatBytes = 128

// HeartbeatAlive is `legion launcher alive`'s judgement, the roles container's liveness probe: nil
// where the heartbeat file at path holds a moment no more than maxAge before now, and otherwise
// why not, naming the file: no file, a file it cannot read or that holds no time, or a heartbeat
// older than maxAge. A heartbeat a little after now, the clock read by the launcher's last beat,
// is alive.
func HeartbeatAlive(path string, maxAge time.Duration, now time.Time) error {
	if maxAge <= 0 {
		return fmt.Errorf("a heartbeat's max age must be positive, not %s", maxAge)
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no heartbeat at %s", path)
	}
	if err != nil {
		return fmt.Errorf("the heartbeat at %s cannot be read: %v", path, err)
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, heartbeatBytes))
	if err != nil {
		return fmt.Errorf("the heartbeat at %s cannot be read: %v", path, err)
	}
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(body)))
	if err != nil {
		return fmt.Errorf("the heartbeat at %s cannot be read: %v", path, err)
	}
	if age := now.Sub(at); age > maxAge {
		return fmt.Errorf("the heartbeat at %s is %s old, past its max age of %s", path, age.Round(time.Millisecond), maxAge)
	}
	return nil
}

// commandSlack is what every command is allowed beyond the bounds it carries itself
// (commandAllowance): ten minutes, twice the longest bound of the launcher's own that a command
// can wait out and that the command does not carry, the shared leak check's install
// (leakguard's installBound, five minutes, under a leak-check command), and more than a start's
// own waits beside its credential's: its session lookups, each bounded by resumeLookupTimeout, the
// git lock sweep's first pass (gitLockFirstPassBound) and its child's start.
const commandSlack = 10 * time.Minute

// commandMark is the command a role's command loop is handling (manager.handling): its frame type,
// when the loop took it, and its allowance.
type commandMark struct {
	command   string
	since     time.Time
	allowance time.Duration
}

// commandAllowance is how long frame may hold its role's command loop before the heartbeat stops
// (heartbeat.beat), and false for a frame the loop does not hold itself on: a workspace read, which
// answers from a goroutine of its own under its own budget, and a frame no command is.
//
// Each allowance is the longest the command's own steps can take by the bounds it carries, and
// commandSlack beyond that. A start may wait its credential's whole bound for its role's gh files
// (awaitGitHubCredential), which its sender sets to what is left of its own launcher deadline, and
// its session proxy's proof dial takes up to half the stop grace (proofTimeout), so a start is
// allowed its credential's wait and the whole stop grace. A stop gives its generation the grace it
// names and then generationKillWait after the kill (endGeneration). A leak-check slice is
// commandSlack alone, which outlasts the install the last one runs. So no command the launcher
// still handles as it should outlasts its allowance. The daemon's own wait on a command, its boot
// timeout and its stop grace (runtime/sandbox's relaunch and Suspend), ends before the allowance
// wherever the boot timeout is under commandSlack, as at its default of two minutes; where it
// ends later, the restart ends that wait with the launcher's connection, and the daemon's next ask
// finds the restarted launcher.
func (m *manager) commandAllowance(frame shimwire.Frame) (time.Duration, bool) {
	switch command := frame.(type) {
	case shimwire.LauncherStart:
		allowance := m.cfg.StopGrace + commandSlack
		if credential := command.GitHubCredential; credential != nil {
			allowance += time.Duration(credential.WaitMs) * time.Millisecond
		}
		return allowance, true
	case shimwire.LauncherStop:
		return time.Duration(command.GraceMs)*time.Millisecond + generationKillWait + commandSlack, true
	case shimwire.LauncherLeakCheck:
		return commandSlack, true
	}
	return 0, false
}

// handling marks frame as the command the role's command loop is handling from now, where frame
// is a command the loop holds itself on (commandAllowance), until handled clears it.
func (m *manager) handling(frame shimwire.Frame) {
	allowance, ok := m.commandAllowance(frame)
	if !ok {
		return
	}
	m.busyMu.Lock()
	defer m.busyMu.Unlock()
	m.busy = commandMark{command: frame.FrameType(), since: time.Now(), allowance: allowance}
}

// handled clears the mark handling made, where one stands.
func (m *manager) handled() {
	m.busyMu.Lock()
	defer m.busyMu.Unlock()
	m.busy = commandMark{}
}

// overdue is the command the role's loop has been handling past its allowance at now, and false
// where it handles none or is within the command's allowance.
func (m *manager) overdue(now time.Time) (commandMark, bool) {
	m.busyMu.Lock()
	defer m.busyMu.Unlock()
	if m.busy.since.IsZero() || now.Sub(m.busy.since) <= m.busy.allowance {
		return commandMark{}, false
	}
	return m.busy, true
}
