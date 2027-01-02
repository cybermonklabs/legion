package launcher

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

// A spaceRig is a launcher that runs its role as in a microVM: in a user namespace, which is all that
// leads to the processes of the role. The program itself stands in for role-init.
type spaceRig struct {
	m   *manager
	log *lockedBuffer
}

// newSpaceRig returns nil once the test has run in a process of its own (inAnAdopter), which gets the
// orphans of the role as the launcher does.
func newSpaceRig(t *testing.T) *spaceRig {
	t.Helper()
	requireRoleNamespaces(t)
	requireNamespaceParents(t)
	if !inAnAdopter(t) {
		return nil
	}
	log := &lockedBuffer{}
	m := &manager{role: "tester", namespaced: true, private: t.TempDir(), guard: &pidGuard{},
		log: &roleLog{stdout: log, stderr: log}, requests: map[string]request{},
		cfg: Config{RolesDir: t.TempDir(), MicroVM: true, StopGrace: time.Second,
			roleInitLaunch: func(cfg RoleInitConfig) ([]string, []string, error) { return cfg.Argv, nil, nil }}}
	_, m.stderr = m.log.writers("tester")
	return &spaceRig{m: m, log: log}
}

func (r *spaceRig) start(generation uint64, argv ...string) shimwire.LauncherStartResult {
	return r.m.start(context.Background(), shimwire.LauncherStart{ID: "start-" + strconv.FormatUint(generation, 10), Generation: generation,
		TaskScope: true, Argv: argv}, startMark{received: time.Now()})
}

func (r *spaceRig) stop(generation uint64) shimwire.LauncherStopResult {
	return r.m.stop(shimwire.LauncherStop{ID: "stop-" + strconv.FormatUint(generation, 10), Generation: generation, GraceMs: 200, ProveScope: true})
}

// leaves is a program that starts a process in the background, says its number in file and goes on.
func leaves(file string) []string {
	return []string{"/bin/sh", "-c", `sleep 600 </dev/null >/dev/null 2>&1 3>&- &
echo $! > "$1.new"; mv "$1.new" "$1"; exec sleep 600`, "sh", file}
}

// left waits for the process that leaves started.
func left(t *testing.T, file string) pidfdWatch {
	t.Helper()
	if !awaitPath(file, nil, time.Now().Add(waitBound(t))) {
		t.Fatal("the program started no process, so this test shows nothing")
	}
	said, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(said)))
	if err != nil {
		t.Fatal(err)
	}
	watch, err := watchProcesses(map[string]int{"left": pid})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(watch.close)
	return watch
}

// passes is a program that leaves a job in which each process starts the next one and exits. It makes a
// file with the ending .on once it runs, and goes on for as long as the other file is there. A process
// lives for some milliseconds.
func passes(file string) []string {
	return []string{"/bin/sh", "-c", `goes=$1; export goes
/bin/sh -c ': > "$goes.on"; f() { i=0; while [ $i -lt 1000 ]; do i=$((i+1)); done; [ -e "$goes" ] && f & }; f' </dev/null >/dev/null 2>&1 3>&-
exec sleep 600`, "sh", file}
}

// TestAJobThatPassesFromProcessToProcessDoesNotOutliveTheWordThatItEnded has a look at the list of
// processes find the one it reads gone, and the next one was not there yet when the list was made.
func TestAJobThatPassesFromProcessToProcessDoesNotOutliveTheWordThatItEnded(t *testing.T) {
	r := newSpaceRig(t)
	if r == nil {
		return
	}
	died := make(chan os.Signal, 1)
	signal.Notify(died, syscall.SIGCHLD)
	defer signal.Stop(died)
	go reapOrphans(t.Context(), died, []*manager{r.m}, r.m.guard)
	goes := filepath.Join(t.TempDir(), "goes")
	anyLeft := func() bool {
		listed, err := roleDescendants(os.Getpid())
		return err != nil || slices.ContainsFunc(listed, func(process descendant) bool { return process.live })
	}
	runs := func() error {
		if !awaitPath(goes+".on", nil, time.Now().Add(waitBound(t))) {
			return errors.New("the job does not run, so this round shows nothing")
		}
		time.Sleep(40 * time.Millisecond)
		return os.Remove(goes + ".on")
	}
	const rounds = 20
	generation := uint64(0)
	for whose, start := range map[string]func() error{
		"the agent": func() error {
			if started := r.start(generation, passes(goes)...); !started.OK {
				return errors.New(started.Error)
			}
			return runs()
		},
		"a command of the run": func() error {
			if started := r.start(generation, "/bin/sleep", "600"); !started.OK {
				return errors.New(started.Error)
			}
			ctx, cancel := context.WithCancel(t.Context())
			ran := make(chan error, 1)
			go func() {
				defer cancel()
				ran <- runs()
			}()
			if err := r.m.Run(ctx, roleCommand{Generation: generation, Argv: passes(goes)}); err == nil {
				return errors.New("the command ended by itself")
			}
			return <-ran
		},
	} {
		outlived := 0
		for range rounds {
			generation++
			if err := os.WriteFile(goes, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := start(); err != nil {
				t.Fatalf("%v; the log:\n%s", err, r.log.String())
			}
			// The daemon gives a stop again until it has the proof, as here.
			if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return r.stop(generation).ScopeEnded }) {
				t.Fatalf("the stop never got the proof; the log:\n%s", r.log.String())
			}
			if testwait.Holds(200*time.Millisecond, time.Millisecond, anyLeft) {
				outlived++
			}
			if err := os.Remove(goes); err != nil {
				t.Fatal(err)
			}
			if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return !anyLeft() }) {
				t.Fatal("the job does not end by itself")
			}
		}
		t.Logf("a job of %s: %d rounds, it outlived %d", whose, rounds, outlived)
		if outlived > 0 {
			t.Errorf("a job of %s went on in %d of %d rounds after the word that nothing is left", whose, outlived, rounds)
		}
	}
}

// TestAFailedLookLosesNothingThatACommandLeft ends a command when the launcher can open no file, so it
// can list no process. Once it can again, the stop of the run still has to end what the command left.
func TestAFailedLookLosesNothingThatACommandLeft(t *testing.T) {
	r := newSpaceRig(t)
	if r == nil {
		return
	}
	if started := r.start(1, "/bin/sleep", "600"); !started.OK {
		t.Fatalf("start = %+v; the log:\n%s", started, r.log.String())
	}
	agent, err := watchProcesses(map[string]int{"agent": r.m.child.pid})
	if err != nil {
		t.Fatal(err)
	}
	defer agent.close()
	file := filepath.Join(t.TempDir(), "left")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- r.m.Run(ctx, roleCommand{Generation: 1, Argv: leaves(file)}) }()
	job := left(t, file)
	t.Cleanup(func() {
		stopped := r.stop(1)
		if gone := job.gone(); !stopped.OK || !stopped.ScopeEnded || gone != "yes" {
			t.Errorf("the stop of the run was answered %+v, and what its command left is gone: %s, want the proof and yes", stopped, gone)
		}
	})
	r.m.mu.Lock()
	agentSpace := r.m.child.space
	agentHeld := agentSpace != nil && r.m.spaces[agentSpace] && agentSpace.user != nil
	var commandSpace *roleSpace
	for space := range r.m.spaces {
		if space != agentSpace && space.user != nil {
			commandSpace = space
		}
	}
	held := len(r.m.spaces)
	r.m.mu.Unlock()
	if held != 2 || !agentHeld || commandSpace == nil {
		t.Fatalf("before lowering the file limit: %d namespaces, agent held %t, command held %t, want both held", held, agentHeld, commandSpace != nil)
	}
	var files syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &files); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: 0, Max: files.Max}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Setrlimit(syscall.RLIMIT_NOFILE, &files) }()
	r.m.mu.Lock()
	_, lookErr := r.m.guard.within([]*roleSpace{commandSpace})
	r.m.mu.Unlock()
	cancel()
	err = testwait.Receive(t, "the end of the command", ended)
	alive, agentAlive := job.alive(), agent.alive()
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &files); err != nil {
		t.Fatal(err)
	}
	var pathErr *os.PathError
	if !errors.Is(lookErr, syscall.EMFILE) || !errors.As(lookErr, &pathErr) || pathErr.Path != "/proc" {
		t.Fatalf("look for the command's processes returned %v, want EMFILE from /proc", lookErr)
	}
	if err == nil || alive != "yes" {
		t.Fatalf("the command ended with %v and what it left is alive: %s, want an error and yes: the case needs both", err, alive)
	}
	if agentAlive != "yes" {
		t.Errorf("the agent is alive after the end of the command: %s, want yes", agentAlive)
	}
}

// TestACommandThatRoleInitEndedHoldsNothingWhenTheLookFails has a command whose role-init says with its
// exit that nothing of it is left. A launcher that cannot look keeps no hold on it: with one, a lasting
// fault in the look would let no stop be proven and no next start in.
func TestACommandThatRoleInitEndedHoldsNothingWhenTheLookFails(t *testing.T) {
	r := newSpaceRig(t)
	if r == nil {
		return
	}
	if started := r.start(1, "/bin/sleep", "600"); !started.OK {
		t.Fatalf("start = %+v; the log:\n%s", started, r.log.String())
	}
	goes := filepath.Join(t.TempDir(), "goes")
	ended := make(chan error, 1)
	go func() {
		ended <- r.m.Run(t.Context(), roleCommand{Generation: 1, Argv: []string{"/bin/sh", "-c",
			`: > "$1"; while [ -e "$1" ]; do sleep 0.01; done; echo 0 >&3`, "sh", goes}})
	}()
	if !awaitPath(goes, nil, time.Now().Add(waitBound(t))) {
		t.Fatal("the command does not run, so this test shows nothing")
	}
	r.m.mu.Lock()
	heldBefore := 0
	for space := range r.m.spaces {
		if space.user != nil {
			heldBefore++
		}
	}
	r.m.mu.Unlock()
	if heldBefore != 2 {
		t.Fatalf("the launcher holds %d namespaces before lowering the file limit, want the agent's and the command's", heldBefore)
	}
	var files syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &files); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: 0, Max: files.Max}); err != nil {
		t.Fatal(err)
	}
	removed := os.Remove(goes)
	err := testwait.Receive(t, "the end of the command", ended)
	_, blind := procPIDs("/proc")
	r.m.mu.Lock()
	held := len(r.m.spaces)
	r.m.mu.Unlock()
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &files); err != nil {
		t.Fatal(err)
	}
	if removed != nil || blind == nil {
		t.Fatalf("the command was told to end: %v, and the launcher cannot look: %v, want nil and an error: the case needs both", removed, blind)
	}
	if err != nil || held != 1 {
		t.Errorf("the command ended with %v, and the launcher holds %d namespaces, want no error and that of the agent alone", err, held)
	}
	if stopped := r.stop(1); !stopped.ScopeEnded {
		t.Errorf("the stop of the run was answered %+v, want the proof", stopped)
	}
}

// TestACommandWhoseNamespaceIsNotHeldIsNotForgotten has a command of the run in whose namespace the
// launcher gets no hold until later.
func TestACommandWhoseNamespaceIsNotHeldIsNotForgotten(t *testing.T) {
	r := newSpaceRig(t)
	if r == nil {
		return
	}
	file := filepath.Join(t.TempDir(), "left")
	var job pidfdWatch
	open := holdRoleNamespace
	defer func() { holdRoleNamespace = open }()
	var refuse atomic.Bool
	refuse.Store(true)
	holdRoleNamespace = func(roleInit int) (*os.File, error) {
		if !refuse.Load() {
			return open(roleInit)
		}
		if job == nil {
			job = left(t, file)
		}
		return nil, syscall.EMFILE
	}
	if err := r.m.beginScope(1); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Run(t.Context(), roleCommand{Generation: 1, Argv: leaves(file)}); !errors.Is(err, syscall.EMFILE) || !errors.Is(err, errCommandLeft) {
		t.Errorf("the command ended with %v, want that its namespace was not held and that it is left", err)
	}
	stopped, next := r.stop(1), r.start(2, "/bin/sleep", "600")
	if alive := job.alive(); alive == "yes" && (stopped.OK || next.OK) {
		t.Errorf("what the command left still runs, and the stop was answered %+v and the next start %+v, want both refused", stopped, next)
	}
	refuse.Store(false)
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return r.stop(1).ScopeEnded }) {
		t.Errorf("the same stop, given again, never got the proof; the log:\n%s", r.log.String())
	}
	if gone := job.gone(); gone != "yes" {
		t.Errorf("what the command left is gone: %s, want yes", gone)
	}
}

// A command beside the agent runs in no namespace of the role, so the look there finds nothing of it. The
// kernel can hold it for longer than the launcher waits after the kill.
func TestAMicroVMProvesNoEndWhileACommandBesideTheAgentIsLeft(t *testing.T) {
	r := newSpaceRig(t)
	if r == nil {
		return
	}
	ends := filepath.Join(t.TempDir(), "ends")
	if started := r.start(1, "/bin/sh", "-c", `until [ -e "$1" ]; do sleep 0.05; done`, "sh", ends); !started.OK {
		t.Fatal(started.Error)
	}
	ctx, cancel := context.WithCancel(t.Context())
	hold, err := r.m.holdRoleCommand(1, cancel)
	if err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	go func() {
		defer r.m.releaseRoleCommand(hold)
		_ = r.m.awaitRoleCommand(ctx, roleCommand{Argv: []string{"beside"}}, func() error { <-gone; return nil }, func() {})
	}()
	if err := os.WriteFile(ends, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	exit := testwait.Until(t, "the launcher's word on the end of the agent", func() (shimwire.LauncherExit, bool) {
		r.m.mu.Lock()
		defer r.m.mu.Unlock()
		if r.m.lastExit == nil {
			return shimwire.LauncherExit{}, false
		}
		return *r.m.lastExit, true
	})
	if exit.ScopeEnded {
		t.Errorf("the launcher told %+v while a command of the run was left", exit)
	}
	if stopped := r.stop(1); stopped.OK {
		t.Errorf("a stop was answered %+v while a command of the run was left", stopped)
	}
	close(gone)
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return r.stop(1).ScopeEnded }) {
		t.Errorf("the same stop, given again, never got the proof; the log:\n%s", r.log.String())
	}
}

// The launcher gets the orphans of a program beside the agent, and at its own end nothing else takes them away.
func TestAProgramBesideTheAgentWithChildrenEndsWithTheLauncher(t *testing.T) {
	if !inAnAdopter(t) {
		return
	}
	m, up := agentManager(t), filepath.Join(t.TempDir(), "up")
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() {
		ended <- m.runInGroup(ctx, roleCommand{Argv: []string{"/bin/sh", "-c", `sleep 600 & : >"$0"; wait`, up}})
	}()
	if !untilFile(t, up) {
		t.Fatal("the program never started")
	}
	cancel()
	if err := testwait.Receive(t, "the end of the program and its child", ended); !errors.Is(err, context.Canceled) {
		t.Errorf("the program ended with %v, want %v", err, context.Canceled)
	}
}

// TestTheEndOfAStartThatRanNoProgramIsProven has a start that fails before there is a program, and so
// before there is an exit that could name its generation.
func TestTheEndOfAStartThatRanNoProgramIsProven(t *testing.T) {
	r := newSpaceRig(t)
	if r == nil {
		return
	}
	r.m.cfg.roleInitLaunch = func(RoleInitConfig) ([]string, []string, error) { return nil, nil, exec.ErrNotFound }
	if started := r.start(1, "/bin/sleep", "600"); started.OK {
		t.Fatalf("start = %+v, want it refused", started)
	}
	if stopped := r.stop(1); !stopped.OK || !stopped.ScopeEnded {
		t.Errorf("the stop was answered %+v, want the proof that nothing of the run is left", stopped)
	}
}

// The number of a group that is gone can be given to another process at any time. The wait for the end of a
// program must not take that process and its group for what the program left.
func TestAProcessWithTheNumberOfAGroupThatIsGoneIsNotWhatTheGroupLeft(t *testing.T) {
	if !inAnAdopter(t) {
		return
	}
	start := func(argv ...string) (*exec.Cmd, int) {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd, cmd.Process.Pid
	}
	other, number := start("/bin/sleep", "600")
	if groupLeft(number) {
		t.Errorf("process %d has the number of the group, and the group counts as left", number)
	}
	_ = other.Process.Kill()
	_ = other.Wait()

	first, group := start("/bin/sh", "-c", "sleep 600 &")
	if err := first.Wait(); err != nil {
		t.Fatal(err)
	}
	if !groupLeft(group) {
		t.Error("the first process ended, its child runs, and the group does not count as left")
	}
	_ = syscall.Kill(-group, syscall.SIGKILL)
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		_, _ = syscall.Wait4(-group, nil, syscall.WNOHANG, nil)
		return !groupLeft(group)
	}) {
		t.Error("the child was killed and taken, and the group still counts as left")
	}
}

// The kernel can hold a process for longer than the launcher waits after the kill. The test does the
// same to the launcher: it holds the line open over which the command's first process says its end.
func TestAStopProvesNoEndWhileACommandOfTheStartIsLeft(t *testing.T) {
	t.Parallel()
	for name, program := range map[string]bool{"of a start that ran no program": false, "beside the program": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRoleCommandRig(t)
			run := r.m.Run
			if program {
				r.m.private = filepath.Join(r.cover.RolesDir, r.role, RolePrivateDir)
				if result := r.m.start(context.Background(), shimwire.LauncherStart{ID: "start-5", Generation: 5, TaskScope: true,
					Argv: []string{"/bin/sh", "-c", "exec sleep 600"}}, startMark{received: time.Now()}); !result.OK {
					t.Fatalf("the program did not start: %s", result.Error)
				}
				run = r.m.Beside
			} else if err := r.m.beginScope(5); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ended := make(chan error, 1)
			go func() {
				ended <- run(ctx, roleCommand{Generation: 5, Argv: []string{"/bin/sh", "-c",
					"echo up > " + filepath.Join(r.stateDir(), "up") + "; exec sleep 601"}})
			}()
			if !untilFile(t, r.roleState("up")) {
				t.Fatalf("the command never started; the launcher's log: %s", r.m.log.stderr.(*lockedBuffer).String())
			}
			r.m.guard.mu.Lock()
			pids := slices.Collect(maps.Keys(r.m.guard.run))
			r.m.guard.mu.Unlock()
			// The program's own role-init says its end in the same way, and has the lower number.
			process, err := unix.PidfdOpen(slices.Max(pids), 0)
			if err != nil {
				t.Fatalf("open the role-init of the command: %v", err)
			}
			status, err := unix.PidfdGetfd(process, roleStatusFD, 0)
			_ = unix.Close(process)
			if err != nil {
				t.Fatalf("take a copy of its status line: %v", err)
			}
			left := os.NewFile(uintptr(status), "status")
			t.Cleanup(func() { _ = left.Close() })

			cancel()
			if err := <-ended; !errors.Is(err, errCommandLeft) {
				t.Fatalf("the command returned %v, want %v", err, errCommandLeft)
			}
			stop := func(generation uint64) shimwire.LauncherStopResult {
				return r.m.stop(shimwire.LauncherStop{ID: "stop-" + strconv.FormatUint(generation, 10), Generation: generation, GraceMs: 200, ProveScope: true})
			}
			if result := stop(5); result.OK || result.ScopeEnded {
				t.Errorf("a stop answered %+v while the launcher had not seen the end of the command", result)
			}
			if result := stop(4); !result.OK {
				t.Errorf("the stop of the generation before answered %+v, and nothing of it is left", result)
			}
			if err := r.m.beginScope(6); !errors.Is(err, errRoleMayRun) {
				t.Errorf("the next generation began with %v, want %v", err, errRoleMayRun)
			}
			_ = left.Close()
			waitFor(t, "a stop proves the end once the command is gone", func() bool { return stop(5).ScopeEnded })
		})
	}
}
