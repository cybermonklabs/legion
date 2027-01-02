//go:build linux

package launcher

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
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

	"github.com/sjawhar/envoy/procchildren"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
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

func TestMemoryGuardOnRealRoleNamespaces(t *testing.T) {
	t.Parallel()
	switch os.Getenv(memoryGuardRoleEnv) {
	case "init":
		memoryGuardRoleInit(t, true)
	case "microvm-init":
		memoryGuardRoleInit(t, false)
	case "program":
		memoryGuardProgram(t)
	case "hold":
		memoryGuardHold(t)
	}
	requireRoleNamespaces(t)
	guardEndsARealRolesHolder(t, false)
}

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
	program := childOf(t, roleInitPID)
	if program == 0 {
		t.Fatalf("the role-init %d has no child after its holder said it was ready; the role's output: %s", roleInitPID, output.String())
	}
	holder := childOf(t, program)
	if holder == 0 {
		t.Fatalf("the role's program %d has no child after its holder said it was ready; the role's output: %s", program, output.String())
	}
	pids := []int{os.Getpid(), roleInitPID, program, holder}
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

	classifier := newPodClassifier(t.TempDir(), []*manager{{role: "tester", child: &child{pid: roleInitPID, agent: self}}}, &pidGuard{}, os.Getpid())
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
	holderRead, holderClass, initClass, programClass := read, classes[holder], classes[roleInitPID], classes[program]
	launcherAt, strayAt, strayClass := launcherRead, strayRead, classes[stray]
	mu.Unlock()
	switch {
	case holderRead == nil:
		t.Fatal("the guard's scan did not read the holder")
	case holderRead.PPID != program || holderRead.Exe != self || !slices.Contains(holderRead.Args, "-test.run=^TestMemoryGuardOnRealRoleNamespaces$") ||
		!strings.HasPrefix(holderRead.PIDNamespace, "pid:["):
		t.Fatalf("the guard's scan read the holder as %+v, want the child of the role's program %d running %s in a PID namespace", holderRead, program, self)
	case holderClass != (memoryguard.Class{Role: "tester"}):
		t.Fatalf("the classifier says %+v of the holder, want the tester's by its role-init ancestor, not protected", holderClass)
	case initClass != (memoryguard.Class{Role: "tester", Protected: true, Session: true}):
		t.Fatalf("the classifier says %+v of the role-init, want the tester's, protected, a process of its session", initClass)
	case programClass != (memoryguard.Class{Role: "tester", Protected: true, Session: true, Agent: true}):
		t.Fatalf("the classifier says %+v of the role's program, want the tester's agent, protected, a process of its session", programClass)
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
	program := exec.Command(self, reentry(t, "TestMemoryGuardOnRealRoleNamespaces")...)
	program.Env = append(os.Environ(), memoryGuardRoleEnv+"=program")
	program.ExtraFiles = []*os.File{ready, status}
	program.Stdout, program.Stderr = os.Stdout, os.Stderr
	program.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:                    true,
		Cloneflags:                 syscall.CLONE_NEWUSER,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: roleUID, HostID: 0, Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: roleUID, HostID: 0, Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	if err := program.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "role-init: start the role's program:", err)
		os.Exit(1)
	}
	_, _ = ready.Close(), status.Close()
	_ = program.Wait()
	exitHelper(t)
}

func memoryGuardProgram(t *testing.T) {
	ready, status := os.NewFile(3, "ready"), os.NewFile(4, "status")
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "the role's program:", err)
		os.Exit(1)
	}
	hold := exec.Command(self, reentry(t, "TestMemoryGuardOnRealRoleNamespaces")...)
	hold.Env = append(os.Environ(), memoryGuardRoleEnv+"=hold")
	hold.ExtraFiles = []*os.File{ready}
	hold.Stdout, hold.Stderr = os.Stdout, os.Stderr
	if _, err := hold.StdinPipe(); err != nil {
		fmt.Fprintln(os.Stderr, "the role's program: the holder's pipe:", err)
		os.Exit(1)
	}
	if err := hold.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "the role's program: start the holder:", err)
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
	_, _ = io.Copy(io.Discard, os.Stdin)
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

func TestControllerPodMemoryGuardEndsEachKindOfCommand(t *testing.T) {
	t.Parallel()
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
	mark := uint64(limit) * uint64(memoryguard.ControllerStart().ActPercent) / 100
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
		ID: "start-1", Generation: 1, Argv: []string{agentExe, "--mode", controllerGuardSecret},
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramOhMyPi, Executable: agentExe, Role: "controller"},
		Env: []string{
			controllerGuardEnv + "=agent", controllerGuardDirEnv + "=" + dir,
			controllerGuardPythonEnv + "=" + python, "LEGION_WORKSPACE=" + filepath.Join(t.TempDir(), "workspace"),
			ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + filepath.Join(dir, "dsn"),
		},
	})
	if !result.OK || conn.latest.Child == nil {
		t.Fatalf("the start is answered %+v with the state %+v, want the agent running; the launcher's log:\n%s", result, conn.latest, g.stderr.String())
	}
	roleInit := conn.latest.Child.PID
	pids := controllerHelperPids(t, dir, roleInit, g.stderr)
	agent := pids["agent"]
	if exe, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(agent), "exe")); err != nil || exe == launcher {
		t.Fatalf("the agent runs %q (%v), want an executable apart from the launcher's %s", exe, err, launcher)
	}
	for _, pid := range []int{roleInit, agent, pids["eval"], pids["python"], pids["shell"]} {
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
	for _, pid := range []int{roleInit, agent} {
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

func controllerHelperPids(t *testing.T, dir string, roleInit int, log *lockedBuffer) map[string]int {
	t.Helper()
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		_, err := os.Stat(filepath.Join(dir, "ready"))
		return err == nil
	}) {
		t.Fatalf("the agent never said its commands were ready; the launcher's log:\n%s", log.String())
	}
	logAfterTheEnd := func() string {
		testwait.Holds(5*time.Second, testwait.Poll, func() bool {
			_, err := os.Stat(filepath.Join("/proc", strconv.Itoa(roleInit)))
			return err != nil
		})
		testwait.Holds(5*time.Second, testwait.Poll, func() bool {
			return strings.Contains(log.String(), "role-init:") || strings.Contains(log.String(), "controller guard test")
		})
		end, err := os.ReadFile(filepath.Join(dir, "agent-end"))
		return fmt.Sprintf("the agent's own end: %q (%v)\n%s", end, err, log.String())
	}
	childWith := func(parent int, argument string, below bool) int {
		seen := map[int]string{}
		for parents := []int{parent}; len(parents) > 0; parents = parents[1:] {
			children, err := procchildren.Of(parents[0])
			if err != nil && parents[0] != parent {
				continue
			} else if err != nil {
				t.Fatalf("read the children of role-init %d: %v; the launcher's log:\n%s", parent, err, logAfterTheEnd())
			}
			for _, pid := range children {
				cmdline, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
				args := strings.Split(strings.TrimSuffix(string(cmdline), "\x00"), "\x00")
				if err == nil && slices.Contains(args, argument) {
					return pid
				}
				stat, statErr := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
				seen[pid] = fmt.Sprintf("%q (%v), stat %q (%v)", args, err, stat, statErr)
				if below {
					parents = append(parents, pid)
				}
			}
		}
		t.Fatalf("pid %d has below it %v, want one with the argument %q; the launcher's log:\n%s", parent, seen, argument, logAfterTheEnd())
		return 0
	}
	agent := childWith(roleInit, "--mode", true)
	return map[string]int{
		"agent": agent, "eval": childWith(agent, ompEvalKernel, false),
		"python": childWith(agent, filepath.Join(dir, "kernel.py"), false), "shell": childWith(agent, "/bin/sh", false),
	}
}

func controllerGuardHelper() {
	part := os.Getenv(controllerGuardEnv)
	var err error
	switch part {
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
		go func() { _ = c.cmd.Wait() }()
	}
	ends := make(chan os.Signal, 1)
	signal.Notify(ends, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE)
	go func() {
		got := <-ends
		_ = os.WriteFile(filepath.Join(dir, "agent-end"), []byte("the signal "+got.String()), 0o644)
		os.Exit(1)
	}()
	if err := os.WriteFile(filepath.Join(dir, "ready"), nil, 0o644); err != nil {
		return err
	}
	untilStdinEnds()
	return os.WriteFile(filepath.Join(dir, "agent-end"), []byte("the end of its stdin"), 0o644)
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

func TestTheGuestWatchKeepsANonDumpableAgentsScore(t *testing.T) {
	// Not parallel: it sets PGPASSWORD for the process (sessionDatabaseAt).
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
	classifier := newPodClassifier(t.TempDir(), []*manager{g.m}, &pidGuard{}, os.Getpid())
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

func classesOfARealAgentRun(t *testing.T, m *manager, classify func(*memoryguard.Table) map[int]memoryguard.Class) {
	t.Helper()
	const orphan, build, beside = 1, 2, 3
	slept := func(which int) string { return fmt.Sprintf("1%d%d%d", os.Getpid(), len(m.role), which) }
	ctx, cancel := context.WithTimeout(context.Background(), waitBound(t))
	defer cancel()
	active := &child{generation: 5, unproven: make(chan struct{}), done: make(chan struct{}),
		agentSpawned: make(chan struct{}), runEnded: make(chan struct{})}
	host := &agentHost{m: m, generation: 5, active: active}
	process, err := host.Start(ctx, agentrun.Command{Environment: os.Environ(), Argv: []string{"/bin/sh", "-c",
		"(setsid sleep " + slept(orphan) + " &); /bin/sh -c 'sleep " + slept(build) + " & wait' claude & wait", "adapter"}})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.child = active
	m.mu.Unlock()
	besides, endBesides := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() {
		ended <- m.Beside(besides, roleCommand{Argv: []string{"/bin/sh", "-c", "sleep " + slept(beside) + "; :"}})
	}()
	defer func() {
		endBesides()
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Errorf("the command beside the program ended with %v, want %v", err, context.Canceled)
		}
		if err := process.End(ctx); err != nil {
			t.Errorf("end the run: %v", err)
		}
		_ = process.Close()
	}()

	var table *memoryguard.Table
	at := map[int]*memoryguard.Process{}
	defer func() {
		if left := at[orphan]; left != nil {
			_ = syscall.Kill(left.PID, syscall.SIGKILL)
		}
	}()
	settled := testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		if table, err = memoryguard.Scan("/proc"); err != nil {
			t.Fatal(err)
		}
		clear(at)
		for _, p := range table.Processes() {
			for _, which := range []int{orphan, build, beside} {
				if slices.Equal(p.Args, []string{"sleep", slept(which)}) {
					at[which] = p
				}
			}
		}
		if len(at) < 3 {
			return false
		}
		parent, _ := table.Get(at[orphan].PPID)
		return parent == nil || filepath.Base(argument(parent, 0)) != "sh"
	})
	if !settled {
		t.Fatalf("the run's processes never settled: %+v", at)
	}
	claude, _ := table.Get(at[build].PPID)
	if claude == nil || !slices.Contains(claude.Args, "claude") {
		t.Fatalf("the parent of the build is %+v, want the stand-in of Claude Code", claude)
	}
	adapter, _ := table.Get(claude.PPID)
	if adapter == nil || !slices.Contains(adapter.Args, "adapter") {
		t.Fatalf("the parent of Claude Code's stand-in is %+v, want the adapter's", adapter)
	}
	shell, _ := table.Get(at[beside].PPID)
	if shell == nil {
		t.Fatal("the command beside the program has no parent in the table")
	}
	classes := classify(table)
	for _, tc := range []struct {
		pid  int
		want memoryguard.Class
		what string
	}{
		{active.pid, memoryguard.Class{Role: m.role, Protected: true, Session: true}, "the process the launcher started for the program"},
		{adapter.PID, memoryguard.Class{Role: m.role, Protected: true, Session: true}, "the adapter"},
		{claude.PID, memoryguard.Class{Role: m.role, Protected: true}, "Claude Code"},
		{at[build].PID, memoryguard.Class{Role: m.role}, "the build"},
		{at[orphan].PID, memoryguard.Class{Role: m.role}, "the orphan"},
		{shell.PID, memoryguard.Class{Role: m.role, Protected: true}, "the command beside the program"},
		{at[beside].PID, memoryguard.Class{Role: m.role, Protected: true}, "what that command started"},
	} {
		if got := classes[tc.pid]; got != tc.want {
			t.Errorf("%s (pid %d): %+v, want %+v", tc.what, tc.pid, got, tc.want)
		}
	}
}

func TestThePodsGuardKnowsARealRunOfTheLaunchersOwn(t *testing.T) {
	t.Parallel()
	r := newRoleCommandRig(t)
	launch := r.m.cfg.roleInitLaunch
	r.m.cfg.roleInitLaunch = func(cfg RoleInitConfig) ([]string, []string, error) {
		argv, env, err := launch(cfg)
		if err != nil {
			return nil, nil, err
		}
		shipped, err := RoleInitArgv(cfg)
		if err != nil {
			return nil, nil, err
		}
		return append(argv, shipped[1:]...), env, nil
	}
	classesOfARealAgentRun(t, r.m, newPodClassifier(r.cover.RolesDir, []*manager{r.m}, r.m.guard, os.Getpid()).classify)
}
