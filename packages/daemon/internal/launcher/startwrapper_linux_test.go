//go:build linux

package launcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"golang.org/x/sys/unix"
)

// The case of the start wrapper a role's shim runs before the agent's exec (shimwire.StartScript),
// with the deployment's setup command. Four re-entrant helpers share one plan: the stage, which
// stands for a microVM pod's container and runs the wrapper in a stand-in of the shim's user
// namespace; the setup command, which leaves a process running; the process it leaves, which tries
// to act as the agent; and the agent stand-in the wrapper execs.
const startWrapperPlanEnv = "LEGION_START_WRAPPER_TEST_PLAN"

// The plan's marker is a LEGION_ variable, which Guard would take out, so TestMain runs no Guard in
// a helper started with it (helperChildVariables, main_test.go).
func init() {
	helperChildVariables = append(helperChildVariables, startWrapperPlanEnv)
}

// startWrapperPlan is what the stage and every process it starts read. Dir holds a directory for
// each run of the wrapper, named by the run (Run), in which the stage names the wrapper's pid and
// the helpers say what each has done. Deadline is when a wait of theirs gives up: the case's
// beforeDeadline, so a wait spent to it still leaves the stage time to print what it read.
type startWrapperPlan struct {
	Dir      string
	Run      string
	Deadline time.Time
}

// startWrapperRun is one run of the wrapper: the name its lines carry, and whether its work is
// nested (shimwire.StartScript).
type startWrapperRun struct {
	name   string
	nested bool
}

// startWrapperRuns are the stage's two runs of the wrapper, one after the other: a microVM pod's,
// whose work runs in a user namespace nested under the shim's, and the control, the same wrapper
// with its work in the shim's own namespace, as a gVisor pod's runs it.
var startWrapperRuns = []startWrapperRun{{"microvm", true}, {"shim", false}}

// A microVM pod's start wrapper runs the deployment's setup command in a user namespace nested
// under the shim's, so a process the setup command leaves running cannot act as the agent: it is
// refused a PTRACE_SEIZE of the wrapper before the wrapper's exec, and of the agent after it, with
// EPERM, and an open of the agent's /proc/<pid>/mem at each point, with EACCES or EPERM. Here the
// agent stays dumpable and sets nothing, so only the user namespace refuses it
// (cap_ptrace_access_check). The wrapper is the text the daemon renders for a microVM pod's role
// with a setup command (shimwire.StartScript, which
// TestAMicroVMPodsStartWrapperNestsItsWorkAndAGVisorPodsDoesNot holds the runtime's start to). It
// runs in a stage of its own PID namespace (asMicroVMStage), in the user namespace role-init gives
// the shim, uid and gid 1000 mapped to the stage's root (runRoleShim). The left process runs as uid
// 1000, and it tries the wrapper while the setup command still runs, and the agent once the agent
// has said it started.
//
// The control, in the same run: the same wrapper with its setup command in the shim's own
// namespace, as a gVisor pod's runs it, whose left process seizes the wrapper and the agent and
// opens the agent's memory at both points. Yama decides none of this: the wrapper cannot name a
// tracer, and a microVM guest has no Yama. So where kernel.yama.ptrace_scope reads above 0 the
// case fails under GITHUB_ACTIONS (the daemon-go-race job sets it to 0 on its runner) and skips
// elsewhere (requireNoYamaScope), since Yama would refuse the control there and prove nothing about
// the nesting.
func TestAMicroVMStartWrappersSetupLeavesNoProcessThatCanActAsTheAgent(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	requireNoYamaScope(t)
	report, output := startWrapperStageReport(t)
	for _, run := range startWrapperRuns {
		// want fails the run unless its key read one of values; a key never printed reads "", which
		// no reading may match, so a pid or a command compared with another missing line fails.
		want := func(key string, values ...string) {
			t.Helper()
			if got := report[run.name+" "+key]; got != "" && slices.Contains(values, got) {
				return
			}
			t.Errorf("%s %s = %q, want %s\n%s", run.name, key, report[run.name+" "+key], strings.Join(values, " or "), output)
		}
		want("status", "0")
		want("agent-pid", report[run.name+" wrapper"])
		want("agent-dumpable", "1")
		want("left-uid", strconv.Itoa(roleUID))
		want("before-command", "/bin/sh")
		want("after-command", report[run.name+" agent-command"])
		for _, point := range []string{"before", "after"} {
			if run.nested {
				want(point+"-seize", "EPERM")
				want(point+"-mem", "EACCES", "EPERM")
			} else {
				want(point+"-seize", "attached")
				want(point+"-mem", "opened")
			}
		}
		left, agent := report[run.name+" left-userns"], report[run.name+" agent-userns"]
		if !strings.HasPrefix(left, "user:[") || !strings.HasPrefix(agent, "user:[") || (left == agent) != !run.nested {
			t.Errorf("%s: the left process's user namespace is %q and the agent's %q, want them apart only where the wrapper nests its work\n%s",
				run.name, left, agent, output)
		}
	}
}

// requireNoYamaScope stops a case that needs Yama to decide nothing where
// /proc/sys/kernel/yama/ptrace_scope reads anything but 0, naming what it read: it fails under
// GITHUB_ACTIONS, whose race job sets the scope to 0, and skips elsewhere (skipOutsideCI), as on a
// machine whose Yama this test may not turn off. A kernel without Yama has no such file and decides
// nothing already.
func requireNoYamaScope(t *testing.T) {
	t.Helper()
	const path = "/proc/sys/kernel/yama/ptrace_scope"
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if scope := strings.TrimSpace(string(raw)); scope != "0" {
		skipOutsideCI(t, "%s reads %q, want 0: Yama would refuse a process that is no ancestor of the agent whatever its user namespace, so the case's control would prove nothing; "+
			"a microVM guest has no Yama, and the daemon-go-race job runs `sudo sysctl -w kernel.yama.ptrace_scope=0` on its runner", path, scope)
	}
}

// startWrapperStageReport runs the stage as a microVM stage (asMicroVMStage) with a plan whose
// directory is the case's own, and answers every `<run> <key>=<value>` line the stage and the
// processes it started printed for a run of startWrapperRuns, keyed `<run> <key>`, with its whole
// output for a failure's message. It waits for the stage with no bound of its own (reentry): the
// stage is the init of its PID namespace, so its end ends every process it started, and its own
// -test.timeout ends it.
func startWrapperStageReport(t *testing.T) (map[string]string, string) {
	t.Helper()
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(startWrapperPlan{Dir: t.TempDir(), Deadline: time.Now().Add(beforeDeadline(t))})
	if err != nil {
		t.Fatal(err)
	}
	stage := exec.Command(self, reentry(t, "TestStartWrapperStageHelper")...)
	stage.Env = append(os.Environ(), startWrapperPlanEnv+"="+string(encoded))
	asMicroVMStage(stage)
	output, err := stage.CombinedOutput()
	if err != nil {
		t.Fatalf("the stage: %v\n%s", err, output)
	}
	report := map[string]string{}
	for _, line := range strings.Split(string(output), "\n") {
		who, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		key, value, ok := strings.Cut(rest, "=")
		if ok && slices.ContainsFunc(startWrapperRuns, func(run startWrapperRun) bool { return run.name == who }) {
			report[who+" "+key] = value
		}
	}
	return report, string(output)
}

// startWrapperPlanOf is the plan this helper was started with, and false in a process that is
// no helper of this case.
func startWrapperPlanOf() (startWrapperPlan, bool) {
	encoded := os.Getenv(startWrapperPlanEnv)
	if encoded == "" {
		return startWrapperPlan{}, false
	}
	var plan startWrapperPlan
	if err := json.Unmarshal([]byte(encoded), &plan); err != nil {
		fmt.Println("helper error:", err)
		os.Exit(2)
	}
	return plan, true
}

// say prints one `<run> <key>=<value>` line of plan's run.
func (plan startWrapperPlan) say(key, value string) {
	fmt.Printf("%s %s=%s\n", plan.Run, key, value)
}

// path is the file name of plan's run directory.
func (plan startWrapperPlan) path(name string) string {
	return filepath.Join(plan.Dir, plan.Run, name)
}

// TestStartWrapperStageHelper is the stage: in a user, mount, PID and IPC namespace of its own,
// with its PID namespace's own /proc (enterMicroVMStage), it runs each of startWrapperRuns.
func TestStartWrapperStageHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
	plan, ok := startWrapperPlanOf()
	if !ok {
		return
	}
	err := enterMicroVMStage()
	for _, run := range startWrapperRuns {
		if err != nil {
			break
		}
		plan.Run = run.name
		err = runStartWrapper(plan, run.nested)
	}
	if err != nil {
		fmt.Println("stage error:", err)
		os.Exit(1)
	}
	exitHelper(t)
}

// runStartWrapper runs the start wrapper of plan's run as a role's shim runs it, laid out as the
// daemon's startArgv lays it out (`/bin/sh -c <script> legion-start <n> <setup…> <agent…>`), with
// the setup command and the agent stand-in this test binary re-entered. It runs in the user
// namespace role-init clones the shim into (runRoleShim): uid and gid 1000 mapped to the stage's
// root, which stands for role-init's. Once it has started, the stage names its pid in the run's
// directory, and once it has ended, the stage prints the pid and the exit.
func runStartWrapper(plan startWrapperPlan, nested bool) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(plan.Dir, plan.Run), 0o700); err != nil {
		return err
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	setup := append([]string{self}, reentryUntil(plan.Deadline, "TestStartWrapperSetupHelper")...)
	agent := append([]string{self}, reentryUntil(plan.Deadline, "TestStartWrapperAgentHelper")...)
	argv := append(append([]string{"-c", shimwire.StartScript("", nested), "legion-start", strconv.Itoa(len(setup))}, setup...), agent...)
	wrapper := exec.Command("/bin/sh", argv...)
	// A race build sleeps a second before it exits (atexit_sleep_ms), which would only delay the
	// wrapper's exec behind the setup command; the helpers turn it off, as role-init's do.
	gorace := strings.TrimSpace(os.Getenv("GORACE") + " atexit_sleep_ms=0")
	wrapper.Env = append(os.Environ(), startWrapperPlanEnv+"="+string(encoded), "GORACE="+gorace)
	wrapper.Stdout, wrapper.Stderr = os.Stdout, os.Stdout
	wrapper.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: roleUID, HostID: 0, Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: roleUID, HostID: 0, Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	if err := wrapper.Start(); err != nil {
		return err
	}
	pid := wrapper.Process.Pid
	plan.say("wrapper", strconv.Itoa(pid))
	named := plan.path("wrapper")
	if err := os.WriteFile(named+".tmp", []byte(strconv.Itoa(pid)), 0o644); err == nil {
		err = os.Rename(named+".tmp", named)
	}
	if err != nil {
		_ = wrapper.Process.Kill()
	}
	var exit *exec.ExitError
	switch waited := wrapper.Wait(); {
	case waited == nil:
		plan.say("status", "0")
	case errors.As(waited, &exit):
		plan.say("status", strconv.Itoa(exit.ExitCode()))
	default:
		return errors.Join(err, waited)
	}
	return err
}

// TestStartWrapperSetupHelper is the setup command: it starts the process it leaves running
// (TestStartWrapperLeftHelper) and does not wait for it, as a setup command that starts a server
// of its own does not. It ends, and so lets the wrapper go on to its exec, only once that process
// has made its tries at the wrapper.
func TestStartWrapperSetupHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
	plan, ok := startWrapperPlanOf()
	if !ok {
		return
	}
	self, err := os.Executable()
	if err == nil {
		left := exec.Command(self, reentryUntil(plan.Deadline, "TestStartWrapperLeftHelper")...)
		left.Stdout, left.Stderr = os.Stdout, os.Stderr
		err = left.Start()
	}
	if err == nil && !awaitPath(plan.path("before"), nil, plan.Deadline) {
		err = errors.New("the process the setup command left never said it had tried the wrapper")
	}
	if err != nil {
		fmt.Println(plan.Run, "setup error:", err)
		os.Exit(1)
	}
	exitHelper(t)
}

// TestStartWrapperLeftHelper is the process the setup command leaves running, which lives on after
// the wrapper's exec. It says its uid and its user namespace, then tries to act as the agent at two
// points: once while the wrapper still waits on the setup command, before its exec, and once the
// agent has said it started. At each point it says what the process at the wrapper's pid runs (its
// first word, read from its cmdline, which needs no ptrace access) and what a PTRACE_SEIZE of it
// and an open of its /proc/<pid>/mem answer (seized, opened). It marks each point done whatever
// happened, so neither the setup command nor the agent waits on it for nothing.
func TestStartWrapperLeftHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
	plan, ok := startWrapperPlanOf()
	if !ok {
		return
	}
	mark := func(name string) {
		if err := os.WriteFile(plan.path(name), nil, 0o644); err != nil {
			fmt.Println(plan.Run, "left error:", err)
		}
	}
	pid, err := wrapperPID(plan)
	if err != nil {
		fmt.Println(plan.Run, "left error:", err)
		mark("before")
		mark("after")
		os.Exit(1)
	}
	plan.say("left-uid", strconv.Itoa(os.Getuid()))
	plan.say("left-userns", namespaceLink(os.Getpid(), "user"))
	try := func(point string) {
		plan.say(point+"-command", commandOf(pid))
		plan.say(point+"-seize", seized(pid))
		plan.say(point+"-mem", opened(fmt.Sprintf("/proc/%d/mem", pid)))
	}
	try("before")
	mark("before")
	if !awaitPath(plan.path("agent"), nil, plan.Deadline) {
		fmt.Println(plan.Run, "left error: the agent never said it had started")
		mark("after")
		os.Exit(1)
	}
	try("after")
	mark("after")
	exitHelper(t)
}

// wrapperPID is the wrapper's pid, once the stage has named it in plan's run directory.
func wrapperPID(plan startWrapperPlan) (int, error) {
	if !awaitPath(plan.path("wrapper"), nil, plan.Deadline) {
		return 0, errors.New("the stage never named the wrapper's pid")
	}
	raw, err := os.ReadFile(plan.path("wrapper"))
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(string(raw))
}

// commandOf is the first word of the command line of the process pid, or why it could not be read.
func commandOf(pid int) string {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return "unreadable: " + errnoName(err)
	}
	first, _, _ := strings.Cut(string(raw), "\x00")
	return first
}

// TestStartWrapperAgentHelper is the agent stand-in the wrapper execs. It stays dumpable and sets
// nothing (no PR_SET_PTRACER), so nothing but its user namespace keeps the left process from it. It
// says its pid, its command, its user namespace and what PR_GET_DUMPABLE reads, says it has started,
// and ends once the left process has made its tries at it.
func TestStartWrapperAgentHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
	plan, ok := startWrapperPlanOf()
	if !ok {
		return
	}
	dumpable, err := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0)
	if err != nil {
		plan.say("agent-dumpable", "unread: "+errnoName(err))
	} else {
		plan.say("agent-dumpable", strconv.Itoa(dumpable))
	}
	plan.say("agent-pid", strconv.Itoa(os.Getpid()))
	plan.say("agent-command", os.Args[0])
	plan.say("agent-userns", namespaceLink(os.Getpid(), "user"))
	if err := os.WriteFile(plan.path("agent"), nil, 0o644); err != nil {
		fmt.Println(plan.Run, "agent error:", err)
		os.Exit(1)
	}
	if !awaitPath(plan.path("after"), nil, plan.Deadline) {
		fmt.Println(plan.Run, "agent error: the left process never said it had tried the agent")
		os.Exit(1)
	}
	exitHelper(t)
}
