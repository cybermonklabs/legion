package launcher

import (
	"bufio"
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/memoryguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
	"golang.org/x/sys/unix"
)

const writer = `write='n=0; while [ $n -lt 600 ] && echo line >>"$0"; do sleep 0.2; n=$((n+1)); done'`

// strays starts what a background job of an agent can be beside its program: a writer in a session of
// its own, and one more whose parent has exited, so that nothing ties it to the program any more.
// Each ends by itself after two minutes, also when the test was killed.
const strays = writer + `
setsid /bin/sh -c "$write" "$XDG_STATE_HOME/session" </dev/null >/dev/null 2>&1 &
/bin/sh -c 'setsid /bin/sh -c "$1" "$XDG_STATE_HOME/orphan" </dev/null >/dev/null 2>&1 &' sh "$write"
exec "$@"`

type strayRig struct {
	*agentLive
	rig      *rig
	launcher int
	agent    map[processKey]*memoryguard.Process
}

const strayGeneration = 7

// newStrayLauncher runs the launcher as a pane of tmux does, without namespaces and not as the first
// process.
func newStrayLauncher(t *testing.T) *strayRig {
	t.Helper()
	a := &strayRig{agentLive: &agentLive{state: t.TempDir(), work: t.TempDir(), self: ownExecutable(t)}}
	t.Cleanup(func() {
		for _, left := range stillAlive(t, a.agent) {
			_ = syscall.Kill(left.pid, syscall.SIGKILL)
		}
	})
	a.rig, a.launcher = processRig(t, nil, time.Minute, shimwire.LauncherHelloAck{AgentRuns: true}, true)
	a.conn, a.log, a.private, a.roleView = a.rig.roleConn, a.rig.stderr, a.rig.private, a.rig.private
	return a
}

// newStrayRig gives such a launcher an agent whose background jobs write.
func newStrayRig(t *testing.T, change ...func(*strayRig, *shimwire.LauncherStart)) *strayRig {
	t.Helper()
	a := newStrayLauncher(t)
	order := a.order("tester", strayGeneration)
	order.TaskScope = true
	order.Argv = append([]string{"/bin/sh", "-c", strays, "sh"}, order.Argv...)
	for _, each := range change {
		each(a, &order)
	}
	if result := a.conn.start(order); !result.OK {
		t.Fatalf("the start of the agent run: %q; the launcher's log:\n%s", result.Error, a.log.String())
	}
	for _, name := range []string{"session", "orphan"} {
		a.waitForLines(t, name)
	}
	a.agent = processesUnder(t, a.launcher)
	return a
}

func (a *strayRig) written(t *testing.T, name string) int64 {
	t.Helper()
	info, err := os.Stat(filepath.Join(a.state, name))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

func (a *strayRig) waitForLines(t *testing.T, name string) {
	t.Helper()
	before := a.written(t, name)
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return a.written(t, name) > before }) {
		t.Fatalf("the background job %s writes nothing, so its end would show nothing; the launcher's log:\n%s", name, a.log.String())
	}
}

func (a *agentLive) stopResult(t *testing.T, generation uint64, grace time.Duration) shimwire.LauncherStopResult {
	t.Helper()
	a.orderStop(generation, grace)
	return a.stopAnswer(t)
}

func (a *agentLive) orderStop(generation uint64, grace time.Duration) {
	a.conn.send(shimwire.LauncherStop{ID: "stop-" + strconv.FormatUint(generation, 10), Generation: generation, GraceMs: int(grace.Milliseconds()), ProveScope: true})
}

// stopAnswer answers the ends of turns that the launcher sends before it answers the stop.
func (a *agentLive) stopAnswer(t *testing.T) shimwire.LauncherStopResult {
	t.Helper()
	for {
		switch frame := a.conn.next().(type) {
		case shimwire.LauncherTurnEnded:
			a.conn.send(shimwire.LauncherTurnEndedAnswer{ID: frame.ID})
		case shimwire.LauncherStopResult:
			return frame
		}
	}
}

func TestAStopEndsTheBackgroundJobsThatLeftTheAgentsGroup(t *testing.T) {
	t.Parallel()
	a, other := newStrayRig(t), newStrayRig(t)
	conversation := a.conversation(t)
	if answer, ok := a.prompt(t, strayGeneration, conversation, agentruntest.Hold).(launcherwire.TurnStarted); !ok {
		t.Fatalf("the agent's socket answered %#v, want a started turn", answer)
	}
	ordered := time.Now()
	result := a.stopResult(t, strayGeneration, time.Minute)
	took := time.Since(ordered)
	if !result.OK || !result.ScopeEnded {
		t.Fatalf("the stop was answered %#v, want the proof that nothing of the run is left; the launcher's log:\n%s", result, a.log.String())
	}
	if alive := stillAlive(t, a.agent); len(alive) > 0 {
		t.Errorf("the launcher answered that the run has ended, and %d of its %d processes are alive: %v", len(alive), len(a.agent), alive)
	}
	if took > writersStopWithin {
		t.Errorf("the stop was answered after %s, want at most %s although its grace is a minute", took, writersStopWithin)
	}
	session, orphan := a.written(t, "session"), a.written(t, "orphan")
	time.Sleep(500 * time.Millisecond)
	if session != a.written(t, "session") || orphan != a.written(t, "orphan") {
		t.Error("a background job of the agent wrote after the launcher answered that the run has ended")
	}
	other.waitForLines(t, "session")
	other.waitForLines(t, "orphan")
}

// blind takes the launcher's descriptors, so that it can read no list of processes until sees gives
// them back.
func (a *strayRig) blind(t *testing.T) (sees func()) {
	t.Helper()
	var open unix.Rlimit
	if err := unix.Prlimit(a.launcher, unix.RLIMIT_NOFILE, nil, &open); err != nil {
		t.Fatal(err)
	}
	if err := unix.Prlimit(a.launcher, unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 0, Max: open.Max}, nil); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := unix.Prlimit(a.launcher, unix.RLIMIT_NOFILE, &open, nil); err != nil {
			t.Fatal(err)
		}
	}
}

// TestADeadOrphanCountsUntilItIsTakenAway keeps an orphan dead and not taken away. In a job whose
// processes each start the next one and exit, a look at the list can come when the one it reads is gone and
// the next one was not there yet. The dead one is then all that shows that the job goes on.
func TestADeadOrphanCountsUntilItIsTakenAway(t *testing.T) {
	if !inAnAdopter(t) {
		return
	}
	if said, err := exec.Command("/bin/sh", "-c", trueCommand+" >/dev/null 2>&1 &").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, said)
	}
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		listed, err := roleDescendants(os.Getpid())
		return err == nil && len(listed) == 1 && !listed[0].live
	}) {
		t.Fatal("no dead orphan is below this process, so the test would show nothing")
	}
	guard := &pidGuard{}
	if err := guard.endBelow(func() error { return nil }); !errors.Is(err, errRoleMayRun) {
		t.Errorf("with a dead orphan that nobody has taken away, the end was answered %v, want that something can still run", err)
	}
	m := commandManager(t)
	m.guard, m.cfg.ReapOrphans, m.scope = guard, true, strayGeneration
	if err := m.endScope(strayGeneration); err != nil {
		t.Errorf("a dead orphan was all that was left, no signal came, and the end was answered %v, want that nothing is left", err)
	}
}

func TestAStopThatCannotSeeTheProcessesIsNotAnsweredAsTheEnd(t *testing.T) {
	t.Parallel()
	a := newStrayRig(t)
	a.conversation(t)
	sees := a.blind(t)
	if result := a.stopResult(t, strayGeneration, time.Second); result.OK {
		t.Errorf("the launcher can list no process and answered that the run has ended; alive: %v", stillAlive(t, a.agent))
	}
	a.waitForLines(t, "session")
	sees()
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return a.stopResult(t, strayGeneration, time.Second).ScopeEnded }) {
		t.Fatalf("the same order, given again, never got the proof that nothing of the run is left; the launcher's log:\n%s", a.log.String())
	}
	if alive := stillAlive(t, a.agent); len(alive) > 0 {
		t.Errorf("the launcher answered that the run has ended, and %d of its %d processes are alive: %v", len(alive), len(a.agent), alive)
	}
}

// uncollected counts the dead processes that wait for the launcher to take them away.
func (a *strayRig) uncollected(t *testing.T) int {
	t.Helper()
	listed, err := roleDescendants(a.launcher)
	if err != nil {
		t.Fatal(err)
	}
	dead := 0
	for _, process := range listed {
		if process.parent == a.launcher && !process.live {
			dead++
		}
	}
	return dead
}

// endsUnseen kills processes of the run when the launcher can list none, so the signal of each death is
// of no use to it. No other signal follows once the launcher can list them again.
func (a *strayRig) endsUnseen(t *testing.T, which func(*memoryguard.Process) bool) {
	t.Helper()
	sees := a.blind(t)
	defer sees()
	killed := maps.Clone(a.agent)
	maps.DeleteFunc(killed, func(_ processKey, p *memoryguard.Process) bool { return !which(p) })
	for key := range killed {
		_ = syscall.Kill(key.pid, syscall.SIGKILL)
	}
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return len(stillAlive(t, killed)) == 0 }) {
		t.Fatalf("killed, and still alive: %v", stillAlive(t, killed))
	}
	time.Sleep(time.Second) // The sleep that a killed writer had started ends by itself.
	if a.uncollected(t) == 0 {
		t.Fatal("no dead process waits for the launcher, so this test shows nothing")
	}
}

// TestARunThatEndsUnseenIsConfirmedOnceTheLauncherSees has the last processes of a run die when the
// launcher can list none. When it can again, it needs no further signal to see that nothing is left.
func TestARunThatEndsUnseenIsConfirmedOnceTheLauncherSees(t *testing.T) {
	t.Parallel()
	all := func(*memoryguard.Process) bool { return true }
	t.Run("a stop and the next start", func(t *testing.T) {
		t.Parallel()
		a := newStrayRig(t)
		a.conversation(t)
		a.endsUnseen(t, all)
		if !testwait.Holds(writersStopWithin, testwait.Poll, func() bool { return a.stopResult(t, strayGeneration, time.Second).ScopeEnded }) {
			t.Fatalf("%s after the launcher could see again, no stop got the proof that nothing is left; %d dead processes wait for it; its log:\n%s",
				writersStopWithin, a.uncollected(t), a.log.String())
		}
		a.start(t, "tester", strayGeneration+1)
		a.conversation(t)
	})
	t.Run("the launcher's own end", func(t *testing.T) {
		t.Parallel()
		a := newStrayRig(t)
		a.conversation(t)
		a.endsUnseen(t, all)
		a.rig.cancel()
		a.launcherEnds(t)
	})
}

// TestAJobThatEndsUnseenIsTakenAwayWhileTheAgentRuns is the same with no end that the launcher owes.
func TestAJobThatEndsUnseenIsTakenAwayWhileTheAgentRuns(t *testing.T) {
	t.Parallel()
	a := newStrayRig(t)
	a.conversation(t)
	a.endsUnseen(t, func(p *memoryguard.Process) bool {
		return slices.ContainsFunc(p.Args, func(arg string) bool { return strings.HasSuffix(arg, "/orphan") })
	})
	if !testwait.Holds(writersStopWithin, testwait.Poll, func() bool { return a.uncollected(t) == 0 }) {
		t.Errorf("%s after the launcher could see again, %d dead processes wait for it; its log:\n%s", writersStopWithin, a.uncollected(t), a.log.String())
	}
	a.waitForLines(t, "session")
}

func TestALauncherToldToEndStaysUntilTheAgentsProcessesAreGone(t *testing.T) {
	t.Parallel()
	a := newStrayRig(t)
	a.conversation(t)
	sees := a.blind(t)
	a.rig.cancel()
	select {
	case err := <-a.rig.result:
		t.Fatalf("the launcher ended (%v) while it could list no process; alive: %v", err, stillAlive(t, a.agent))
	case <-time.After(3 * time.Second):
	}
	sees()
	a.launcherEnds(t)
	if alive := stillAlive(t, a.agent); len(alive) > 0 {
		t.Errorf("the launcher has ended, and %d of the agent's %d processes are alive: %v", len(alive), len(a.agent), alive)
	}
}

// TestAStopDoesNotWaitForARunnerThatIsHeld holds the runner right after the save of a turn's start,
// under its lock: while the hold file is there, the daemon's Changed does not return.
func TestAStopDoesNotWaitForARunnerThatIsHeld(t *testing.T) {
	t.Parallel()
	a := newStrayRig(t)
	conversation := a.conversation(t)
	hold := filepath.Join(a.state, agentJournalDir) + heldChangedSuffix
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(hold) })
	asked := a.ask(t, strayGeneration, conversation, "Do it.")
	if err := asked.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if read, err := asked.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the runner answered (%d bytes, %v), so nothing held it and this test shows nothing", read, err)
	}
	a.orderStop(strayGeneration, time.Minute)
	if !testwait.Holds(writersStopWithin, testwait.Poll, func() bool { return len(stillAlive(t, a.agent)) == 0 }) {
		t.Errorf("%s after the order, processes of the agent are alive: %v", writersStopWithin, stillAlive(t, a.agent))
	}
	if result := a.stopAnswer(t); !result.OK {
		t.Errorf("the stop was answered %q", result.Error)
	}
}

// loggedIn gives the run a login whose renewer leaves a writer in a session of its own. With keygen,
// the command before the start leaves it.
func loggedIn(t *testing.T, keygen bool) func(*strayRig, *shimwire.LauncherStart) {
	return func(a *strayRig, order *shimwire.LauncherStart) {
		t.Helper()
		keys, bin := filepath.Join(a.rig.root, RoleAgentSecretsDir), filepath.Join(a.rig.root, "bin")
		token := filepath.Join(a.rig.root, agentSecretsTokenDirName)
		for _, dir := range []string{keys, bin, token} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(token, AgentSecretsTokenFile), []byte(loginPodToken), 0o600); err != nil {
			t.Fatal(err)
		}
		printed := `[ "$1" = keygen ] && echo ` + loginThumbprint + " && exit\n"
		leave := writer + "\nsetsid /bin/sh -c \"$write\" \"$XDG_STATE_HOME/command\" </dev/null >/dev/null 2>&1 &\n"
		script := printed + leave
		if keygen {
			// The launcher ends the group of this command with it, so the job has to have left that first.
			script = leave + "until [ -s \"$XDG_STATE_HOME/command\" ]; do sleep 0.01; done\n" + printed
		}
		if err := execfile.Write(filepath.Join(bin, agentSecretsBinary), []byte("#!/bin/sh\n"+script+"exec sleep 120\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		order.Env = append(order.Env, "PATH="+bin+":/usr/bin:/bin", agentSecretsKeyDirVariable+"="+keys)
	}
}

// heldUpStart is a launcher whose start waits for the disk, in the read of the pod's token, after its
// login has left a job that writes. The token is a pipe that nobody writes.
func heldUpStart(t *testing.T) (a *strayRig, release func()) {
	t.Helper()
	a = newStrayLauncher(t)
	order := a.order("tester", strayGeneration)
	order.TaskScope = true
	loggedIn(t, true)(a, &order)
	token := filepath.Join(a.rig.root, agentSecretsTokenDirName, AgentSecretsTokenFile)
	if err := errors.Join(os.Remove(token), unix.Mkfifo(token, 0o600)); err != nil {
		t.Fatal(err)
	}
	a.conn.send(order)
	a.waitForLines(t, "command")
	// A pipe opens for writing without a wait only when somebody reads it.
	var held *os.File
	if !testwait.Holds(waitBound(t), testwait.Poll, func() (reads bool) {
		var err error
		held, err = os.OpenFile(token, os.O_WRONLY|unix.O_NONBLOCK, 0)
		return err == nil
	}) {
		t.Fatalf("the start never read the token of the pod; the launcher's log:\n%s", a.log.String())
	}
	release = func() {
		if err := errors.Join(os.Remove(token), os.WriteFile(token, []byte(loginPodToken), 0o600)); err != nil {
			t.Error(err)
		}
		_ = held.Close()
	}
	t.Cleanup(release)
	a.agent = processesUnder(t, a.launcher)
	return a, release
}

func (a *strayRig) endsInTime(t *testing.T) {
	t.Helper()
	if !testwait.Holds(writersStopWithin, testwait.Poll, func() bool { return len(stillAlive(t, a.agent)) == 0 }) {
		t.Errorf("%s after the order, what the start left is alive: %v", writersStopWithin, stillAlive(t, a.agent))
	}
}

func (a *strayRig) launcherEnds(t *testing.T) {
	t.Helper()
	select {
	case err := <-a.rig.result:
		if err != nil {
			t.Errorf("the launcher ended with %v; its log:\n%s", err, a.log.String())
		}
	case <-time.After(waitBound(t)):
		t.Fatalf("the launcher does not end; its log:\n%s", a.log.String())
	}
}

func TestAStopEndsWhatAStartLeftThatTheDiskHoldsUp(t *testing.T) {
	t.Parallel()
	a, release := heldUpStart(t)
	a.orderStop(strayGeneration, time.Minute)
	a.endsInTime(t)
	release()
	if result, ok := a.conn.reply().(shimwire.LauncherStartResult); !ok || result.OK {
		t.Errorf("the start was answered %#v, want a refusal", result)
	}
	if result := a.stopAnswer(t); !result.OK || !result.ScopeEnded {
		t.Errorf("the stop was answered %#v, want the proof that nothing of the run is left", result)
	}
}

func TestAStopEndsTheCommandThatMakesTheRolesDirectories(t *testing.T) {
	t.Parallel()
	a := newStrayLauncher(t)
	order := a.order("tester", strayGeneration)
	order.TaskScope = true
	bin := filepath.Join(a.rig.root, "bin")
	held := "#!/bin/sh\n" + writer + "\nsetsid /bin/sh -c \"$write\" \"$XDG_STATE_HOME/mkdir\" </dev/null >/dev/null 2>&1 &\nexec sleep 120\n"
	if err := errors.Join(os.MkdirAll(bin, 0o700), execfile.Write(filepath.Join(bin, "mkdir"), []byte(held), 0o700)); err != nil {
		t.Fatal(err)
	}
	order.Env = append(order.Env, "PATH="+bin+":/usr/bin:/bin", "TMPDIR="+filepath.Join(a.state, "tmp"))
	a.conn.send(order)
	a.waitForLines(t, "mkdir")
	a.agent = processesUnder(t, a.launcher)
	a.orderStop(strayGeneration, time.Minute)
	a.endsInTime(t)
	if result, ok := a.conn.reply().(shimwire.LauncherStartResult); !ok || result.OK {
		t.Errorf("the start was answered %#v, want a refusal", result)
	}
	if result := a.stopAnswer(t); !result.OK || !result.ScopeEnded {
		t.Errorf("the stop was answered %#v, want the proof that nothing of the run is left", result)
	}
}

func TestALauncherToldToEndEndsWhatAStartLeftThatTheDiskHoldsUp(t *testing.T) {
	t.Parallel()
	a, release := heldUpStart(t)
	sees := a.blind(t)
	a.rig.cancel()
	time.Sleep(2 * roleEndRetry) // The first tries cannot list the processes.
	sees()
	a.endsInTime(t)
	release()
	a.launcherEnds(t)
}

// TestAProgramThatHasStartedGetsItsTimeBeforeTheSweep gives the order to end while the start is not answered yet, or
// ends the launcher. If it regresses, Oh My Pi is killed while it still stores its conversation, or what a start
// without a program left goes on for as long as Oh My Pi may take.
func TestAProgramThatHasStartedGetsItsTimeBeforeTheSweep(t *testing.T) {
	if !inAnAdopter(t) {
		return
	}
	const (
		installer = `setsid /bin/sh -c 'echo $$ >"$0.new"; mv "$0.new" "$0"; exec sleep 600' "$0" </dev/null >/dev/null 2>&1 &
until [ -e "$0" ]; do sleep 0.01; done`
		program = `trap 'sleep 0.3; kill -0 $(cat "$0") && : >"$1"; exit 0' INT
echo ready; while :; do sleep 0.05; done`
		beforeTheProgram, afterTheProgram = "before the program starts", "after the program started"
	)
	for _, tc := range []struct {
		name, program  string
		stop           bool
		held           string
		grace, atLeast time.Duration
		stored         bool
	}{
		{name: "the launcher ends", program: shimwire.AgentProgramOhMyPi, grace: time.Minute, stored: true},
		{name: "a stop", program: shimwire.AgentProgramOhMyPi, stop: true, grace: time.Minute, stored: true},
		{name: "the disk holds the runner", program: shimwire.AgentProgramOhMyPi, held: afterTheProgram, grace: time.Second, atLeast: time.Second},
		{name: "the disk holds the runner of a program that needs no time", program: shimwire.AgentProgramClaudeCode, held: afterTheProgram, grace: time.Minute},
		{name: "control: the launcher ends before the program starts", program: shimwire.AgentProgramOhMyPi, held: beforeTheProgram, grace: time.Minute},
		{name: "control: a stop before the program starts", program: shimwire.AgentProgramOhMyPi, stop: true, held: beforeTheProgram, grace: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, command, env, dir, active := agentOrder(t)
			command.Agent.Program = tc.program
			env = append(env, "HOME="+t.TempDir(), ompsessions.StorageVariable+"="+ompsessions.SQLStorage)
			active.sessions = "postgres://unused"
			m.cfg.ReapOrphans, m.cfg.StopGrace = true, tc.grace
			if err := m.beginScope(command.Generation); err != nil {
				t.Fatal(err)
			}
			installed, stored := filepath.Join(t.TempDir(), "installed"), filepath.Join(t.TempDir(), "stored")
			reached, release := make(chan struct{}), make(chan struct{})
			heldRunner(m, func(ctx context.Context, host agentrun.Host, _ agentrun.Daemon) error {
				if err := host.Run(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", installer, installed}}); err != nil {
					return err
				}
				if tc.held == beforeTheProgram {
					close(reached)
					<-release
				}
				process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", program, installed, stored}})
				if err != nil {
					return err
				}
				_, err = bufio.NewReader(process).ReadString('\n')
				if tc.held != beforeTheProgram {
					close(reached)
				}
				<-ctx.Done()
				if tc.held == afterTheProgram {
					<-release
				}
				end, done := context.WithTimeout(context.Background(), 20*time.Second)
				defer done()
				return errors.Join(err, process.End(end), process.Close())
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			mark, started := startMark{stopped: make(chan struct{})}, make(chan error, 1)
			go func() { started <- m.startAgentRun(ctx, command, env, dir, active, mark) }()
			if tc.held != beforeTheProgram {
				if err := testwait.Receive(t, "the answer to the start", started); err != nil {
					t.Fatal(err)
				}
				go m.wait(active.cmd, active)
			}
			select {
			case <-reached:
			case err := <-started:
				t.Fatalf("the start was answered before the runner was there: %v", err)
			}
			job := left(t, installed)

			began := time.Now()
			if tc.stop {
				close(mark.stopped)
			} else {
				cancel()
			}
			if !testwait.Holds(ompEnds/2, testwait.Poll, func() bool { return job.gone() == "yes" }) {
				t.Errorf("%s after the order to end, what the installer left still runs", ompEnds/2)
			}
			if took := time.Since(began); took < tc.atLeast {
				t.Errorf("the sweep came %s after the order to end, want it after the %s that the program has", took, tc.atLeast)
			}
			if _, err := os.Stat(stored); (err == nil) != tc.stored {
				t.Errorf("the program stored its conversation before the sweep = %t (%v), want %t", err == nil, err, tc.stored)
			}
			close(release)
			testwait.Receive(t, "the end of the runner", active.runEnded)
			if tc.held == beforeTheProgram {
				if err := testwait.Receive(t, "the answer to the start", started); err == nil {
					t.Error("a program started after the order to end")
				}
				active = nil
			}
			if err := m.end(active, command.Generation, tc.grace); err != nil {
				t.Errorf("the end of the run: %v", err)
			}
		})
	}
}

// installing gives the launcher a start whose installer leaves a writer in a session of its own. The
// installer then runs what comes after it.
func installing(t *testing.T, then string) *strayRig {
	t.Helper()
	a := newStrayLauncher(t)
	order := a.order("tester", strayGeneration)
	order.TaskScope = true
	order.Agent.SkillInstaller = filepath.Join(a.rig.root, "installer")
	if err := execfile.Write(order.Agent.SkillInstaller, []byte("#!/bin/sh\nstate="+a.state+"\n"+writer+
		"\nsetsid /bin/sh -c \"$write\" \"$state/installer\" </dev/null >/dev/null 2>&1 &\n"+then+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	a.conn.send(order)
	a.waitForLines(t, "installer")
	a.agent = processesUnder(t, a.launcher)
	return a
}

// failedStart has the launcher answer a start whose installer failed. When it is unseen, the launcher
// can list no process at that time.
func failedStart(t *testing.T, unseen bool) *strayRig {
	t.Helper()
	a := installing(t, `until [ -e "$state/fail" ]; do sleep 0.05; done; exit 1`)
	if unseen {
		sees := a.blind(t)
		defer sees()
	}
	if err := os.WriteFile(filepath.Join(a.state, "fail"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if result, ok := a.conn.reply().(shimwire.LauncherStartResult); !ok || result.OK {
		t.Fatalf("the start whose installer failed was answered %#v, so this test shows nothing", result)
	}
	alive := stillAlive(t, a.agent)
	if unseen && len(alive) == 0 {
		t.Fatal("the job has ended although the launcher could not see it, so this test shows nothing")
	}
	if !unseen && len(alive) > 0 {
		t.Errorf("the launcher answered that the start failed, and %d of its %d processes are alive: %v", len(alive), len(a.agent), alive)
	}
	return a
}

// TestAPodsLauncherSaysThatAStartThatRanNoProgramHasEnded has the start of a role in a pod fail. No exit
// names that start, and its task waits until the launcher says that nothing of it is left. A run that did
// not ask for the end of its scope gets no such word.
func TestAPodsLauncherSaysThatAStartThatRanNoProgramHasEnded(t *testing.T) {
	t.Parallel()
	const role = "a"
	a := &strayRig{agentLive: newNamespacedAgentLive(t)}
	order := a.order(role, strayGeneration)
	order.TaskScope = true
	order.Agent.SkillInstaller = filepath.Join(a.state, "installer")
	if err := execfile.Write(order.Agent.SkillInstaller, []byte("#!/bin/sh\nstate="+a.state+"\n"+writer+
		"\nsetsid /bin/sh -c \"$write\" \"$state/job\" </dev/null >/dev/null 2>&1 &\nuntil [ -s \"$state/job\" ]; do sleep 0.05; done; exit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if result := a.conn.start(order); result.OK || a.written(t, "job") == 0 {
		t.Fatalf("the start was answered %#v and its installer's job wrote %d bytes, so this test shows nothing", result, a.written(t, "job"))
	}
	result := a.stopResult(t, strayGeneration, time.Second)
	wrote := a.written(t, "job")
	if !result.OK || !result.ScopeEnded {
		t.Errorf("the stop of a start that ran no program was answered %#v, want the word that nothing of it is left", result)
	}
	time.Sleep(time.Second)
	if now := a.written(t, "job"); now != wrote {
		t.Errorf("the job of the failed start wrote %d bytes after the answer to the stop", now-wrote)
	}
	if result := a.conn.start(a.order(role, strayGeneration+1)); !result.OK {
		t.Fatalf("the next start was answered %#v; the launcher's log:\n%s", result, a.log.String())
	}
	if result := a.stopResult(t, strayGeneration+1, time.Second); !result.OK || result.ScopeEnded {
		t.Errorf("the stop of a run without the order to prove its scope was answered %#v, want OK alone", result)
	}
}

// TestTheEndOfAFailedStartNeedsNoFurtherOrder has a start fail when the launcher can see no process. It
// answers that it cannot tell what is left, and the daemon sends nothing more.
func TestTheEndOfAFailedStartNeedsNoFurtherOrder(t *testing.T) {
	t.Parallel()
	failedStart(t, true).endsInTime(t)
}

// TestAStartAfterAnOwedEndLives starts the next run at once after a start whose end the launcher still
// owes. The launcher looks again a second later, and must not end the next run then.
func TestAStartAfterAnOwedEndLives(t *testing.T) {
	t.Parallel()
	a := failedStart(t, true)
	a.start(t, "tester", strayGeneration+1)
	if alive := stillAlive(t, a.agent); len(alive) > 0 {
		t.Errorf("the next run has started, and %d of the %d processes of the last one are alive: %v", len(alive), len(a.agent), alive)
	}
	conversation := a.conversation(t)
	time.Sleep(4 * roleEndRetry) // An end that is still owed would come by then.
	if answer, ok := a.prompt(t, strayGeneration+1, conversation, "are you still there").(launcherwire.TurnStarted); !ok {
		t.Errorf("some seconds after its start the next run answered %#v, want a started turn", answer)
	}
}

// TestNothingThatARunLeftOutlivesTheWordThatItEnded has each way in which a run leaves a process
// behind, against each way in which the launcher says that nothing of the run is left.
func TestNothingThatARunLeftOutlivesTheWordThatItEnded(t *testing.T) {
	t.Parallel()
	const underWay = "a job of a start that is under way"
	left := map[string]func(*testing.T) *strayRig{
		underWay:            func(t *testing.T) *strayRig { return installing(t, "exec sleep 120") },
		"jobs of the agent": func(t *testing.T) *strayRig { return newStrayRig(t) },
		"a job of a command of the run": func(t *testing.T) *strayRig {
			a := newStrayRig(t, loggedIn(t, false))
			a.conversation(t)
			a.conn.send(shimwire.AgentSecretsEnrollment{ID: "enroll", Generation: strayGeneration, EnrollmentID: "enrollment"})
			if got, ok := a.conn.reply().(shimwire.AgentSecretsEnrollmentResult); !ok || !got.OK {
				t.Fatalf("the enrollment was answered %#v", got)
			}
			a.waitForLines(t, "command")
			a.agent = processesUnder(t, a.launcher)
			return a
		},
		"jobs of an agent whose program was killed": func(t *testing.T) *strayRig {
			a := newStrayRig(t)
			a.conversation(t)
			if err := syscall.Kill(a.conn.latest.Child.PID, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			return a
		},
		"jobs of a program that is no agent": func(t *testing.T) *strayRig {
			return newStrayRig(t, func(_ *strayRig, order *shimwire.LauncherStart) {
				order.Agent = nil
				order.Argv = []string{"/bin/sh", "-c", strays, "sh", "sleep", "120"}
			})
		},
		"a job of a start that failed":         func(t *testing.T) *strayRig { return failedStart(t, false) },
		"a job of a start that failed, unseen": func(t *testing.T) *strayRig { return failedStart(t, true) },
	}
	const nextStart = "the next start"
	said := map[string]func(*testing.T, *strayRig){
		"a stop": func(t *testing.T, a *strayRig) {
			for range 2 {
				if result := a.stopResult(t, strayGeneration, time.Minute); !result.OK || !result.ScopeEnded {
					t.Errorf("the stop was answered %#v, want the proof that nothing of the run is left; the launcher's log:\n%s", result, a.log.String())
				}
				if alive := stillAlive(t, a.agent); len(alive) > 0 {
					t.Errorf("the launcher answered that the run has ended, and %d of its %d processes are alive: %v", len(alive), len(a.agent), alive)
				}
			}
			if result := a.stopResult(t, strayGeneration+1, time.Minute); !result.OK || !result.ScopeEnded {
				t.Errorf("the stop of a run whose start never came was answered %#v, want the proof that nothing of it is left", result)
			}
		},
		nextStart: func(t *testing.T, a *strayRig) {
			if child := a.conn.latest.Child; child != nil && child.Generation == strayGeneration {
				_ = syscall.Kill(child.PID, syscall.SIGKILL)
				exit := a.conn.awaitExit(strayGeneration)
				if alive := stillAlive(t, a.agent); !exit.ScopeEnded || len(alive) > 0 {
					t.Errorf("the end of the run was told as %+v, want the proof that nothing of it is left; alive: %v", exit, alive)
				}
			}
			a.start(t, "tester", strayGeneration+1)
			if alive := stillAlive(t, a.agent); len(alive) > 0 {
				t.Errorf("the next run has started, and %d of the %d processes of the last one are alive: %v", len(alive), len(a.agent), alive)
			}
			a.conversation(t)
			if result := a.stopResult(t, strayGeneration, time.Minute); !result.OK || !result.ScopeEnded {
				t.Errorf("the late stop of the last run was answered %#v, want the proof that nothing of it is left", result)
			}
			if child := a.conn.latest.Child; child == nil || !stillRuns(t, child.PID) {
				t.Errorf("after the late stop of the last run the launcher tells the child %+v, want the running agent of the next one", child)
			}
		},
		"the end of the launcher": func(t *testing.T, a *strayRig) {
			a.rig.cancel()
			if err := testwait.Receive(t, "the end of the launcher", a.rig.result); err != nil {
				t.Errorf("the launcher ended with %v; its log:\n%s", err, a.log.String())
			}
			if alive := stillAlive(t, a.agent); len(alive) > 0 {
				t.Errorf("the launcher has ended, and %d of the %d processes of its run are alive: %v", len(alive), len(a.agent), alive)
			}
		},
	}
	for what, leave := range left {
		for word, say := range said {
			if what == underWay && word == nextStart {
				continue // The launcher reads the next start only when it has answered this one.
			}
			t.Run(what+", "+word, func(t *testing.T) {
				t.Parallel()
				a := leave(t)
				if len(a.agent) == 0 {
					t.Fatal("the run had no process, so this test shows nothing")
				}
				say(t, a)
			})
		}
	}
}

func TestAStopProvesNoEndWhileACommandIsStillToStart(t *testing.T) {
	t.Parallel()
	noEndWhileACommandIsStillToStart(t,
		func(a *strayRig) { a.orderStop(strayGeneration, time.Minute) },
		func(a *strayRig) bool { return a.stopResult(t, strayGeneration, time.Second).ScopeEnded })
}

// The launcher tells this end by itself, and no stop looks again after it.
func TestAProgramThatEndsProvesNoEndWhileACommandIsStillToStart(t *testing.T) {
	t.Parallel()
	noEndWhileACommandIsStillToStart(t,
		func(a *strayRig) { _ = syscall.Kill(a.conn.latest.Child.PID, syscall.SIGKILL) },
		func(a *strayRig) bool {
			for !a.conn.awaitExit(strayGeneration).ScopeEnded {
				a.conn.next()
			}
			return true
		})
}

// noEndWhileACommandIsStillToStart holds the start of a command of the run in the kernel, as a disk
// does that does not give the command's file: a lease on the file, which breaks after 45 seconds. The
// command starts after the run was ended by end, and leaves a writer. ended reports the launcher's word
// that nothing of the run is left.
// A stopped launcher thread proves that group stop has begun even while the thread in vfork waits.
func noEndWhileACommandIsStillToStart(t *testing.T, end func(*strayRig), ended func(*strayRig) bool) {
	t.Helper()
	a := newStrayRig(t, loggedIn(t, false))
	a.conversation(t)
	file, err := os.Open(filepath.Join(a.rig.root, "bin", agentSecretsBinary))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	fdinfo := filepath.Join("/proc/self/fdinfo", strconv.FormatUint(uint64(file.Fd()), 10))
	leaseBreaking := func() bool {
		info, err := os.ReadFile(fdinfo)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(info), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 5 && fields[0] == "lock:" && fields[2] == "LEASE" && fields[3] == "BREAKING" && fields[4] == "READ" {
				return true
			}
		}
		return false
	}
	if _, err := unix.FcntlInt(file.Fd(), unix.F_SETLEASE, unix.F_WRLCK); err != nil {
		t.Skipf("this kernel gives no lease on a file (%v), so nothing here can hold the start of a command", err)
	}
	// Go keeps one processor for a start until it is over, and its garbage collection waits for that too.
	// So the launcher can stand still from here on, and the test waits for none of its answers.
	held := time.Now()
	a.conn.send(shimwire.AgentSecretsEnrollment{ID: "enroll", Generation: strayGeneration, EnrollmentID: "enrollment"})
	if !testwait.Holds(waitBound(t), testwait.Poll, leaseBreaking) {
		t.Fatalf("the renewer never waited to open the leased executable; the launcher's log:\n%s", a.log.String())
	}
	for key, process := range a.agent {
		if len(process.Args) > 3 && strings.HasSuffix(process.Args[3], "/orphan") {
			_ = syscall.Kill(key.pid, syscall.SIGKILL)
		}
	}
	end(a)
	time.Sleep(agentEndBound + time.Second)
	tasks := filepath.Join("/proc", strconv.Itoa(a.launcher), "task")
	threads, err := procPIDs(tasks)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(a.launcher, syscall.SIGCONT) })
	for _, tid := range threads {
		if err := unix.Tgkill(a.launcher, tid, unix.SIGSTOP); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("stop launcher thread %d: %v", tid, err)
		}
	}
	if !testwait.Holds(writersStopWithin, testwait.Poll, func() bool {
		return slices.ContainsFunc(threads, func(tid int) bool {
			state, _, _, ok := statStateParentAndGroup(tasks, tid)
			return ok && state == "T"
		})
	}) {
		t.Fatalf("no launcher thread stopped while the command waited on the lease:\n%s", a.log.String())
	}
	if took := time.Since(held); took > 44*time.Second {
		t.Fatalf("%s went by, and the kernel breaks the lease after 45 seconds, so the command can have started and this test shows nothing", took)
	}
	if written := a.written(t, "command"); !leaseBreaking() || written != 0 {
		t.Fatalf("the renewer was no longer blocked on the executable when the launcher stopped (writer output %d bytes):\n%s", written, a.log.String())
	}
	if _, err := unix.FcntlInt(file.Fd(), unix.F_SETLEASE, unix.F_UNLCK); err != nil {
		t.Fatal(err)
	}
	a.waitForLines(t, "command")
	maps.Copy(a.agent, processesUnder(t, a.launcher))
	if err := syscall.Kill(a.launcher, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return ended(a) }) {
		t.Fatalf("the launcher never told that nothing of the run is left; the launcher's log:\n%s", a.log.String())
	}
	if alive := stillAlive(t, a.agent); len(alive) > 0 {
		t.Errorf("the launcher told that the run has ended, and what its command left is alive: %v", alive)
	}
}

// TestANumberGivenAgainNamesNoProcessOfTheRun makes the state after the kernel gave the number of an
// ended process to a new one: the number is the same and the start time is another.
func TestANumberGivenAgainNamesNoProcessOfTheRun(t *testing.T) {
	t.Parallel()
	g := &pidGuard{}
	helper := exec.Command("/bin/sleep", "60")
	pid, err := g.start(helper)
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- helper.Wait() }()
	t.Cleanup(func() { _ = helper.Process.Kill() })
	command := exec.Command("/bin/sleep", "60")
	ofTheRun, err := g.startOfRun(command)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = command.Process.Kill(), command.Wait() })
	look := func(pid int) (descendant, bool) {
		t.Helper()
		left, err := g.below()
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(left, func(d descendant) bool { return d.pid == pid })
		if at < 0 {
			return descendant{}, false
		}
		return left[at], true
	}
	if _, listed := look(pid); listed {
		t.Fatal("a process that the launcher holds for itself is listed as one of the run")
	}
	if _, listed := look(ofTheRun); !listed {
		t.Fatal("a command of the run is spared as if the launcher held it for itself")
	}
	g.began[pid]--
	process, listed := look(pid)
	if !listed {
		t.Fatal("a process of the run that got the number of an ended command is spared")
	}

	before := process
	before.start--
	if err := killListed(before); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		t.Fatalf("the kill of an ended process hit the one that got its number: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := killListed(process); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the end of the process that was listed", ended)
}

// stillRuns says whether the process still runs. One that ended and was not collected does not.
func stillRuns(t *testing.T, pid int) bool {
	t.Helper()
	state, _, _, _, ok, err := readStat("/proc", pid)
	if err != nil {
		t.Fatal(err)
	}
	return ok && state != "Z"
}

// TestAProcessThatIsNotBelowTheLauncherIsNotKilled gives the kill a process that a look listed by
// mistake: a number that was given again between two reads can put a stranger below the launcher.
func TestAProcessThatIsNotBelowTheLauncherIsNotKilled(t *testing.T) {
	t.Parallel()
	printed, err := exec.Command("/bin/sh", "-c", "sleep 60 </dev/null >/dev/null 2>&1 & echo $!").Output()
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := strconv.Atoi(strings.TrimSpace(string(printed)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(stranger, syscall.SIGKILL) })
	_, parent, _, start, ok, err := readStat("/proc", stranger)
	if err != nil || !ok || parent == os.Getpid() {
		t.Fatalf("the process %d has the parent %d (%t, %v), want one outside this process", stranger, parent, ok, err)
	}
	if err := killListed(descendant{pid: stranger, parent: os.Getpid(), depth: 1, start: start, live: true}); err != nil {
		t.Error(err)
	}
	time.Sleep(300 * time.Millisecond)
	if !stillRuns(t, stranger) {
		t.Error("the end of a run killed a process that is not below the launcher")
	}
}

const adopterEnv = "LAUNCHER_TEST_ADOPTER"

func init() { helperChildVariables = append(helperChildVariables, adopterEnv) }

// inAnAdopter runs the test in a process of its own that adopts orphans, as the end of a run kills
// everything below its process. It says whether this is that process.
func inAnAdopter(t *testing.T) bool {
	t.Helper()
	if os.Getenv(adopterEnv) != "" {
		if err := adoptOrphans(); err != nil {
			t.Fatal(err)
		}
		return true
	}
	t.Parallel()
	adopter := exec.Command(ownExecutable(t), reentry(t, t.Name())...)
	adopter.Env = append(os.Environ(), adopterEnv+"=1")
	if said, err := adopter.CombinedOutput(); err != nil {
		t.Fatalf("%v:\n%s", err, said)
	}
	return false
}

// adoptedRun is a run whose program is about to end.
func adoptedRun(t *testing.T) (*manager, *exec.Cmd, *child) {
	t.Helper()
	m := commandManager(t)
	m.private, m.guard, m.cfg.ReapOrphans, m.scope = t.TempDir(), &pidGuard{}, true, strayGeneration
	program := exec.Command(trueCommand)
	if err := program.Start(); err != nil {
		t.Fatal(err)
	}
	m.child = &child{generation: strayGeneration, pid: program.Process.Pid, process: program.Process, dir: t.TempDir(), taskScope: true,
		unproven: make(chan struct{}), done: make(chan struct{})}
	return m, program, m.child
}

// TestACommandThatWasCancelledDoesNotStart cancels a command between the order for it and its start.
func TestACommandThatWasCancelledDoesNotStart(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	m.guard = &pidGuard{}
	m.guard.mu.Lock() // The command cannot start before the test has cancelled it.
	ended := make(chan error, 1)
	go func() {
		ended <- m.Run(context.Background(), roleCommand{Generation: strayGeneration, Argv: []string{"/bin/sleep", "60"}})
	}()
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return m.holdsCommands() == 1 }) {
		t.Fatal("the launcher holds no command, so this test shows nothing")
	}
	m.cancelRoleCommands(strayGeneration)
	m.guard.mu.Unlock()
	// The launcher names the start in its error only when the start itself did not happen.
	if err := testwait.Receive(t, "the end of the command", ended); err == nil || !strings.HasPrefix(err.Error(), "start ") {
		t.Errorf("the command ended with %v, want that it was not started", err)
	}
}

// TestTheLateEndOfAnOldRunLeavesTheNextRunAlone has the runner of a run come back from a disk that
// held it, when the run is over and the launcher has the next one.
func TestTheLateEndOfAnOldRunLeavesTheNextRunAlone(t *testing.T) {
	if !inAnAdopter(t) {
		return
	}
	m, program, old := adoptedRun(t)
	m.wait(program, old)
	if err := m.beginScope(strayGeneration + 1); err != nil {
		t.Fatal(err)
	}
	next := exec.Command("/bin/sleep", "60")
	if err := next.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = next.Process.Kill(), next.Wait() })
	if err := (&agentProcess{m: m, active: old}).End(t.Context()); err != nil {
		t.Errorf("the end of a run that is over: %v", err)
	}
	if !stillRuns(t, next.Process.Pid) {
		t.Error("the end of the old run killed the next run")
	}
}

// TestAStartGivenAgainHasTheCommandsOfItsRun has the daemon give a start again with its generation, as
// it does when its connection ended before the program started, and then an older one.
func TestAStartGivenAgainHasTheCommandsOfItsRun(t *testing.T) {
	if !inAnAdopter(t) {
		return
	}
	m, program, _ := adoptedRun(t)
	if err := program.Wait(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := m.beginScope(strayGeneration); err != nil {
			t.Fatal(err)
		}
		if err := m.Run(t.Context(), roleCommand{Generation: strayGeneration, Argv: []string{trueCommand}}); err != nil {
			t.Errorf("a command of the run: %v", err)
		}
		if err := m.endScope(strayGeneration); err != nil {
			t.Fatal(err)
		}
		if err := m.Run(t.Context(), roleCommand{Generation: strayGeneration, Argv: []string{trueCommand}}); !errors.Is(err, errCommandsEnded) {
			t.Errorf("a command of the run after its end: %v, want that it does not start", err)
		}
	}
	if err := m.beginScope(strayGeneration - 1); err == nil {
		t.Error("an older run began after a newer one, so a late end of the newer one would end it")
	}
}

func TestAStopGoesOnWhenItsConnectionDrops(t *testing.T) {
	t.Parallel()
	a := newStrayRig(t)
	conversation := a.conversation(t)
	if answer, ok := a.prompt(t, strayGeneration, conversation, agentruntest.Hold).(launcherwire.TurnStarted); !ok {
		t.Fatalf("the agent's socket answered %#v, want a started turn", answer)
	}
	a.orderStop(strayGeneration, time.Minute)
	for {
		// The stop is not done before the daemon has taken the end of the turn.
		if _, ended := a.conn.next().(shimwire.LauncherTurnEnded); ended {
			break
		}
	}
	a.rig.dropConnection()
	a.rig.accept()
	a.conn = a.rig.roleConn
	if !testwait.Holds(writersStopWithin, testwait.Poll, func() bool { return len(stillAlive(t, a.agent)) == 0 }) {
		t.Errorf("%s after the connection came back, processes of the agent are alive: %v", writersStopWithin, stillAlive(t, a.agent))
	}
	if result := a.stopResult(t, strayGeneration, time.Minute); !result.OK || !result.ScopeEnded {
		t.Errorf("the same order on the new connection was answered %#v, want the proof that nothing of the run is left", result)
	}
}

func TestTheEndOfAnAdoptedRunSignalsNoGroupByItsNumber(t *testing.T) {
	if !inAnAdopter(t) {
		return
	}
	for _, endRun := range []context.CancelFunc{func() {}, nil} {
		m, program, active := adoptedRun(t)
		active.endRun = endRun
		m.signal = func(pid int, sig syscall.Signal) error {
			t.Errorf("signal %d went to the group %d, a number that another agent can have once this program is reaped; the run is an agent's: %t", sig, pid, endRun != nil)
			return nil
		}
		go m.wait(program, active)
		if err := m.endGeneration(active, 0); err != nil {
			t.Error(err)
		}
	}
}

func TestALateStopOfAnOlderRunLeavesTheNewerAgentAlone(t *testing.T) {
	t.Parallel()
	a := newAgentLive(t)
	a.start(t, "tester", 7)
	a.conversation(t)
	if err := syscall.Kill(a.conn.latest.Child.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	a.conn.awaitExit(7)
	a.start(t, "tester", 8)
	conversation := a.conversation(t)
	if result := a.stopResult(t, 7, time.Second); !result.OK {
		t.Errorf("the stop of a run that ended before the present one started was answered %q, want that nothing of it is left", result.Error)
	}
	if answer, ok := a.prompt(t, 8, conversation, "are you still there").(launcherwire.TurnStarted); !ok {
		t.Fatalf("after the late stop the newer agent answered %#v, want a started turn", answer)
	}
	if ended := a.turnEnd(t); ended.End.Reason != "completed" {
		t.Errorf("the turn of the newer agent ended as %q, want completed", ended.End.Reason)
	}
	if result := a.stopResult(t, 8, time.Minute); !result.OK {
		t.Errorf("the stop of the newer run was answered %q", result.Error)
	}
}
