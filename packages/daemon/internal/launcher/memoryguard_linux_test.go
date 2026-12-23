//go:build linux

package launcher

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode"

	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

const memoryGuardRoleEnv = "LEGION_MEMORY_GUARD_TEST_ROLE"

const microVMCaseEnv = "LEGION_LAUNCHER_TEST_MICROVM_CASE"

func init() {
	helperChildVariables = append(helperChildVariables, memoryGuardRoleEnv, microVMCaseEnv)
	mainHelpers[controllerGuardEnv] = controllerGuardHelper
	inMicroVMStage = runInMicroVMStage
}

func runInMicroVMStage(t *testing.T) bool {
	t.Helper()
	if os.Getenv(microVMCaseEnv) == t.Name() {
		if os.Getpid() != 1 {
			t.Fatalf("the stage of %s is pid %d, want 1 of a PID namespace of its own", t.Name(), os.Getpid())
		}
		if err := enterMicroVMStage(); err != nil {
			t.Fatal(err)
		}
		return true
	}
	requireRoleNamespaces(t)
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	levels := strings.Split(t.Name(), "/")
	for at, level := range levels {
		levels[at] = regexp.QuoteMeta(level)
	}
	stage := exec.Command(self, append(reentry(t, strings.Join(levels, "$/^")), "-test.v")...)
	stage.Env = append(os.Environ(), microVMCaseEnv+"="+t.Name())
	asMicroVMStage(stage)
	output, err := stage.CombinedOutput()
	switch {
	case err != nil:
		t.Fatalf("the case in a stage of its own PID namespace: %v\n%s", err, output)
	case strings.Contains(string(output), "--- SKIP: "+t.Name()+" ("):
		t.Skipf("the stage skipped the case:\n%s", output)
	case !strings.Contains(string(output), "--- PASS: "+t.Name()+" ("):
		t.Fatalf("the stage did not run the case:\n%s", output)
	}
	t.Logf("the case in a stage of its own PID namespace:\n%s", output)
	return false
}

const memoryGuardHeld = 64 << 20

// The guard reads and ends a process in a real role's namespaces. The test process stands in for
// the launcher: it starts a child in the namespaces a role's role-init is cloned into, and that
// child starts a holder of 64 MiB in a nested user namespace, as role-init starts the shim. The
// guard reads the holder's stat, exe, cmdline, ns/pid and smaps from the test's own /proc, takes
// its role from the launcher's classifier by its role-init ancestor, and ends it through the pidfd
// kill the guard runs on. The holder is the child's own, so the child waits on it and writes the
// wait status it read to the test, which reads SIGKILL there. The guard reads a fake meminfo and
// limit at its mark, and a /proc whose only processes are the test's, the child's and the
// holder's, each a link to the process's own directory in /proc, so the guard can end nothing of
// the machine's.
func TestMemoryGuardOnRealRoleNamespaces(t *testing.T) {
	t.Parallel()
	switch os.Getenv(memoryGuardRoleEnv) {
	case "init":
		memoryGuardRoleInit(t, true)
	case "microvm-init":
		memoryGuardRoleInit(t, false)
	case "hold":
		memoryGuardHold(t)
	}
	requireRoleNamespaces(t)
	guardEndsARealRolesHolder(t, false)
}

// The guard reads and ends a process in a real microVM role's namespaces, as
// TestMemoryGuardOnRealRoleNamespaces has it for a gVisor role's: the child is cloned with no PID
// namespace of its own and mounts no /proc, as a microVM pod's role-init (roleNamespaceAttr), so
// it, the holder and the test, which stands in for the launcher, are in one PID namespace, the
// stage's (inMicroVMStage), and the guard reads all three in the stage's one /proc. The holder is
// the tester's by its role-init ancestor; a process of the launcher's own in that PID namespace,
// outside the role-init's subtree, is no role's (podClassifier.classify), where reading the
// role-init's namespace as the tester's made it the tester's.
func TestMemoryGuardOnRealMicroVMRoleNamespaces(t *testing.T) {
	t.Parallel()
	if !inMicroVMStage(t) {
		return
	}
	guardEndsARealRolesHolder(t, true)
}

func guardEndsARealRolesHolder(t *testing.T, microVM bool) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	readyRead, readyWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer readyRead.Close()
	statusRead, statusWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer statusRead.Close()
	attr, err := roleNamespaceAttr(microVM)
	if err != nil {
		t.Fatal(err)
	}
	part := "init"
	if microVM {
		part = "microvm-init"
	}
	initProcess := exec.Command(self, reentry(t, "TestMemoryGuardOnRealRoleNamespaces")...)
	initProcess.Env = append(os.Environ(), memoryGuardRoleEnv+"="+part)
	initProcess.ExtraFiles = []*os.File{readyWrite, statusWrite}
	initProcess.SysProcAttr = attr
	output := &lockedBuffer{}
	initProcess.Stdout, initProcess.Stderr = output, output
	if err := initProcess.Start(); err != nil {
		t.Fatalf("start the role-init: %v", err)
	}
	roleInitPID := initProcess.Process.Pid
	_ = readyWrite.Close()
	_ = statusWrite.Close()
	waited := false
	t.Cleanup(func() {
		if !waited {
			_ = initProcess.Process.Kill()
			_ = initProcess.Wait()
		}
	})
	if err := readyRead.SetReadDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(readyRead).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("the holder said %q (%v), want ready; the role's output: %s", line, err, output.String())
	}
	holder := childOf(t, roleInitPID)
	if holder == 0 {
		t.Fatalf("the role-init %d has no child after its holder said it was ready; the role's output: %s", roleInitPID, output.String())
	}
	pids := []int{os.Getpid(), roleInitPID, holder}
	stray := 0
	if microVM {
		sleeper := exec.Command("sleep", "600")
		if err := sleeper.Start(); err != nil {
			t.Fatalf("start a process of the launcher's own: %v", err)
		}
		t.Cleanup(func() {
			_ = sleeper.Process.Kill()
			_ = sleeper.Wait()
		})
		stray = sleeper.Process.Pid
		pids = append(pids, stray)
	}

	proc, cgroup := t.TempDir(), t.TempDir()
	for _, pid := range pids {
		if err := os.Symlink(filepath.Join("/proc", strconv.Itoa(pid)), filepath.Join(proc, strconv.Itoa(pid))); err != nil {
			t.Fatal(err)
		}
	}
	const limit = 512 << 20
	writeTestFile(t, filepath.Join(proc, "meminfo"), fmt.Sprintf("AnonPages:      %d kB\nShmem:              32 kB\n", (480<<20)>>10))
	writeTestFile(t, filepath.Join(cgroup, "memory.limit_in_bytes"), strconv.Itoa(limit)+"\n")
	writeTestFile(t, filepath.Join(cgroup, "memory.usage_in_bytes"), strconv.Itoa(limit/2)+"\n")

	classifier := newPodClassifier(t.TempDir(), []*manager{{role: "tester", child: &child{pid: roleInitPID}}}, &pidGuard{})
	var mu sync.Mutex
	var read, launcherRead, strayRead *memoryguard.Process
	var classes map[int]memoryguard.Class
	kills := make(chan memoryguard.Kill, 1)
	lines := &lockedBuffer{}
	guard := memoryguard.New(memoryguard.Config{
		Proc: proc, Cgroup: cgroup, Clock: newGuardClock(),
		Classify: func(table *memoryguard.Table) map[int]memoryguard.Class {
			answer := classifier.classify(table)
			if p, ok := table.Get(holder); ok {
				mu.Lock()
				defer mu.Unlock()
				if read == nil {
					read, classes = p, answer
					launcherRead, _ = table.Get(os.Getpid())
					strayRead, _ = table.Get(stray)
				}
			}
			return answer
		},
		Sink: func(k memoryguard.Kill) { kills <- k },
		Logf: func(format string, args ...any) { fmt.Fprintf(lines, format+"\n", args...) },
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		guard.Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the guard's return after its context ended", done)
	}()

	var kill memoryguard.Kill
	select {
	case kill = <-kills:
	case <-time.After(testwait.Remaining(t)):
		t.Fatalf("the guard ended nothing; its log:\n%s", lines.String())
	}
	if kill.PID != holder || kill.Role != "tester" || kill.SizeBytes < memoryGuardHeld {
		t.Fatalf("the guard ended %+v, want the holder %d of the tester, at least %d bytes; its log:\n%s", kill, holder, memoryGuardHeld, lines.String())
	}
	mu.Lock()
	holderRead, holderClass, initClass := read, classes[holder], classes[roleInitPID]
	launcherAt, strayAt, strayClass := launcherRead, strayRead, classes[stray]
	mu.Unlock()
	switch {
	case holderRead == nil:
		t.Fatal("the guard's scan did not read the holder")
	case holderRead.PPID != roleInitPID || holderRead.Exe != self || !slices.Contains(holderRead.Args, "-test.run=^TestMemoryGuardOnRealRoleNamespaces$") ||
		!strings.HasPrefix(holderRead.PIDNamespace, "pid:["):
		t.Fatalf("the guard's scan read the holder as %+v, want the role-init %d's child running %s in a PID namespace", holderRead, roleInitPID, self)
	case holderClass != (memoryguard.Class{Role: "tester"}):
		t.Fatalf("the classifier says %+v of the holder, want the tester's by its role-init ancestor, not protected", holderClass)
	case initClass != (memoryguard.Class{Role: "tester", Protected: true, Session: true}):
		t.Fatalf("the classifier says %+v of the role-init, want the tester's, protected, a process of its session", initClass)
	}
	if microVM {
		switch {
		case launcherAt == nil || strayAt == nil:
			t.Fatalf("the guard's scan read the launcher as %+v and its own process %d as %+v, want both read", launcherAt, stray, strayAt)
		case holderRead.PIDNamespace != launcherAt.PIDNamespace || strayAt.PIDNamespace != launcherAt.PIDNamespace:
			t.Fatalf("the holder is in %s and the launcher's own process in %s, want both in the launcher's %s: a microVM role has no PID namespace of its own",
				holderRead.PIDNamespace, strayAt.PIDNamespace, launcherAt.PIDNamespace)
		case strayClass != (memoryguard.Class{}):
			t.Fatalf("the classifier says %+v of the launcher's own process %d, outside the role-init's subtree, want no role's and not protected", strayClass, stray)
		}
	}

	if err := statusRead.SetReadDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(statusRead).ReadString('\n')
	if err != nil {
		t.Fatalf("the role-init's report of the holder's wait status: %v; the role's output: %s", err, output.String())
	}
	raw, err := strconv.ParseUint(strings.TrimSpace(line), 10, 32)
	if err != nil {
		t.Fatalf("the role-init reported %q, want a wait status; the role's output: %s", line, output.String())
	}
	if status := syscall.WaitStatus(raw); !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("the holder's wait status is %#x, want SIGKILL", raw)
	}
	waited = true
	if err := initProcess.Wait(); err != nil {
		t.Fatalf("the role-init: %v; its output: %s", err, output.String())
	}
}

func memoryGuardRoleInit(t *testing.T, ownProc bool) {
	ready, status := os.NewFile(3, "ready"), os.NewFile(4, "status")
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "role-init:", err)
		os.Exit(1)
	}
	if ownProc {
		if err := privateMounts(); err != nil {
			fmt.Fprintln(os.Stderr, "role-init:", err)
			os.Exit(1)
		}
		if err := unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
			fmt.Fprintln(os.Stderr, "role-init: mount the role's own /proc:", err)
			os.Exit(1)
		}
	}
	hold := exec.Command(self, reentry(t, "TestMemoryGuardOnRealRoleNamespaces")...)
	hold.Env = append(os.Environ(), memoryGuardRoleEnv+"=hold")
	hold.ExtraFiles = []*os.File{ready}
	hold.Stdout, hold.Stderr = os.Stdout, os.Stderr
	hold.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:                    true,
		Cloneflags:                 syscall.CLONE_NEWUSER,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: roleUID, HostID: 0, Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: roleUID, HostID: 0, Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	if err := hold.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "role-init: start the holder:", err)
		os.Exit(1)
	}
	_ = ready.Close()
	_ = hold.Wait()
	ws, _ := hold.ProcessState.Sys().(syscall.WaitStatus)
	fmt.Fprintf(status, "%d\n", uint32(ws))
	exitHelper(t)
}

func memoryGuardHold(t *testing.T) {
	held := make([]byte, memoryGuardHeld)
	for i := 0; i < len(held); i += os.Getpagesize() {
		held[i] = 1
	}
	ready := os.NewFile(3, "ready")
	fmt.Fprintln(ready, "ready")
	_ = ready.Close()
	time.Sleep(2 * time.Minute)
	runtime.KeepAlive(held)
	exitHelper(t)
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const (
	controllerGuardEnv       = "LEGION_CONTROLLER_GUARD_TEST"
	controllerGuardDirEnv    = "LEGION_CONTROLLER_GUARD_TEST_DIR"
	controllerGuardAgentEnv  = "LEGION_CONTROLLER_GUARD_TEST_AGENT"
	controllerGuardPythonEnv = "LEGION_CONTROLLER_GUARD_TEST_PYTHON"
)

const controllerGuardSecret = "--password=hunter2-SECRET"

const (
	controllerAgentHeld  = 64 << 20
	controllerEvalHeld   = 24 << 20
	controllerPythonHeld = 16 << 20
	controllerShellHeld  = 8 << 20
)

const (
	controllerPythonKernel = "import sys\nheld = b\"x\" * %d\nprint(\"ready\")\nsys.stdin.read()\n"
	controllerShellCommand = "held=$(head -c %d /dev/zero | tr '\\0' x); echo ready; read line"
)

// The controller pod's guard ends each kind of command a controller's agent runs, on real
// processes. The test process stands in for PID 1 and runs the controller's launcher, Run's
// single-role form, against a fake daemon that starts its generation: the test binary run as
// `worker-shim`, the launcher's own child, which starts the agent, the test binary copied to a path
// of its own. The agent starts its JavaScript eval kernel, its own executable run as
// `__omp_worker_js_eval_process`; a `python3 -u` kernel in a session of its own, as Oh My Pi starts
// its kernel; and a shell command. Each holds real memory and is started with a secret-looking
// argument. The guard reads a fake meminfo and limit and a /proc of links to those five processes'
// own directories, so it can end nothing of the machine's; the launcher is left out of that
// /proc, since the test process's own size is no launcher's and the hour's largest process is read
// here.
//
// The guard ends the eval kernel, the Python kernel and the shell command, one at each rise, and
// never the shim or the agent. The fake daemon reads one launcher_memory_kill frame for each, with
// its pid, its executable's base name, its size, the reading and the limit, and neither the frame
// nor the guard's ended line holds any part of an argument. The line names the rule that chose the
// process (INFRA-3531 R3 of spec version 31): each rise goes from far below the band to the mark
// within one interval, so no reading of a stay comes before the kill, every process is new to it,
// and the largest of the new ends, on the sizes of the reading the kill is sent at, the one kill of
// its decision, among processes of no warm-up set (warm_up=none first=yes), since the controller's
// classifier marks none. On the guard's injected clock the hour's line carries the
// hour's start and end, the reading's high and low and the time of the high, the counter's high
// and low and the largest process, the agent; the next hour's line carries that hour's readings
// alone.
//
//nolint:paralleltest // it writes the package variable containerInit (useContainerInit), which every launcher reads to tell whether it is the container's first process.
func TestControllerPodMemoryGuardEndsEachKindOfCommand(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skipf("no python3 to start the agent's Python kernel with: %v", err)
	}
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := launcherExe(t)
	dir := t.TempDir()
	agentExe := filepath.Join(dir, "omp")
	if err := copyExecutable(self, agentExe); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "kernel.py"), fmt.Sprintf(controllerPythonKernel, controllerPythonHeld))

	const limit = 32 << 20
	mark := uint64(limit) * uint64(memoryguard.ControllerDefaults().ActPercent) / 100
	step := uint64(640 << 10)
	low, atKill := uint64(8<<20), uint64(30<<20)
	counterLow, counterHigh := uint64(10<<20), uint64(31<<20)
	pod := newGuardPod(t)
	pod.setLimit(limit)
	pod.setCounter(counterLow)
	pod.setAnon(low)
	rig := useGuardPodKilling(t, pod, nil, nil)
	g := runControllerLauncher(t)
	rig.started()
	conn := g.acceptController(controllerDefaultsAck())
	result := conn.start(shimwire.LauncherStart{
		ID: "start-1", Generation: 1, Argv: []string{self, shimArgument, controllerGuardSecret},
		Env: []string{
			controllerGuardEnv + "=shim", controllerGuardDirEnv + "=" + dir, controllerGuardAgentEnv + "=" + agentExe,
			controllerGuardPythonEnv + "=" + python, "LEGION_WORKSPACE=" + filepath.Join(t.TempDir(), "workspace"),
		},
	})
	if !result.OK || conn.latest.Child == nil {
		t.Fatalf("the start is answered %+v with the state %+v, want the shim running; the launcher's log:\n%s", result, conn.latest, g.stderr.String())
	}
	shim := conn.latest.Child.PID
	pids := controllerHelperPids(t, dir, g.stderr)
	agent := pids["agent"]
	if exe, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(agent), "exe")); err != nil || exe == launcher {
		t.Fatalf("the agent runs %q (%v), want an executable apart from the launcher's %s", exe, err, launcher)
	}
	for _, pid := range []int{shim, agent, pids["eval"], pids["python"], pids["shell"]} {
		if err := os.Symlink(filepath.Join("/proc", strconv.Itoa(pid)), filepath.Join(pod.proc, strconv.Itoa(pid))); err != nil {
			t.Fatal(err)
		}
	}

	type command struct {
		what       string
		held       uint64
		executable string
		args       []string
	}
	commands := map[int]command{}
	for _, c := range []struct {
		name, what string
		held       uint64
	}{
		{"eval", "the JavaScript eval kernel", controllerEvalHeld},
		{"python", "the Python kernel", controllerPythonHeld},
		{"shell", "the shell command", controllerShellHeld},
	} {
		pid := pids[c.name]
		exe, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "exe"))
		if err != nil {
			t.Fatal(err)
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Split(strings.TrimSuffix(string(cmdline), "\x00"), "\x00")
		if !slices.Contains(args, controllerGuardSecret) {
			t.Fatalf("%s (pid %d) runs %q, want the secret among its arguments", c.what, pid, args)
		}
		commands[pid] = command{what: c.what, held: c.held, executable: filepath.Base(exe), args: args}
	}

	start := newGuardClock().Now()
	scanUntilCredited(rig, low, step, mark, agent)
	var highAt time.Time
	for sequence := uint64(1); sequence <= 3; sequence++ {
		pod.setCounter(counterHigh)
		pod.setAnon(atKill)
		rig.tick()
		if sequence == 1 {
			highAt = rig.clock.Now()
		}
		frame := conn.nextMemoryKill()
		c, ok := commands[frame.PID]
		if !ok {
			t.Fatalf("the guard ended %+v, want one of the commands %v it has not ended yet; its log:\n%s",
				frame, slices.Sorted(maps.Keys(commands)), rig.log())
		}
		delete(commands, frame.PID)
		if frame.Guard != rig.id() || frame.Sequence != sequence || frame.Executable != c.executable || frame.SizeBytes < c.held ||
			frame.ReadingBytes != atKill || frame.CounterBytes != counterHigh || frame.LimitBytes != limit || frame.At.IsZero() {
			t.Errorf("the report of %s is %+v, want guard %s, sequence %d, executable %q, at least %d bytes, the reading %d, the counter %d and the limit %d",
				c.what, frame, rig.id(), sequence, c.executable, c.held, atKill, counterHigh, limit)
		}
		ended := endedLine(g.stderr, frame.PID)
		if !strings.Contains(ended, " role=controller ") || !strings.HasSuffix(ended, ` rule=new sizes=reading less_parent=0 new_read=- warm_up=none first=yes executable="`+c.executable+`"`) {
			t.Errorf("the guard's ended line for %s (pid %d) is %q, want the controller's, chosen as the largest of the new by the reading's sizes, the decision's first kill with no warm-up set, naming %q",
				c.what, frame.PID, ended, c.executable)
		}
		encoded, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{string(encoded), ended} {
			for _, part := range argumentParts(c.args[1:]) {
				if strings.Contains(text, part) {
					t.Errorf("%q holds %q of the arguments %q of %s", text, part, c.args, c.what)
				}
			}
		}
		if !gone(t, frame.PID) {
			t.Fatalf("%s (pid %d) still runs after the guard ended it", c.what, frame.PID)
		}
		pod.setCounter(counterLow)
		pod.setAnon(low)
		rig.tick()
	}
	for _, pid := range []int{shim, agent} {
		if err := syscall.Kill(pid, 0); err != nil || zombie(pid) {
			t.Fatalf("the controller's own pid %d is gone (%v); the guard's log:\n%s", pid, err, rig.log())
		}
	}

	nextLow, nextFirst, nextLater := uint64(10<<20), uint64(14<<20), uint64(18<<20)
	pod.setCounter(nextFirst)
	pod.setAnon(12 << 20)
	rig.tickAfter(time.Hour)
	nextHigh, nextHighAt := scanUntilCredited(rig, 12<<20, step, mark, agent)
	pod.setCounter(nextLater)
	pod.setAnon(nextLow)
	rig.tickAfter(10 * time.Minute)
	rig.tickAfter(time.Hour)

	hours := guardLines(g.stderr, "hour ")
	if len(hours) != 2 {
		t.Fatalf("the hourly lines are %q, want two", hours)
	}
	requireHourLine(t, hours[0], start, atKill, highAt, low, counterHigh, counterLow, agent)
	requireHourLine(t, hours[1], start.Add(time.Hour), nextHigh, nextHighAt, nextLow, nextLater, nextFirst, agent)
}

func scanUntilCredited(rig *guardRig, reading, step, mark uint64, pid int) (uint64, time.Time) {
	rig.t.Helper()
	target := rig.classifiedWith(pid) + 3
	var at time.Time
	for rig.classifiedWith(pid) < target {
		if reading+step >= mark {
			rig.t.Fatalf("no third scan that read pid %d started under the mark; the guard's log:\n%s", pid, rig.log())
		}
		reading += step
		before := rig.classifiedWith(pid)
		rig.pod.setAnon(reading)
		rig.tick()
		at = rig.clock.Now()
		testwait.Holds(time.Second, testwait.Poll, func() bool { return rig.classifiedWith(pid) > before })
	}
	rig.tick()
	return reading, at
}

func requireHourLine(t *testing.T, line string, start time.Time, high uint64, highAt time.Time, low, counterHigh, counterLow uint64, agent int) {
	t.Helper()
	stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
	head := fmt.Sprintf("launcher: memory guard: hour start=%s end=%s reading_high=%d reading_high_at=%s reading_low=%d counter_high=%d counter_low=%d largest_pid=%d largest_role=controller largest_size=",
		stamp(start), stamp(start.Add(time.Hour)), high, stamp(highAt), low, counterHigh, counterLow, agent)
	const tail = ` largest_executable="omp"`
	size, ok := strings.CutPrefix(line, head)
	if ok {
		size, ok = strings.CutSuffix(size, tail)
	}
	if n, err := strconv.ParseUint(size, 10, 64); !ok || err != nil || n < controllerAgentHeld {
		t.Fatalf("the hour line is\n%s\nwant\n%s<at least %d>%s", line, head, controllerAgentHeld, tail)
	}
}

func endedLine(log *lockedBuffer, pid int) string {
	prefix := fmt.Sprintf("launcher: memory guard: ended pid=%d ", pid)
	for _, line := range strings.Split(log.String(), "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

func argumentParts(args []string) []string {
	var parts []string
	for _, arg := range args {
		if len(arg) > 3 {
			parts = append(parts, arg)
		}
		for _, word := range strings.FieldsFunc(arg, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			if len(word) >= 5 && strings.ContainsFunc(word, unicode.IsLetter) {
				parts = append(parts, word)
			}
		}
	}
	return parts
}

func controllerHelperPids(t *testing.T, dir string, log *lockedBuffer) map[string]int {
	t.Helper()
	var body []byte
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		var err error
		body, err = os.ReadFile(filepath.Join(dir, "pids"))
		return err == nil
	}) {
		t.Fatalf("the agent never said its commands were ready; the launcher's log:\n%s", log.String())
	}
	pids := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		name, value, _ := strings.Cut(line, " ")
		pid, err := strconv.Atoi(value)
		if err != nil {
			t.Fatalf("the agent wrote %q: %v", body, err)
		}
		pids[name] = pid
	}
	for _, name := range []string{"agent", "eval", "python", "shell"} {
		if pids[name] == 0 {
			t.Fatalf("the agent wrote %q, with no pid for its %s", body, name)
		}
	}
	return pids
}

func controllerGuardHelper() {
	part := os.Getenv(controllerGuardEnv)
	var err error
	switch part {
	case "shim":
		err = controllerGuardShim()
	case "agent":
		err = controllerGuardAgent()
	case "eval":
		err = controllerGuardEval()
	default:
		err = fmt.Errorf("no part %q", part)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "controller guard test %s: %v\n", part, err)
		os.Exit(1)
	}
}

func controllerGuardShim() error {
	agent := exec.Command(os.Getenv(controllerGuardAgentEnv), "--mode", "rpc", controllerGuardSecret)
	agent.Env = append(os.Environ(), controllerGuardEnv+"=agent")
	agent.Stderr = os.Stderr
	if _, err := agent.StdinPipe(); err != nil {
		return err
	}
	if err := agent.Start(); err != nil {
		return err
	}
	_ = agent.Wait()
	return nil
}

func controllerGuardAgent() error {
	held, err := holdAnonymous(controllerAgentHeld)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Munmap(held) }()
	self, err := os.Executable()
	if err != nil {
		return err
	}
	dir := os.Getenv(controllerGuardDirEnv)
	eval := exec.Command(self, ompEvalKernel, controllerGuardSecret)
	eval.Env = append(os.Environ(), controllerGuardEnv+"=eval")
	python := exec.Command(os.Getenv(controllerGuardPythonEnv), "-u", filepath.Join(dir, "kernel.py"), controllerGuardSecret)
	python.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	shell := exec.Command("/bin/sh", "-c", fmt.Sprintf(controllerShellCommand, controllerShellHeld), controllerGuardSecret)
	pids := fmt.Sprintf("agent %d\n", os.Getpid())
	for _, c := range []struct {
		name string
		cmd  *exec.Cmd
	}{{"eval", eval}, {"python", python}, {"shell", shell}} {
		if _, err := c.cmd.StdinPipe(); err != nil {
			return err
		}
		out, err := c.cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := c.cmd.Start(); err != nil {
			return fmt.Errorf("start the %s: %w", c.name, err)
		}
		if line, err := bufio.NewReader(out).ReadString('\n'); line != "ready\n" {
			return fmt.Errorf("the %s said %q (%v), want ready", c.name, line, err)
		}
		pids += fmt.Sprintf("%s %d\n", c.name, c.cmd.Process.Pid)
		go func() { _ = c.cmd.Wait() }()
	}
	if err := controllerLiveWrite(filepath.Join(dir, "pids"), pids); err != nil {
		return err
	}
	untilStdinEnds()
	return nil
}

func controllerGuardEval() error {
	held, err := holdAnonymous(controllerEvalHeld)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Munmap(held) }()
	fmt.Println("ready")
	untilStdinEnds()
	return nil
}

func holdAnonymous(n int) ([]byte, error) {
	held, err := unix.Mmap(-1, 0, n, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	if err != nil {
		return nil, err
	}
	for i := 0; i < len(held); i += os.Getpagesize() {
		held[i] = 1
	}
	return held, nil
}

func untilStdinEnds() {
	ended := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(2 * time.Minute):
	}
}

// The guest watch keeps a microVM role's agent that is not dumpable at the score it has had
// since its role-init started, the watch's own starting oom_score_adj, and writes nothing to it:
// the watch writes a protected process's score only to set it back where it reads above that
// start (Guest's score), and the agent's preload made it not dumpable before any of Oh My Pi's
// code ran, so its oom_score_adj is root's and no process of the role can raise it, while a write
// of it would fail. A child of the agent that carries the preload's option and stays dumpable, as
// a Bun child that Oh My Pi starts with no environment of its own does, is the agent's work, and
// the watch raises it to 1000. The generation is a real one, its agent the session peer test's
// stand-in (actAsPreload), under the real role-init in a stage of its own PID namespace
// (inMicroVMStage), and the watch reads the stage's /proc with the launcher's own classifier and
// writes each score itself; the hour's line counts the child's one raise and no failed write.
//
//nolint:paralleltest // it writes the package variable roleHome (useRoleLayout, through startPeerGeneration), which parallel tests read (roleCoverFlags).
func TestTheGuestWatchKeepsANonDumpableAgentsScore(t *testing.T) {
	if !inMicroVMStage(t) {
		return
	}
	g := startPeerGeneration(t, true, shimwire.BunOptionsVariable+"=--smol")
	defer g.release()
	table, agent := g.requireAgentAdmittedAndChildRefused()
	child := table.Children(agent.PID)[0]
	if dumpableAsTheCheckReads(t, agent.PID) {
		t.Fatalf("the agent, pid %d, is dumpable; want its preload's stand-in to have made it not dumpable", agent.PID)
	}
	if !dumpableAsTheCheckReads(t, child.PID) {
		t.Fatalf("the agent's child, pid %d, is not dumpable; want it dumpable, as its parent is not the shim", child.PID)
	}
	environ, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(child.PID), "environ"))
	if err != nil {
		t.Fatal(err)
	}
	if carried := shimwire.BunOptionsVariable + "=--smol --preload=" + AgentPreloadModule; !slices.Contains(strings.Split(string(environ), "\x00"), carried) {
		t.Fatalf("the agent's child does not carry %s", carried)
	}
	start := oomScoreAdj(t, "self")
	if start >= 1000 {
		skipOutsideCI(t, "the stage's own oom_score_adj is %d, so no raise to 1000 can be told from the score a process starts with", start)
	}

	pod := newGuardPod(t)
	pod.setKernelKills(0, guardGiB, 32*guardMiB)
	classifier := newPodClassifier(t.TempDir(), []*manager{g.m}, &pidGuard{})
	classifier.exe = g.exe
	clock := newGuardClock()
	lines := &lockedBuffer{}
	guest := memoryguard.NewGuest(memoryguard.GuestConfig{
		Proc: "/proc", Cgroup: pod.cgroup, Classify: classifier.classify, Clock: clock,
		Logf: func(format string, args ...any) { fmt.Fprintf(lines, format+"\n", args...) },
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		guest.Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the guest watch's return after its context ended", done)
	}()
	next := testwait.Receive(t, "the guest watch's first scan", clock.waits)
	if got := oomScoreAdj(t, strconv.Itoa(agent.PID)); got != start {
		t.Errorf("the agent reads oom_score_adj %d after the watch's first scan, want the watch's start, %d; the watch's log:\n%s", got, start, lines.String())
	}
	if got := oomScoreAdj(t, strconv.Itoa(child.PID)); got != 1000 {
		t.Errorf("the agent's child reads oom_score_adj %d after the watch's first scan, want 1000; the watch's log:\n%s", got, lines.String())
	}
	next.fire <- clock.advance(next.d + time.Hour)
	testwait.Receive(t, "the guest watch's scan an hour on", clock.waits)
	if got := oomScoreAdj(t, strconv.Itoa(agent.PID)); got != start {
		t.Errorf("the agent reads oom_score_adj %d an hour on, want the watch's start, %d", got, start)
	}
	log := lines.String()
	if strings.Contains(log, "score failed") {
		t.Errorf("a score write of the watch's failed; its log:\n%s", log)
	}
	if !strings.Contains(log, " raised=1 unraised=0\n") {
		t.Errorf("the watch's hour line counts no one raise and no failed write; its log:\n%s", log)
	}
}

func oomScoreAdj(t *testing.T, pid string) int {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("/proc", pid, "oom_score_adj"))
	if err != nil {
		t.Fatal(err)
	}
	score, err := strconv.Atoi(strings.TrimSpace(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	return score
}
