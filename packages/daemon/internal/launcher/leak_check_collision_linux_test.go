package launcher

import (
	"bufio"
	"context"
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

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"golang.org/x/sys/unix"
)

const (
	leakCheckCollisionStageEnv = "LEGION_LAUNCHER_TEST_LEAK_CHECK_COLLISION_STAGE"
	leakCheckCollisionTargets  = 8
)

func init() {
	mainHelpers[leakCheckCollisionStageEnv] = leakCheckCollisionStage
}

type leakCheckCollisionPlan struct {
	Self, Gates, Check string
}

type leakCheckCollisionReply struct {
	Error   string `json:",omitempty"`
	Planted []int  `json:",omitempty"`
	Wrapped string `json:",omitempty"`
	Phases  string `json:",omitempty"`
	At      int    `json:",omitempty"`
	Run     string `json:",omitempty"`
	Refused string `json:",omitempty"`
	Passed  bool   `json:",omitempty"`
	Started string `json:",omitempty"`
	Log     string `json:",omitempty"`
	Kept    []int  `json:",omitempty"`
}

var leakCheckCollisionStarted = regexp.MustCompile(`(?m)^install started (\d+) (--[a-z-]+)$`)

//nolint:paralleltest // its stage starts and ends 64,000 threads, and gVisor makes each under one lock of the whole sandbox (TaskSet.mu) that every fork also takes, so a parallel test's bounds can run out while it runs.
func TestALeakCheckInstallRunThatGVisorRefusesAGroupIsStartedAgainFromAFreshChild(t *testing.T) {
	var uts unix.Utsname
	if err := unix.Uname(&uts); err != nil || !strings.Contains(unix.ByteSliceToString(uts.Release[:]), "gvisor") {
		t.Skipf("kernel %q: the refusal is gVisor's own, as Linux compares a process group's number with the caller's in one PID namespace", unix.ByteSliceToString(uts.Release[:]))
	}
	began := time.Now()
	cleanupAt := began.Add(pgCollisionCleanupBound)
	ctx, cancel := context.WithDeadline(context.Background(), began.Add(pgCollisionBound))
	t.Cleanup(cancel)
	requireRoleNamespacesBy(ctx, t)
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	gates := t.TempDir()
	check := filepath.Join(gates, "leak-check.pack")
	if err := os.WriteFile(check, packedLeakCheck(t, buildsBytecode), 0o600); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(leakCheckCollisionPlan{Self: self, Gates: gates, Check: check})
	if err != nil {
		t.Fatal(err)
	}
	stage := exec.Command(self)
	stage.Env = append(os.Environ(), leakCheckCollisionStageEnv+"="+string(encoded))
	stage.WaitDelay = procgroup.WaitDelayNow()
	stage.SysProcAttr = &syscall.SysProcAttr{
		Setsid:                     true,
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID | syscall.CLONE_NEWNS,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
		AmbientCaps:                []uintptr{unix.CAP_SYS_ADMIN},
	}
	stageLog := &lockedBuffer{}
	stage.Stderr = stageLog
	ask, err := stage.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	said, err := stage.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := stage.Start(); err != nil {
		t.Fatalf("start the stage: %v", err)
	}
	var killed bool
	kill := func() string {
		if killed {
			return ""
		}
		if err := stage.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return fmt.Sprintf("; the kill failed: %v", err)
		}
		killed = true
		return ""
	}
	var decoded <-chan struct{}
	t.Cleanup(func() {
		_ = ask.Close()
		_ = said.Close()
		if decoded != nil {
			select {
			case <-decoded:
			case <-time.After(time.Until(cleanupAt)):
				t.Error("the stage's reply reader did not stop after closing its pipe")
			}
		}
		ended := make(chan error, 1)
		go func() { ended <- stage.Wait() }()
		var err error
		select {
		case err = <-ended:
			if err != nil && !killed && !t.Failed() {
				t.Errorf("the stage ended so: %v\n%s", err, stageLog)
			}
		case <-ctx.Done():
			failed := kill()
			select {
			case err = <-ended:
			case <-time.After(time.Until(cleanupAt)):
				t.Errorf("the stage, PID %d, which leads a PID namespace of its own, was not reaped within the case's %s cleanup bound%s\n%s", stage.Process.Pid, pgCollisionCleanupBound, failed, stageLog)
				return
			}
			t.Errorf("the stage had not ended %s after the case began%s; it ended so: %v\n%s", pgCollisionBound, failed, err, stageLog)
		}
	})
	replies := json.NewDecoder(said)
	read := func(t *testing.T, what string) leakCheckCollisionReply {
		t.Helper()
		began := time.Now()
		var reply leakCheckCollisionReply
		readDone := make(chan struct{})
		decoded = readDone
		var decodeErr error
		go func() {
			defer close(readDone)
			decodeErr = replies.Decode(&reply)
		}()
		select {
		case <-readDone:
			decoded = nil
			if decodeErr != nil || reply.Error != "" {
				t.Fatalf("the stage, on %s: %v %s\n%s", what, decodeErr, reply.Error, stageLog)
			}
		case <-ctx.Done():
			failed := kill()
			t.Fatalf("the stage gave no answer on %s within %s, so the case killed it%s\n%s", what, pgCollisionBound, failed, stageLog)
		}
		t.Logf("the stage answered on %s in %s", what, time.Since(began).Round(time.Millisecond))
		return reply
	}
	ready := read(t, "planting the role's groups and wrapping its PID numbers")
	t.Logf("the role's namespace holds process groups %v; the stage %s; its phases: %s", ready.Planted, ready.Wrapped, ready.Phases)
	free := func(pid, after int) bool { return pid > after && !slices.Contains(ready.Planted, pid) }

	pool := ready.Planted
	install := func(t *testing.T, n int, arg, mode string) (reply leakCheckCollisionReply, started map[string][]int, retries []string) {
		t.Helper()
		if _, err := fmt.Fprintf(ask, "install %d %s %s\n", n, arg, mode); err != nil {
			t.Fatal(err)
		}
		reply = read(t, fmt.Sprintf("a leak-check install whose %s child was to get the PID number %d (%s)", arg, n, mode))
		started = map[string][]int{}
		for _, match := range leakCheckCollisionStarted.FindAllStringSubmatch(reply.Log, -1) {
			pid, _ := strconv.Atoi(match[1])
			started[match[2]] = append(started[match[2]], pid)
		}
		for line := range strings.Lines(reply.Log) {
			if strings.Contains(line, leakCheckGroupRefusal) && strings.Contains(line, leakCheckFreshRetry) {
				retries = append(retries, strings.TrimSpace(line))
			}
		}
		return reply, started, retries
	}
	aim := func(t *testing.T, arg, mode string) (int, leakCheckCollisionReply, map[string][]int, []string) {
		t.Helper()
		for len(pool) > 0 {
			n := pool[0]
			pool = pool[1:]
			reply, started, retries := install(t, n, arg, mode)
			for _, pid := range started[arg] {
				if slices.Contains(ready.Planted, pid) {
					t.Fatalf("an install aimed at %s's planted number %d (%s) started a child at planted number %d, which a role's process group holds\n%s", arg, n, mode, pid, reply.Log)
				}
			}
			if !reply.Passed {
				return n, reply, started, retries
			}
		}
		t.Fatalf("no planted number was left ahead of the stage's PID numbers for %s's %s install, of %v; the case never reached what it checks", arg, mode, ready.Planted)
		return 0, leakCheckCollisionReply{}, nil, nil
	}
	for _, arg := range []string{"--help", "--build-bytecode"} {
		t.Run(strings.TrimPrefix(arg, "--"), func(t *testing.T) {
			var onceReached, freshReached bool
			for !onceReached || !freshReached {
				if !onceReached {
					a, reply, started, retries := aim(t, arg, "once")
					switch {
					case reply.Run != arg:
						t.Fatalf("an install that starts each run once, aimed at %s's planted number %d, ended before that run's own start, which the stage positions; it returned %q\n%s", arg, a, reply.Started, reply.Log)
					case strings.Contains(reply.Refused, syscall.EPERM.Error()):
						if reply.At != a-1 || reply.Started == "" || len(retries) != 0 || len(started[arg]) != 0 || len(reply.Kept) != 0 {
							t.Fatalf("an install that starts each run once, whose %s start after the PID number %d was refused (%s), returned %q, logged the retries %q, started %v and left the guard %v; want that start right after %d, the planted number's predecessor, and the install to end at its refusal with no retry, no child and an empty guard\n%s",
								arg, reply.At, reply.Refused, reply.Started, retries, started, reply.Kept, a-1, reply.Log)
						}
						t.Logf("control: an install that starts each run once had its %s start refused at the planted number %d (%s): %s", arg, a, reply.Refused, reply.Started)
						onceReached = true
					case reply.Refused == "" && reply.Started == "" && len(retries) == 0:
						t.Logf("the once-only install's %s child started as %v after the PID number %d, not the planted number %d: a process the case did not start took a number in between", arg, started[arg], reply.At, a)
						continue
					default:
						t.Fatalf("an install that starts each run once, aimed at %s's planted number %d, had that run's start return %q and returned %q with the retries %q\n%s", arg, a, reply.Refused, reply.Started, retries, reply.Log)
					}
				}
				if !freshReached {
					b, reply, started, retries := aim(t, arg, "fresh")
					switch {
					case reply.Run != arg:
						t.Errorf("an install that starts its runs again, aimed at %s's planted number %d, ended before that run's own start, which the stage positions; it returned %q\n%s", arg, b, reply.Started, reply.Log)
					case strings.Contains(reply.Refused, syscall.EPERM.Error()):
						freshReached = true
						if reply.At != b-1 || reply.Started != "" || len(retries) != 1 || !strings.Contains(retries[0], arg) || !strings.Contains(retries[0], reply.Refused) ||
							len(started[arg]) != 1 || !free(started[arg][0], b) || len(reply.Kept) != 0 {
							t.Errorf("an install that starts its runs again, whose %s start after the PID number %d was refused (%s), returned %q with the children %v, the guard %v and the retries %q; want that start right after %d, the planted number's predecessor, then one retry line naming %s and that refusal, one fresh child after %d that no role's group holds, the install installed and an empty guard\n%s",
								arg, reply.At, reply.Refused, reply.Started, started, reply.Kept, retries, b-1, arg, b, reply.Log)
						} else {
							t.Logf("an install's %s child was refused the number %d, which a role's process group holds; it logged %q and its fresh child started as %d", arg, b, retries[0], started[arg][0])
						}
					case reply.Refused == "" && reply.Started == "" && len(retries) == 0:
						t.Logf("the install's %s child started as %v after the PID number %d, not the planted number %d: a process the case did not start took a number in between", arg, started[arg], reply.At, b)
					default:
						t.Errorf("an install that starts its runs again, aimed at %s's planted number %d, had that run's start return %q and returned %q with the retries %q\n%s", arg, b, reply.Refused, reply.Started, retries, reply.Log)
					}
					control, started, retries := install(t, b+pgCollisionFree, arg, "fresh")
					if control.Run != arg || control.Refused != "" || control.Started != "" || len(retries) != 0 || len(started[arg]) != 1 || !free(started[arg][0], control.At) || len(control.Kept) != 0 {
						t.Errorf("an install aimed at %s's free number %d had that run's start after the PID number %d run %q and return %q, and returned %q with the children %v, the guard %v and the retries %q; want that start to succeed and the install installed with one child that no role's group holds, no retry and an empty guard\n%s",
							arg, b+pgCollisionFree, control.At, control.Run, control.Refused, control.Started, started, control.Kept, retries, control.Log)
					}
				}
			}
		})
	}
}

func leakCheckCollisionStage() {
	out := json.NewEncoder(os.Stdout)
	fail := func(format string, args ...any) {
		_ = out.Encode(leakCheckCollisionReply{Error: fmt.Sprintf(format, args...)})
		os.Exit(1)
	}
	var plan leakCheckCollisionPlan
	var phases []string
	since := time.Now()
	mark := func(name string) {
		phases = append(phases, fmt.Sprintf("%s %s", name, time.Since(since).Round(time.Millisecond)))
		since = time.Now()
	}
	if err := json.Unmarshal([]byte(os.Getenv(leakCheckCollisionStageEnv)), &plan); err != nil {
		fail("read the plan: %v", err)
	}
	if err := privateMounts(); err != nil {
		fail("make the stage's mounts private: %v", err)
	}
	if err := mountProc("/proc"); err != nil {
		fail("mount the stage's /proc: %v", err)
	}
	env := slices.DeleteFunc(os.Environ(), func(pair string) bool { return strings.HasPrefix(pair, leakCheckCollisionStageEnv+"=") })
	said, err := exec.Command("/bin/sh", "-c", "echo $$").Output()
	if err != nil {
		fail("read the stage's next PID: %v", err)
	}
	next, err := strconv.Atoi(strings.TrimSpace(string(said)))
	if err != nil {
		fail("read the stage's next PID: %v", err)
	}
	base := next + 64
	targets := make([]string, 0, leakCheckCollisionTargets)
	target := base
	for range leakCheckCollisionTargets {
		target += pgCollisionSpacing / 2
		targets = append(targets, strconv.Itoa(target))
	}
	for beyond := target + pgCollisionSpacing; pgCollisionThread() < beyond; {
	}
	mark("the threads before the targets")
	attr, err := roleNamespaceAttr(false)
	if err != nil {
		fail("%v", err)
	}
	attr.UidMappings, attr.GidMappings = nil, nil
	role := exec.Command("/bin/sh", append([]string{"-c", pgCollisionPlant, "plant", plan.Self}, targets...)...)
	role.SysProcAttr = attr
	role.Env = append(slices.Clone(env), pgCollisionHolderEnv+"=1")
	role.Stderr = os.Stderr
	held, err := role.StdoutPipe()
	if err != nil {
		fail("%v", err)
	}
	if err := role.Start(); err != nil {
		fail("start the role's namespace: %v", err)
	}
	defer func() {
		_ = role.Process.Kill()
		_ = role.Wait()
	}()
	lines := bufio.NewScanner(held)
	var planted []int
	for len(planted) < len(targets) && lines.Scan() {
		var pid, group int
		if _, err := fmt.Sscanf(lines.Text(), "held %d %d", &pid, &group); err != nil || pid != group {
			fail("the role's namespace said %q, want a holder's PID and its own process group", lines.Text())
		}
		planted = append(planted, pid)
	}
	slices.Sort(planted)
	if len(planted) != len(targets) {
		fail("the role's namespace holds the process groups %v, want %d", planted, len(targets))
	}
	for i := 1; i < len(planted); i++ {
		if planted[i]-planted[i-1] <= pgCollisionFree {
			fail("the role's namespace holds the process groups %v, closer than %d apart", planted, pgCollisionFree+1)
		}
	}
	mark("planting the groups")
	started, threads, highest, wrapped := time.Now(), 0, 0, false
	for {
		tid := pgCollisionThread()
		threads++
		highest = max(highest, tid)
		wrapped = wrapped || highest > 1<<16-4096 && tid < 4096
		if wrapped && tid >= base-pgCollisionSpacing/2 && tid < base {
			break
		}
		if threads > 1<<18 {
			fail("%d threads did not wrap the stage's PID numbers: the highest was %d", threads, highest)
		}
	}
	mark("wrapping the PID numbers")
	if err := out.Encode(leakCheckCollisionReply{Planted: planted, Phases: strings.Join(phases, ", "),
		Wrapped: fmt.Sprintf("wrapped its PID numbers in %d threads and %s", threads, time.Since(started).Round(time.Millisecond))}); err != nil {
		fail("%v", err)
	}
	commands := bufio.NewScanner(os.Stdin)
	for commands.Scan() {
		var n int
		var arg, mode string
		if _, err := fmt.Sscanf(commands.Text(), "install %d %s %s", &n, &arg, &mode); err != nil {
			fail("the command %q: %v", commands.Text(), err)
		}
		reply, err := leakCheckCollisionInstall(plan, n, arg, mode == "fresh")
		if err != nil {
			fail("install at PID %d: %v", n, err)
		}
		if err := out.Encode(reply); err != nil {
			fail("%v", err)
		}
	}
}

func leakCheckCollisionInstall(plan leakCheckCollisionPlan, n int, arg string, fresh bool) (leakCheckCollisionReply, error) {
	var reply leakCheckCollisionReply
	body, err := os.ReadFile(plan.Check)
	if err != nil {
		return reply, err
	}
	frames, err := shimwire.SplitLeakCheck(leakCheckPin, body)
	if err != nil {
		return reply, err
	}
	dir, err := os.MkdirTemp(plan.Gates, "install-")
	if err != nil {
		return reply, err
	}
	build := filepath.Join(dir, "build")
	if err := os.Mkdir(build, 0o700); err != nil {
		return reply, err
	}
	log, guard := &lockedBuffer{}, &pidGuard{}
	logf := func(format string, args ...any) { _, _ = fmt.Fprintf(log, format+"\n", args...) }
	positioned, guarded := false, guard.starter()
	start := func(cmd *exec.Cmd) (func(), error) {
		aimed := !positioned && len(cmd.Args) > 1 && cmd.Args[1] == arg
		if aimed {
			positioned = true
			at, err := pgCollisionPosition(n)
			if err != nil {
				return nil, err
			}
			reply.At = at
			if at >= n {
				reply.Passed = true
				return nil, fmt.Errorf("the stage's PID numbers had passed %d, at %d", n, at)
			}
		}
		done, err := guarded(cmd)
		if aimed {
			reply.Run = cmd.Args[1]
			if err != nil {
				reply.Refused = err.Error()
			}
		}
		if err == nil {
			logf("install started %d %s", cmd.Process.Pid, cmd.Args[1])
		}
		return done, err
	}
	c := newCheckInstall(leakCheckPin, filepath.Join(dir, "leak-check"), build, start, fresh)
	var last shimwire.LauncherLeakCheckResult
	for _, frame := range frames {
		last = c.receive(context.Background(), frame, logf)
	}
	if !last.OK || !last.Installed {
		reply.Started = last.Error
		if reply.Started == "" {
			reply.Started = fmt.Sprintf("the install answered %#v", last)
		}
	}
	reply.Kept = pgGuardHeld(guard)
	reply.Log = log.String()
	return reply, nil
}
