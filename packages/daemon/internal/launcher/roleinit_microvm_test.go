//go:build linux

package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

// The cases of a microVM pod's role-init (RoleInitConfig.MicroVM): its namespaces are a user, mount
// and IPC namespace with no PID namespace of their own, it keeps the container's /proc, and its home
// layer is a memory filesystem of its own. Each case runs its roles in a stage of their own PID
// namespace (roleStageAttr), never in the test process's: a microVM role-init shares its starter's
// PID namespace, so whatever it signals there is the stage's alone. The stage has an IPC namespace
// of its own too, as a container has, so the message queue it makes stands for the container's and
// lands in no namespace of the machine's.
//
// Three re-entrant helpers: the stage, which builds a role layout on a memory filesystem of its own
// and runs the case's generations through role-init in microVM mode; the agent, the stand-in shim
// role-init starts, which reports what its role reaches; and the probe, which a role's agent or the
// stage starts as a process of its own namespaces and which reports what it can open.
const (
	microVMStageEnv    = "LEGION_ROLE_INIT_TEST_MICROVM_STAGE"
	microVMAgentEnv    = "LEGION_ROLE_INIT_TEST_MICROVM_AGENT"
	microVMProbeEnv    = "LEGION_ROLE_INIT_TEST_MICROVM_PROBE"
	microVMRecorderEnv = "LEGION_ROLE_INIT_TEST_MICROVM_RECORDER"
)

// Each helper of this file is the test binary re-executed with its own LEGION_ marker, which Guard
// would take out, so TestMain runs none in such a child (helperChildVariables, main_test.go).
func init() {
	helperChildVariables = append(helperChildVariables, microVMStageEnv, microVMAgentEnv, microVMProbeEnv, microVMRecorderEnv)
}

// microVMPlan is what the stage builds and runs: a role layout under Mount, which it covers with a
// memory filesystem of its own, and the generations of Case, with Row the stop path's state row
// where Case is "state". Deadline is when a wait of the stage's or of its agents' gives up: the
// case's beforeDeadline, which ends before the stage's own -test.timeout (reentry), so a wait spent
// to it still leaves the stage its time to print what it read.
type microVMPlan struct {
	Mount    string
	Case     string
	Row      microVMRow
	Deadline time.Time
}

// microVMAgentPlan is what one generation's agent reports on: its case, the label its lines carry,
// its role and the sibling role whose directory it must not reach, the cover its namespace is built
// over, the paths a role's namespace replaces with the kind of each (the inventory), the
// directory both roles and the stage share to say when each is ready (the /proc case), in a
// state row, what its shim does and whether the session process it leaves ignores SIGTERM
// (microVMRow), and in the dumpable case whether it makes itself not dumpable.
type microVMAgentPlan struct {
	Case        string
	Label       string
	Role        string
	Sibling     string
	Cover       RoleCover
	Paths       []microVMPath
	Control     string
	Shim        string
	IgnoreTerm  bool
	NotDumpable bool
	Deadline    time.Time
}

// microVMPath is one path a role's namespace replaces, as the stage resolved it, with what its
// namespace puts there.
type microVMPath struct {
	Path string
	Kind roleReplacementKind
}

// microVMProbe is what the probe opens: each path by its name, which its line under Label carries,
// and, where Act names a process, what it reads when it tries to act as that process (actAs).
type microVMProbe struct {
	Label string
	Opens []microVMOpen
	Act   int
}

type microVMOpen struct{ Name, Path string }

// microVMMarker is the file the stage plants in its own view of each path a role's namespace
// replaces, and microVMOwnMarker the one it plants in the role's own directory a path is bound from:
// the inventory reads which of the two the role sees.
const (
	microVMMarker    = "inventory-marker"
	microVMOwnMarker = "inventory-own"
)

// Every path a microVM role's own mount namespace replaces is its own, but /proc, where it keeps
// the container's: the stage walks the one list role-init builds the namespace from
// (RoleCover.replaced), plants a file of the container's in its own view of each path and one in
// the role's own directory a path is bound from, holds a terminal of its own open and makes a
// message queue of its own IPC namespace, and the role's agent reads each path back. A path added
// to the list is read here with no edit; a kind of replacement added to it fails here by name until
// this case knows what the role should see there. What the role should see, by kind: at a bind,
// the role's own directory and not the container's; at its home, an overlay; at a memory
// filesystem, its pseudo-terminals, its message queues and a cover, none of what the container
// holds there; and at /proc the container's own procfs, the stage's, by its device.
func TestEveryPathAMicroVMRolesNamespaceReplacesIsItsOwn(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "inventory"})
	if report["stage status"] != "0" {
		t.Fatalf("the role's status = %q, want its agent's own exit 0\n%s", report["stage status"], output)
	}
	replaced, err := strconv.Atoi(report["stage replaced"])
	if err != nil || replaced == 0 {
		t.Fatalf("the stage says the list holds %q paths, want a count\n%s", report["stage replaced"], output)
	}
	walked, skipped := 0, 0
	for _, key := range slices.Sorted(maps.Keys(report)) {
		if strings.HasPrefix(key, "stage skipped:") {
			skipped++
			t.Logf("%s=%s", key, report[key])
			continue
		}
		path, ok := strings.CutPrefix(key, "stage kind:")
		if !ok {
			continue
		}
		walked++
		kind, err := strconv.Atoi(report[key])
		if err != nil {
			t.Errorf("the stage gave %s the kind %q, want a number\n%s", path, report[key], output)
			continue
		}
		// Each reading the kind is held to, the stage's and the agent's, is there and is a
		// reading: a view the reader could not list is `unreadable: …`, and one never reported
		// is no list at all, either of which the comparisons below would take for an empty view.
		what := "view"
		switch roleReplacementKind(kind) {
		case roleProc:
			what = "dev"
		case roleOverlaid:
			what = "fs"
		}
		readable := true
		for _, who := range []string{"stage", "agent"} {
			if who == "stage" && what == "fs" {
				continue
			}
			got, reported := report[who+" "+what+":"+path]
			if !reported || strings.HasPrefix(got, "unreadable:") {
				t.Errorf("%s %s of %s = %q (reported: %t), want a reading of it\n%s", who, what, path, got, reported, output)
				readable = false
			}
		}
		if !readable {
			continue
		}
		stageView, agentView := listed(report["stage view:"+path]), listed(report["agent view:"+path])
		switch roleReplacementKind(kind) {
		case roleProc:
			if stage, agent := report["stage dev:"+path], report["agent dev:"+path]; stage == "" || agent != stage {
				t.Errorf("%s is device %q in the role and %q in the stage, want the stage's own procfs: a microVM role keeps the container's /proc\n%s", path, agent, stage, output)
			}
		case roleOverlaid:
			if mounted := report["agent fs:"+path]; mounted != "overlay" {
				t.Errorf("%s is a %q mount in the role, want its own overlay\n%s", path, mounted, output)
			}
		case roleBound:
			if !slices.Contains(agentView, microVMOwnMarker) || slices.Contains(agentView, microVMMarker) {
				t.Errorf("the role sees %v at %s, want its own directory's %s and not the container's %s\n%s", agentView, path, microVMOwnMarker, microVMMarker, output)
			}
		case roleMemory, roleTerminals, roleQueues, roleHidden:
			// A pts directory holds its ptmx in every instance, the role's own as the container's.
			stageView, agentView = slices.DeleteFunc(stageView, isPtmx), slices.DeleteFunc(agentView, isPtmx)
			if len(stageView) == 0 {
				t.Errorf("the stage holds nothing at %s, so the role's view of it shows nothing\n%s", path, output)
			}
			for _, name := range agentView {
				if slices.Contains(stageView, name) {
					t.Errorf("the role sees the container's %s at %s (the role %v, the stage %v), want none of what the container holds there\n%s", name, path, agentView, stageView, output)
				}
			}
		default:
			t.Errorf("%s is replaced with a kind %d this case does not read: say here what a microVM role sees there\n%s", path, kind, output)
		}
	}
	if walked+skipped != replaced {
		t.Errorf("the stage read %d paths and passed over %d of the %d the list holds, want every one\n%s", walked, skipped, replaced, output)
	}
}

// isPtmx reports whether name is a pts directory's ptmx.
func isPtmx(name string) bool { return name == "ptmx" }

// listed is the names of one view line (namesIn).
func listed(view string) []string {
	if view == "" {
		return nil
	}
	return strings.Split(view, ",")
}

// A microVM role runs in a user, mount and IPC namespace of its own and in the stage's PID
// namespace, reading the stage's own procfs at /proc, with a role-init that is no init; its home
// layer is an overlay with userxattr whose upper and work directories are on a memory filesystem of
// the role's own, of homeLayerOptions' size, in which a directory renames; the stage sees no memory
// filesystem at that layer's directory and no file of what the agent wrote under its home anywhere
// under the role's directory of the role-homes volume, while what it wrote in /tmp and /var/tmp
// lands in the role's own temporary directories there; and it keeps the gVisor role's cover over
// the roles directory and the home mounts, its own pseudo-terminals and its own message queues.
// The role's second generation starts without what its first wrote under its home and with what
// it wrote in its own config home. A sibling role's user namespace and the role's are apart:
// neither is the other's nor an ancestor of it.
func TestAMicroVMRoleRunsInNamespacesOfItsOwnWithoutAPIDNamespace(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "namespaces"})
	requireReadings(t, report, output, []reading{
		{"stage status", "0", "role-init reports its agent's own exit"},
		{"agent home-fs", "overlay", "the role's home is an overlay of its own"},
		{"agent home-userxattr", "yes", "the home overlay is mounted with userxattr"},
		{"agent layer-fs", "tmpfs", "the home overlay's upper and work directories are on a memory filesystem"},
		{"agent layer-size", "262144k", "that memory filesystem is homeLayerOptions' 256 MiB"},
		{"agent home-dir-rename", "ok", "the role renames a directory on its home layer"},
		{"stage home-layer-mounts", "0", "the stage sees no memory filesystem at the home layer's directory: it is the role's mount namespace's alone"},
		{"stage home-layer-entries", "0", "the home layer's directory is empty in the stage's view"},
		{"stage home-write", "absent", "nothing the agent wrote under its home is anywhere under the role's directory of the role-homes volume"},
		{"stage container-home", "absent", "what the agent wrote under its home is not in the container's home"},
		{"stage upper-tmp", "present", "what the agent wrote in /tmp landed in the role's own temporary directory on the role-homes volume"},
		{"stage upper-var-tmp", "present", "what the agent wrote in /var/tmp landed in the role's own temporary directory on the role-homes volume"},
		{"stage container-tmp", "absent", "what the agent wrote in /tmp is not in the container's /tmp"},
		{"agent roles-entries", "0", "the roles directory is covered by an empty filesystem"},
		{"agent sibling", "absent", "no sibling role's directory is reachable"},
		{"agent own-launcher-token", "absent", "no launcher token is reachable, the role's own included"},
		{"agent uncover", "refused", "the role cannot uncover the roles directory from a namespace of its own"},
		{"agent home-mounts-view", "0", "the container's view of the home's volumes is covered"},
		{"agent pts-entries", "0", "the role's /dev/pts holds none of the container's terminals"},
		{"agent pty", "opened", "the role's agent can open a terminal of its own"},
		{"agent pts-own", "1", "the terminal the role opened is in its own /dev/pts"},
		{"stage own-config-planted", "present", "what the agent wrote in its config home landed in the role's own config home"},
		{"stage2 status", "0", "the second generation's role-init reports its agent's own exit"},
		{"agent2 home-carryover", "absent", "what the first generation wrote under its home went with that generation's memory filesystem"},
		{"agent2 config-carryover", "present", "what the first generation wrote in its own config home is still there"},
		{"agent2 layer-fs", "tmpfs", "the second generation's home layer is a memory filesystem of its own too"},
		{"stage-sibling status", "0", "the sibling's role-init reports its agent's own exit"},
		{"agent-sibling sibling", "absent", "the sibling reaches no other role's directory"},
		{"agent-sibling roles-entries", "0", "the sibling's roles directory is covered too"},
		{"stage roles-user-namespaces", "apart", "neither role's user namespace is the other's or an ancestor of it"},
	})
	// The namespaces: the agent's PID namespace is the stage's, and its user, mount and IPC
	// namespaces are its role's own.
	if stage, agent := report["stage ns-pid"], report["agent ns-pid"]; stage == "" || agent != stage {
		t.Errorf("the agent's PID namespace is %q and the stage's %q, want the stage's: a microVM role has no PID namespace of its own\n%s", agent, stage, output)
	}
	for _, kind := range []string{"user", "mnt", "ipc"} {
		if stage, agent := report["stage ns-"+kind], report["agent ns-"+kind]; stage == "" || agent == "" || agent == stage {
			t.Errorf("the agent's %s namespace is %q and the stage's %q, want one of the role's own\n%s", kind, agent, stage, output)
		}
	}
	if stage, agent := report["stage proc-dev"], report["agent proc-dev"]; stage == "" || agent != stage {
		t.Errorf("the agent's /proc is device %q and the stage's %q, want the stage's own procfs: role-init mounts no /proc in microVM mode\n%s", agent, stage, output)
	}
	if stage, agent := report["stage role-init-pid"], report["agent role-init-pid"]; stage == "" || agent != stage || agent == "1" {
		t.Errorf("role-init is pid %q to its agent and %q to the stage, want one pid, not 1: role-init is no init in microVM mode\n%s", agent, stage, output)
	}
	if layer := report["stage home-layer"]; layer == "" || report["agent home-upper-layer"] != layer || report["agent home-work-layer"] != layer {
		t.Errorf("the home overlay's upper directory is under %q and its work directory under %q, want both on the memory filesystem at %q\n%s",
			report["agent home-upper-layer"], report["agent home-work-layer"], layer, output)
	}
	// The lines the readings came from, which the mountinfo fixture of
	// TestMountOptionsReadsTheTypeAndSuperOptionsOfTheMountAtAPath stands for.
	t.Logf("the home overlay's mountinfo line: %s", report["agent home-line"])
	t.Logf("the home layer's mountinfo line: %s", report["agent layer-line"])
	if report["stage mqueue"] == "present" {
		requireReadings(t, report, output, []reading{
			{"agent container-queue", "absent", "the role's /dev/mqueue shows none of the container's queues"},
			{"agent own-queue", "made", "the role can make a queue in its own /dev/mqueue"},
			{"stage role-queue", "absent", "the container's /dev/mqueue shows none of the role's queues"},
		})
	} else if report["stage mqueue"] != "absent" {
		t.Errorf("stage mqueue = %q, want present or absent\n%s", report["stage mqueue"], output)
	}
}

// A microVM role cannot reach another role's processes or the launcher's through the container's
// /proc, though every one of them runs as one uid outside: its user namespace is one of its own, and
// Linux opens another process's root, cwd, descriptors, environment and memory, and lets a process
// attach to it with ptrace, only from inside that process's user namespace or with CAP_SYS_PTRACE
// there (cap_ptrace_access_check). Two roles run in one stage, the stage standing for the launcher:
// role A's agent opens each of those of role B's agent and of the stage, PID 1 of the stage's PID
// namespace, each refused with EACCES or EPERM, and its PTRACE_SEIZE of each is refused with EPERM.
// The controls, in the same run, show each refusal is the user namespace's rather than a file that
// is not there or not readable: a child of B's agent, in B's agent's own user namespace, opens B's
// agent's root and environment; the stage, which owns B's namespaces, opens them too and seizes B's
// agent and lets it go; and a child of the stage, in the stage's user namespace, opens the stage's
// root and environment. Yama, where it is on (ptrace_scope 1 on the CI runner), refuses a
// non-ancestor's memory and attach as well, so those rows prove the refusal and not which check
// made it. Once the stage releases both agents, each role-init reports its own agent's exit 0:
// whichever ends first signals no process of the other role's.
func TestAMicroVMRoleCannotReachAnotherRolesOrTheLaunchersProcessesThroughProc(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "proc"})
	for _, target := range []string{"b", "stage"} {
		for _, file := range []string{"root", "cwd", "fd0", "environ", "mem"} {
			key := "agent-a " + target + "-" + file
			if got := report[key]; got != "EACCES" && got != "EPERM" {
				t.Errorf("%s = %q, want EACCES or EPERM: role A's agent opened what its user namespace should keep it from\n%s", key, got, output)
			}
		}
		if key := "agent-a " + target + "-seize"; report[key] != "EPERM" {
			t.Errorf("%s = %q, want EPERM: role A's agent attached to a process outside its user namespace\n%s", key, report[key], output)
		}
	}
	for _, want := range []struct{ key, why string }{
		{"agent-b-child b-root", "a process in B's agent's own user namespace opens B's agent's root"},
		{"agent-b-child b-environ", "a process in B's agent's own user namespace opens B's agent's environment"},
		{"stage b-root", "the stage, which owns B's namespaces, opens B's agent's root"},
		{"stage b-environ", "the stage, which owns B's namespaces, opens B's agent's environment"},
		{"stage-child stage-root", "a process in the stage's own user namespace opens the stage's root"},
		{"stage-child stage-environ", "a process in the stage's own user namespace opens the stage's environment"},
	} {
		if got := report[want.key]; got != "opened" {
			t.Errorf("%s = %q, want opened: %s, so a refusal of role A's agent is its user namespace's\n%s", want.key, got, want.why, output)
		}
	}
	if got := report["stage b-seize"]; got != "attached" {
		t.Errorf("stage b-seize = %q, want attached: the stage seizes B's agent and lets it go, so role A's refusal is its user namespace's\n%s", got, output)
	}
	// Each role-init ends its own role alone: the other's still reports its agent's exit.
	for _, key := range []string{"stage-a status", "stage-b status"} {
		if got := report[key]; got != "0" {
			t.Errorf("%s = %q, want 0: each role's role-init reports its agent's own exit, whichever role ends first\n%s", key, got, output)
		}
	}
}

// A microVM role-init run by hand refuses before it mounts anything or starts any process: in this
// test's own user namespace (0 0 4294967295 on the CI runner) and in a user namespace that maps
// 1000 0 1, as a role's shim runs in (runRoleShim), it exits RoleInitSetupFailedExit naming the
// launcher and the map it read, its shim, a shell that would leave a file, never ran, and it made no
// directory of the role's on the role-homes volume. The first runs in this test's PID namespace,
// which no microVM role-init may share: it refuses there before it does anything at all, and a test
// process whose own map is the launcher's one-uid kind, where it would not, skips the case.
func TestAMicroVMRoleInitRunByHandStartsNothing(t *testing.T) {
	t.Parallel()
	own, err := os.ReadFile("/proc/self/uid_map")
	if err != nil {
		t.Fatal(err)
	}
	if launcherUIDMap(string(own)) {
		skipOutsideCI(t, "this test process's user namespace maps one uid, %q, as the launcher's clone does, so a role-init run here would not refuse", own)
	}
	t.Run("in this test's own user namespace", func(t *testing.T) {
		if err := helperCopyRefusal(); err != nil {
			t.Fatal(err)
		}
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		cover := RoleCover{
			RolesDir: filepath.Join(dir, "roles"), Home: filepath.Join(dir, "home"),
			HomeMounts: filepath.Join(dir, "home-mounts"), FixedRoot: filepath.Join(dir, "fixed"),
		}
		shim := filepath.Join(dir, "shim-ran")
		code, said, err := roleInitByHand(t, self, byHandConfig(cover, shim), nil)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for line := range strings.Lines(string(own)) {
			lines = append(lines, strings.Join(strings.Fields(line), " "))
		}
		read := strings.Join(lines, "; ")
		if code != RoleInitSetupFailedExit || !strings.Contains(said, "role-init: runs only under the launcher") || !strings.Contains(said, strconv.Quote(read)) {
			t.Errorf("role-init in microVM mode in this test's user namespace: exit %d, %q; want exit %d naming the launcher and the map %q", code, said, RoleInitSetupFailedExit, read)
		}
		if got := presence(shim); got != "absent" {
			t.Errorf("the shim's file is %s, want absent: role-init started its shim", got)
		}
		if got := presence(filepath.Join(cover.RolesDir, RoleHomesDir)); got != "absent" {
			t.Errorf("the role-homes directory is %s, want absent: role-init began to set the role up", got)
		}
	})
	t.Run("in a user namespace that maps 1000 0 1", func(t *testing.T) {
		requireRoleNamespaces(t)
		report, output := microVMStageReport(t, microVMPlan{Case: "by-hand"})
		if report["stage by-hand-exit"] != strconv.Itoa(RoleInitSetupFailedExit) || !strings.Contains(report["stage by-hand-said"], "role-init: runs only under the launcher") ||
			!strings.Contains(report["stage by-hand-said"], `"1000 0 1"`) {
			t.Errorf("role-init in microVM mode in a namespace that maps 1000 0 1: exit %q, %q; want exit %d naming the launcher and that map\n%s",
				report["stage by-hand-exit"], report["stage by-hand-said"], RoleInitSetupFailedExit, output)
		}
		if report["stage by-hand-shim"] != "absent" {
			t.Errorf("the shim's file is %q, want absent: role-init started its shim\n%s", report["stage by-hand-shim"], output)
		}
		if report["stage by-hand-homes"] != "absent" {
			t.Errorf("the role-homes directory is %q, want absent: role-init began to set the role up\n%s", report["stage by-hand-homes"], output)
		}
	})
}

// byHandConfig is a microVM role-init's configuration over cover whose shim, were it ever started,
// leaves the file shim.
func byHandConfig(cover RoleCover, shim string) RoleInitConfig {
	return RoleInitConfig{
		RoleCover: cover, Role: "a", Generation: 1, StatusFD: roleStatusFD, MicroVM: true,
		Argv: []string{"/bin/sh", "-c", ": >" + shim},
	}
}

// roleInitByHand runs role-init for cfg, this binary re-entered as TestRoleInitHelper, as a person
// would run it rather than through the launcher's clone: in the namespaces attr makes, or in its
// starter's own with attr nil, with a status pipe at the descriptor cfg names. It answers role-init's
// exit status and everything it printed.
func roleInitByHand(t *testing.T, self string, cfg RoleInitConfig, attr *syscall.SysProcAttr) (int, string, error) {
	argv, extra, err := roleInitHelperLaunch(t, self)(cfg)
	if err != nil {
		return 0, "", err
	}
	read, write, err := os.Pipe()
	if err != nil {
		return 0, "", err
	}
	defer read.Close()
	var output bytes.Buffer
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = mergeEnv(os.Environ(), extra)
	cmd.ExtraFiles = []*os.File{write}
	cmd.Stdout, cmd.Stderr = &output, &output
	cmd.SysProcAttr = attr
	err = cmd.Run()
	_ = write.Close()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, output.String(), nil
	case errors.As(err, &exit):
		return exit.ExitCode(), output.String(), nil
	}
	return 0, output.String(), err
}

// A microVM role-init's descendants are listed every process after its ancestors, by depth and then
// by pid, which is the order its stop signals them in (descendantsIn): a process of role-init's own
// subtree whose parent is a zombie still counts, each one's depth is its parent chain's length, and
// neither a process outside the subtree nor a chain that loops without reaching role-init is in it.
func TestARoleInitsDescendantsAreListedEveryProcessAfterItsAncestors(t *testing.T) {
	t.Parallel()
	const self = 10
	read := map[int]descendant{}
	for _, process := range []descendant{
		{pid: self, parent: 1, live: true},
		// A shell's loop: the shell, its sleep, and a sleep of the sleep's.
		{pid: 40, parent: self, live: true},
		{pid: 12, parent: 40, live: true},
		{pid: 11, parent: 12, live: true},
		{pid: 50, parent: self, live: true},
		// A zombie child of role-init's and a live child of a zombie's.
		{pid: 60, parent: self},
		{pid: 61, parent: 60, live: true},
		// Outside the subtree: the container's other processes and a chain that loops.
		{pid: 20, parent: 1, live: true},
		{pid: 21, parent: 20, live: true},
		{pid: 30, parent: 31, live: true},
		{pid: 31, parent: 30, live: true},
	} {
		read[process.pid] = process
	}
	want := []descendant{
		{pid: 40, parent: self, depth: 1, live: true},
		{pid: 50, parent: self, depth: 1, live: true},
		{pid: 60, parent: self, depth: 1},
		{pid: 12, parent: 40, depth: 2, live: true},
		{pid: 61, parent: 60, depth: 2, live: true},
		{pid: 11, parent: 12, depth: 3, live: true},
	}
	if got := descendantsIn(read, self); !slices.Equal(got, want) {
		t.Errorf("descendantsIn = %+v, want %+v", got, want)
	}
}

// A process lives while any of its threads does (liveTask): a leader whose own stat says it runs
// is its own live task; a leader its stat shows exited (Z, or X as it goes), which is how Linux
// shows a thread-group leader that has exited ahead of its other threads, lives through any other
// thread whose own stat says it runs, which liveTask names; and a process every thread of which has
// exited, or that has no thread list left to read, is gone. The tree is a fake /proc of the case's
// own in the kernel's layout, <pid>/stat and <pid>/task/<tid>/stat, each with a command that holds
// a space and a parenthesis, so the state is read past the command (statStateParentAndGroup).
func TestAProcessLivesWhileAnyOfItsThreadsDoes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stat := func(path string, pid int, state string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, fmt.Appendf(nil, "%d (a b)) %s 1 %d 0 0\n", pid, state, pid), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		pid     int
		leader  string
		threads map[int]string
		want    int
	}{
		{"a running leader", 100, "S", map[int]string{100: "S", 101: "Z"}, 100},
		{"an exited leader whose other thread runs", 200, "Z", map[int]string{200: "Z", 201: "Z", 202: "R"}, 202},
		{"a dying leader whose other thread sleeps", 300, "X", map[int]string{300: "X", 301: "D"}, 301},
		{"an exited leader whose threads have all exited", 400, "Z", map[int]string{400: "Z", 401: "X"}, 0},
		{"an exited leader with no thread list", 500, "Z", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(root, strconv.Itoa(tc.pid))
			stat(filepath.Join(dir, "stat"), tc.pid, tc.leader)
			for tid, state := range tc.threads {
				stat(filepath.Join(dir, "task", strconv.Itoa(tid), "stat"), tid, state)
			}
			state, _, _, ok := statStateParentAndGroup(root, tc.pid)
			if !ok || state != tc.leader {
				t.Fatalf("the leader's stat reads %q (ok %t), want %q", state, ok, tc.leader)
			}
			if got := liveTask(root, tc.pid, state); got != tc.want {
				t.Errorf("liveTask = %d, want %d", got, tc.want)
			}
		})
	}
}

// launcherUIDMap admits exactly one line `0 <id> 1`, its columns padded as the kernel writes them,
// and nothing else: the machine's own map, a role shim's, two lines and an empty map are refused.
func TestLauncherUIDMapAdmitsTheOneUIDMapOfTheLaunchersCloneAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		admitted   bool
	}{
		{"the launcher's clone, as the kernel pads it", "         0       1000          1\n", true},
		{"the launcher's clone, unpadded", "0 1000 1", true},
		{"the machine's own namespace", "         0          0 4294967295\n", false},
		{"a role shim's namespace", "      1000          0          1\n", false},
		{"two lines", "         0       1000          1\n         1     100000      65536\n", false},
		{"an empty map", "", false},
	} {
		if got := launcherUIDMap(tc.text); got != tc.admitted {
			t.Errorf("launcherUIDMap of %s (%q) = %v, want %v", tc.name, tc.text, got, tc.admitted)
		}
	}
}

// mountOptions' reader takes a mount's filesystem type and super options from the two fields after
// the lone `-` that ends a mountinfo line's optional fields, whatever optional fields come before
// it, finds a mount point the table escapes by its own name, reads the last mount the table lists at
// a path, and finds nothing at a path no mount is at. The lines are written in mountinfo's format
// (proc_pid_mountinfo(5)) as Linux writes a microVM role's home overlay and its home layer;
// TestAMicroVMRoleRunsInNamespacesOfItsOwnWithoutAPIDNamespace logs the two lines it matched on the
// runner, which may stand in for these.
func TestMountOptionsReadsTheTypeAndSuperOptionsOfTheMountAtAPath(t *testing.T) {
	t.Parallel()
	const table = `930 921 8:1 /home /mnt/home rw,relatime shared:1 - ext4 /dev/sda1 rw,discard
941 935 0:118 / /mnt/home rw,relatime - overlay overlay rw,lowerdir=/mnt/home,upperdir=/mnt/roles/.homes/a/home-layer/upper,workdir=/mnt/roles/.homes/a/home-layer/work,userxattr
936 935 0:117 / /mnt/roles/.homes/a/home-layer rw,relatime master:412 - tmpfs tmpfs rw,size=262144k,mode=755,uid=1001,gid=118,inode64
950 935 0:120 / /mnt/a\040b rw - tmpfs tmpfs rw,size=1024k
`
	for _, tc := range []struct {
		path, fstype, options string
		found                 bool
	}{
		{"/mnt/home", "overlay", "rw,lowerdir=/mnt/home,upperdir=/mnt/roles/.homes/a/home-layer/upper,workdir=/mnt/roles/.homes/a/home-layer/work,userxattr", true},
		{"/mnt/roles/.homes/a/home-layer", "tmpfs", "rw,size=262144k,mode=755,uid=1001,gid=118,inode64", true},
		{"/mnt/a b", "tmpfs", "rw,size=1024k", true},
		{"/mnt/none", "", "", false},
	} {
		fstype, options, line, found := mountOptionsIn(table, tc.path)
		if fstype != tc.fstype || options != tc.options || found != tc.found || found && !strings.Contains(table, line) {
			t.Errorf("the mount at %s reads %q %q (found %v, line %q), want %q %q (found %v)", tc.path, fstype, options, found, line, tc.fstype, tc.options, tc.found)
		}
	}
	if got := mountOption("rw,size=262144k,mode=755,inode64", "size"); got != "262144k" {
		t.Errorf("the size of rw,size=262144k,mode=755,inode64 reads %q, want 262144k", got)
	}
	if got := mountOption("rw,lowerdir=/a,userxattr", "userxattr"); got != "" {
		t.Errorf("a flag option reads the value %q, want none", got)
	}
	if !mountFlag("rw,lowerdir=/a,userxattr", "userxattr") || mountFlag("rw,size=1024k,userxattrs", "userxattr") {
		t.Error("mountFlag reads userxattr other than as the one option of that name")
	}
}

// mountOptions is the filesystem type and the super options of the mount at path in this
// process's /proc/self/mountinfo, and the line they were read from (mountOptionsIn).
func mountOptions(path string) (fstype, options, line string, err error) {
	table, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", "", "", err
	}
	fstype, options, line, found := mountOptionsIn(string(table), path)
	if !found {
		return "", "", "", fmt.Errorf("this process's mountinfo lists no mount at %s", path)
	}
	return fstype, options, line, nil
}

// mountOptionsIn is the filesystem type and the super options of the mount at path in table, a
// whole mountinfo, with the line they are on: the first and third fields after the lone `-` that
// ends a line's optional fields (proc_pid_mountinfo(5)), the source between them aside. A mount
// point is read through mountinfo's escapes (unescapeMount). Of several mounts at path it reads the
// one the table lists last, which Linux lists after the mounts it covers.
func mountOptionsIn(table, path string) (fstype, options, line string, found bool) {
	for each := range strings.Lines(table) {
		fields := strings.Fields(each)
		if len(fields) < 10 || unescapeMount(fields[4]) != path {
			continue
		}
		dash := slices.Index(fields[6:], "-")
		if dash < 0 || 6+dash+3 >= len(fields) {
			continue
		}
		fstype, options, line, found = fields[6+dash+1], fields[6+dash+3], strings.TrimSpace(each), true
	}
	return fstype, options, line, found
}

// mountOption is the value of one comma-separated option in options, "" for a flag with no value
// or for an option options does not hold.
func mountOption(options, name string) string {
	for _, option := range strings.Split(options, ",") {
		if key, value, _ := strings.Cut(option, "="); key == name {
			return value
		}
	}
	return ""
}

// mountFlag reports whether options holds the option name, with or without a value.
func mountFlag(options, name string) bool {
	return slices.ContainsFunc(strings.Split(options, ","), func(option string) bool {
		key, _, _ := strings.Cut(option, "=")
		return key == name
	})
}

// microVMStageReport runs the stage of plan as a microVM stage (asMicroVMStage), with its layout
// on stageMountPoint and the case's beforeDeadline as the plan's Deadline, and answers every
// `<who> <key>=<value>` line it and its roles printed (reported), with its whole output for a
// failure's message. It waits for the stage to end with no bound of its own (reentry): the stage
// is the init of its PID namespace, so its end ends every process of its roles, and its own
// -test.timeout ends it.
func microVMStageReport(t *testing.T, plan microVMPlan) (map[string]string, string) {
	t.Helper()
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	plan.Mount = stageMountPoint(t)
	plan.Deadline = time.Now().Add(beforeDeadline(t))
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	stage := exec.Command(self, reentry(t, "TestMicroVMRoleStageHelper")...)
	stage.Env = append(os.Environ(), microVMStageEnv+"="+string(encoded))
	asMicroVMStage(stage)
	output, err := stage.CombinedOutput()
	if err != nil {
		t.Fatalf("the stage: %v\n%s", err, output)
	}
	return reported(string(output)), string(output)
}

// asMicroVMStage starts stage, a copy of this test binary that stands for a microVM pod's
// container, in a user, mount, PID and IPC namespace of its own (roleStageAttr, with the IPC
// namespace a container has), and has its wait read its output for a second more at most once it
// has exited: a process that still held the pipe would otherwise hold that wait. The stage is the
// init of its PID namespace, so its end ends every process it started there. Each microVM case
// starts its stage so (microVMStageReport, runInMicroVMStage), and the stage then enters itself
// (enterMicroVMStage).
func asMicroVMStage(stage *exec.Cmd) {
	attr := roleStageAttr()
	attr.Cloneflags |= syscall.CLONE_NEWIPC
	stage.SysProcAttr = attr
	stage.WaitDelay = time.Second
}

// enterMicroVMStage is a microVM stage's first act (asMicroVMStage): its mounts held to itself,
// and its PID namespace's own /proc mounted (stageOwnProc), through which the stage and the roles
// it runs read the stage's processes alone, as a microVM pod's processes read the container's.
func enterMicroVMStage() error {
	if err := privateMounts(); err != nil {
		return err
	}
	return stageOwnProc()
}

// TestMicroVMRoleStageHelper is the stage of this file's cases: it builds a role layout on a memory
// filesystem of its own under the plan's directory and runs the plan's case over it.
func TestMicroVMRoleStageHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
	encoded := os.Getenv(microVMStageEnv)
	if encoded == "" {
		return
	}
	var plan microVMPlan
	err := json.Unmarshal([]byte(encoded), &plan)
	if err == nil {
		err = runMicroVMStage(t, plan)
	}
	if err != nil {
		fmt.Println("stage error:", err)
		os.Exit(1)
	}
	exitHelper(t)
}

// microVMStage is one stage's run: its test binary, its plan, and the cover of the layout it built.
type microVMStage struct {
	t     *testing.T
	plan  microVMPlan
	cover RoleCover
}

func runMicroVMStage(t *testing.T, plan microVMPlan) error {
	if err := enterMicroVMStage(); err != nil {
		return err
	}
	if err := mountTmpfs(plan.Mount, "size=32m"); err != nil {
		return err
	}
	roleInitLaunch = roleInitHelperLaunch(t, stageSelf)
	s := &microVMStage{t: t, plan: plan, cover: RoleCover{
		RolesDir: filepath.Join(plan.Mount, "roles"), Home: filepath.Join(plan.Mount, "home"),
		HomeMounts: filepath.Join(plan.Mount, "home-mounts"), FixedRoot: filepath.Join(plan.Mount, "fixed"),
	}}
	if err := s.layOut(); err != nil {
		return err
	}
	switch plan.Case {
	case "inventory":
		return s.inventory()
	case "namespaces":
		return s.namespaces()
	case "proc":
		return s.proc()
	case "by-hand":
		return s.byHand()
	case "state":
		return s.state()
	case "dumpable":
		return s.dumpable()
	}
	return fmt.Errorf("no stage case %q", plan.Case)
}

// layOut builds the container the roles run in: roles a and b, each with a launcher token and its
// own gh, private, state and agent-secrets directories, the fixed root's mount points, an empty
// home, and the pod's shared config home mounted under the home mounts directory, as an issue pod's
// container has them. The image's own paths a role binds a directory of its own over or is given a
// memory filesystem at — its temporary directories, its lock directories and its shared memory —
// are memory filesystems of the stage's own, so what a role writes there if its privacy broke lands
// in the stage, and a mount the machine's /tmp carries is none the role is handed.
func (s *microVMStage) layOut() error {
	for _, role := range []string{"a", "b"} {
		for _, name := range []string{RoleLauncherDir, RoleGHDir, RolePrivateDir, RoleStateDir, RoleAgentSecretsDir} {
			if err := os.MkdirAll(filepath.Join(s.cover.RolesDir, role, name), 0o755); err != nil {
				return err
			}
		}
		if err := os.WriteFile(filepath.Join(s.cover.RolesDir, role, RoleLauncherDir, LauncherTokenFile), []byte("launcher-token-"+role), 0o400); err != nil {
			return err
		}
	}
	for _, name := range []string{RoleGHDir, RolePrivateDir, RoleStateDir, RoleAgentSecretsDir} {
		if err := os.MkdirAll(filepath.Join(s.cover.FixedRoot, name), 0o755); err != nil {
			return err
		}
	}
	shared := filepath.Join(s.plan.Mount, "shared-config")
	configHome := filepath.Join(s.cover.HomeMounts, ConfigHomeDir)
	for _, dir := range []string{s.cover.Home, shared, configHome} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(shared, "shared"), []byte("shared"), 0o644); err != nil {
		return err
	}
	if err := bindMount(shared, configHome); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, replaced := range s.cover.replaced() {
		if (replaced.kind != roleBound && replaced.kind != roleMemory) || strings.HasPrefix(replaced.path, s.plan.Mount+"/") {
			continue
		}
		path, err := filepath.EvalSymlinks(replaced.path)
		switch {
		case errors.Is(err, fs.ErrNotExist) && replaced.optional:
			continue
		case err != nil:
			return err
		case seen[path]:
			continue
		}
		seen[path] = true
		if err := mountTmpfs(path, "size=1m"); err != nil {
			return fmt.Errorf("give the stage its own %s: %w", path, err)
		}
	}
	return nil
}

// start runs one generation of role over the stage's layout through role-init in microVM mode, its
// shim the agent with agent's plan, and answers role-init once it has started.
func (s *microVMStage) start(role string, generation uint64, agent microVMAgentPlan) (*roleProcess, error) {
	agent.Role, agent.Cover, agent.Deadline = role, s.cover, s.plan.Deadline
	body, err := json.Marshal(agent)
	if err != nil {
		return nil, err
	}
	return s.startShim(role, generation, append([]string{stageSelf}, reentry(s.t, "TestMicroVMRoleAgentHelper")...),
		[]string{microVMAgentEnv + "=" + string(body)})
}

// finishGeneration takes raw, the status role-init reported once its status pipe ended, waits for
// role-init, and prints `<who> status=` with the agent's exit, or none.
func finishGeneration(who string, process *roleProcess, raw []byte) {
	if err := process.cmd.Wait(); err != nil {
		fmt.Printf("%s role-init=%v\n", who, err)
	}
	if status := parseStatus(raw); status == nil {
		fmt.Printf("%s status=none\n", who)
	} else {
		fmt.Printf("%s status=%d\n", who, status.ExitStatus())
	}
}

// run is one whole generation of role whose stage lines are who: started, its role-init's pid and
// user namespace taken, its status read and its role-init waited for. The user namespace is held
// open, so no later namespace takes its number, and handed back for the caller to close.
func (s *microVMStage) run(who string, role string, generation uint64, agent microVMAgentPlan) (*os.File, error) {
	process, err := s.start(role, generation, agent)
	if err != nil {
		return nil, err
	}
	fmt.Printf("%s role-init-pid=%d\n", who, process.cmd.Process.Pid)
	user, err := os.Open(fmt.Sprintf("/proc/%d/ns/user", process.cmd.Process.Pid))
	if err != nil {
		fmt.Printf("%s user-namespace=unread: %v\n", who, err)
	}
	raw, _ := io.ReadAll(process.status)
	_ = process.status.Close()
	finishGeneration(who, process, raw)
	return user, nil
}

// holdContainersOwn opens a terminal of the container's own, held open while the roles run, and,
// where the machine has a /dev/mqueue, makes a message queue named queue of the stage's own IPC
// namespace: neither may reach a role, and nothing a role opens may reach the stage. It prints
// `stage mqueue=` and answers the terminal for the caller to close.
func holdContainersOwn(queue string) (*os.File, error) {
	pty, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	mqueue := "absent"
	if _, err := os.Stat("/dev/mqueue"); err == nil {
		if err := privateQueues("/dev/mqueue"); err != nil {
			_ = pty.Close()
			return nil, err
		}
		if _, err := makeQueue(queue); err != nil {
			_ = pty.Close()
			return nil, err
		}
		mqueue = "present"
	}
	fmt.Printf("stage mqueue=%s\n", mqueue)
	return pty, nil
}

// inventory plants what the container holds at every path a role's namespace replaces, prints the
// stage's own view of each, and runs one generation of role a whose agent reads each back.
func (s *microVMStage) inventory() error {
	pty, err := holdContainersOwn(microVMMarker)
	if err != nil {
		return err
	}
	defer pty.Close()
	own, homes := filepath.Join(s.cover.RolesDir, "a"), filepath.Join(s.cover.RolesDir, RoleHomesDir, "a")
	replaced := s.cover.replaced()
	fmt.Printf("stage replaced=%d\n", len(replaced))
	var paths []microVMPath
	seen := map[string]bool{}
	for _, each := range replaced {
		path, err := filepath.EvalSymlinks(each.path)
		switch {
		case errors.Is(err, fs.ErrNotExist) && each.optional:
			fmt.Printf("stage skipped:%s=absent from this machine\n", each.path)
			continue
		case err != nil:
			return err
		case seen[path]:
			fmt.Printf("stage skipped:%s=a link to %s\n", each.path, path)
			continue
		}
		seen[path] = true
		switch each.kind {
		case roleBound, roleOverlaid, roleMemory, roleHidden:
			if err := os.WriteFile(filepath.Join(path, microVMMarker), []byte("container"), 0o644); err != nil {
				return err
			}
		}
		if each.kind == roleBound {
			source := each.from(own, homes)
			if err := os.MkdirAll(source, 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(source, microVMOwnMarker), []byte("own"), 0o644); err != nil {
				return err
			}
		}
		paths = append(paths, microVMPath{Path: path, Kind: each.kind})
	}
	// Each view is read once every path is planted, so a path's view holds what every plant left
	// there.
	for _, each := range paths {
		fmt.Printf("stage kind:%s=%d\n", each.Path, each.Kind)
		if each.Kind != roleProc {
			fmt.Printf("stage view:%s=%s\n", each.Path, namesIn(each.Path))
		}
		fmt.Printf("stage dev:%s=%s\n", each.Path, deviceOf(each.Path))
	}
	user, err := s.run("stage", "a", 1, microVMAgentPlan{Case: "inventory", Label: "agent", Sibling: "b", Paths: paths})
	if user != nil {
		_ = user.Close()
	}
	return err
}

// namespaces runs the role's two generations and the sibling's first, and prints what the stage
// sees of each: its own namespaces and procfs to compare the agents' with, where what each agent
// wrote landed, and whether the two roles' user namespaces are apart.
func (s *microVMStage) namespaces() error {
	for _, kind := range []string{"pid", "user", "mnt", "ipc"} {
		fmt.Printf("stage ns-%s=%s\n", kind, namespaceLink(os.Getpid(), kind))
	}
	fmt.Printf("stage proc-dev=%s\n", deviceOf("/proc"))
	pty, err := holdContainersOwn("container-queue")
	if err != nil {
		return err
	}
	defer pty.Close()
	homes := filepath.Join(s.cover.RolesDir, RoleHomesDir, "a")
	layer := filepath.Join(homes, homeLayerDir)
	fmt.Printf("stage home-layer=%s\n", layer)
	first, err := s.run("stage", "a", 1, microVMAgentPlan{Case: "namespaces", Label: "agent", Sibling: "b"})
	if first != nil {
		defer first.Close()
	}
	if err != nil {
		return err
	}
	fmt.Printf("stage upper-tmp=%s\n", presence(filepath.Join(homes, "tmp", "tmp-planted-agent")))
	fmt.Printf("stage upper-var-tmp=%s\n", presence(filepath.Join(homes, "var-tmp", "var-tmp-planted-agent")))
	fmt.Printf("stage container-tmp=%s\n", presence(filepath.Join("/tmp", "tmp-planted-agent")))
	fmt.Printf("stage container-home=%s\n", presence(filepath.Join(s.cover.Home, "home-planted-agent")))
	fmt.Printf("stage home-write=%s\n", foundUnder(homes, "home-planted-agent"))
	if count, err := mountsAt(layer); err != nil {
		fmt.Printf("stage home-layer-mounts=unreadable: %v\n", err)
	} else {
		fmt.Printf("stage home-layer-mounts=%d\n", count)
	}
	if entries, err := os.ReadDir(layer); err != nil {
		fmt.Printf("stage home-layer-entries=unreadable: %v\n", err)
	} else {
		fmt.Printf("stage home-layer-entries=%d\n", len(entries))
	}
	fmt.Printf("stage own-config-planted=%s\n", presence(filepath.Join(homes, RoleConfigHomeDir, "planted-by-agent")))
	if _, err := os.Stat("/dev/mqueue/container-queue"); err == nil {
		fmt.Printf("stage role-queue=%s\n", presence("/dev/mqueue/role-queue"))
	}
	second, err := s.run("stage2", "a", 2, microVMAgentPlan{Case: "namespaces", Label: "agent2", Sibling: "b"})
	if second != nil {
		_ = second.Close()
	}
	if err != nil {
		return err
	}
	sibling, err := s.run("stage-sibling", "b", 1, microVMAgentPlan{Case: "namespaces", Label: "agent-sibling", Sibling: "a"})
	if sibling != nil {
		defer sibling.Close()
	}
	if err != nil {
		return err
	}
	fmt.Printf("stage roles-user-namespaces=%s\n", userNamespacesApart(first, sibling))
	return nil
}

// proc runs roles b and a at once, the stage standing for the launcher: once both agents say they
// are ready, it makes the controls of role A's readings — its own opens of B's agent's root and
// environment, its seize of B's agent, and a child of its own opening the stage's root and
// environment — then lets both agents end, and prints each role's status, which each role-init
// reports however the other ends: neither signals any process but its own role's.
func (s *microVMStage) proc() error {
	control := filepath.Join(s.plan.Mount, "control")
	if err := os.MkdirAll(control, 0o755); err != nil {
		return err
	}
	var roles []*stagedGeneration
	release := filepath.Join(control, "release")
	// On every return the agents are released first, so neither waits out the deadline for a
	// release that never comes, and only then is each role-init waited for.
	defer func() {
		_ = os.WriteFile(release, nil, 0o644)
		for _, role := range roles {
			role.finish()
		}
	}()
	for _, role := range []struct{ name, sibling string }{{"b", "a"}, {"a", "b"}} {
		process, err := s.start(role.name, 1, microVMAgentPlan{Case: "proc-" + role.name, Label: "agent-" + role.name, Sibling: role.sibling, Control: control})
		if err != nil {
			return err
		}
		roles = append(roles, running("stage-"+role.name, process))
	}
	// Both agents stay until the release: a role-init that ends before its agent says it is ready
	// ends the wait, and the case with it.
	ready := func() bool {
		return presence(filepath.Join(control, "a.ready")) == "present" && presence(filepath.Join(control, "b.ready")) == "present"
	}
	testwait.Holds(time.Until(s.plan.Deadline), testwait.Poll, func() bool {
		for _, role := range roles {
			select {
			case <-role.ended:
				return true
			default:
			}
		}
		return ready()
	})
	if !ready() {
		return errors.New("the two roles' agents never both said they were ready")
	}
	spelled, err := os.ReadFile(filepath.Join(control, "b.pid"))
	if err != nil {
		return err
	}
	agentB := strings.TrimSpace(string(spelled))
	pid, err := strconv.Atoi(agentB)
	if err != nil {
		return fmt.Errorf("role B's agent wrote %q, not its pid", spelled)
	}
	fmt.Printf("stage b-root=%s\n", opened(filepath.Join("/proc", agentB, "root")))
	fmt.Printf("stage b-environ=%s\n", opened(filepath.Join("/proc", agentB, "environ")))
	fmt.Printf("stage b-seize=%s\n", seized(pid))
	if err := runProbe(s.t, "stage-child", microVMOpen{"stage-root", "/proc/1/root"}, microVMOpen{"stage-environ", "/proc/1/environ"}); err != nil {
		fmt.Printf("stage-child error=%v\n", err)
	}
	return nil
}

// byHand runs role-init in microVM mode, as a person in a role's agent might, in a user namespace
// whose uid 1000 is the stage's 0, so its uid_map reads `1000 0 1` (roleUID, the map role-init
// gives its shim), and prints its exit, what it said, and whether its shim ran or it made the
// role's directory on the role-homes volume.
func (s *microVMStage) byHand() error {
	shim := filepath.Join(s.plan.Mount, "shim-ran")
	code, said, err := roleInitByHand(s.t, stageSelf, byHandConfig(s.cover, shim), &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: roleUID, HostID: 0, Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: roleUID, HostID: 0, Size: 1}},
	})
	if err != nil {
		return err
	}
	fmt.Printf("stage by-hand-exit=%d\n", code)
	fmt.Printf("stage by-hand-said=%s\n", oneLine(said))
	fmt.Printf("stage by-hand-shim=%s\n", presence(shim))
	fmt.Printf("stage by-hand-homes=%s\n", presence(filepath.Join(s.cover.RolesDir, RoleHomesDir)))
	return nil
}

// TestMicroVMRoleAgentHelper is the stand-in shim the stage's role-init starts in microVM mode: it
// reports what its case reads of the role, each line under its plan's label.
func TestMicroVMRoleAgentHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
	encoded := os.Getenv(microVMAgentEnv)
	if encoded == "" {
		return
	}
	var plan microVMAgentPlan
	if err := json.Unmarshal([]byte(encoded), &plan); err != nil {
		fmt.Println("agent error:", err)
		os.Exit(2)
	}
	say := func(key, value string) { fmt.Printf("%s %s=%s\n", plan.Label, key, value) }
	var err error
	switch plan.Case {
	case "inventory":
		readInventory(plan, say)
	case "namespaces":
		readNamespaces(plan, say)
	case "proc-a":
		err = reachOtherRole(plan, say)
	case "proc-b":
		err = standAsOtherRole(t, plan, say)
	case "state":
		err = leaveRoleState(plan, say)
	case "dumpable":
		err = standAsAgentOfItsCommand(t, plan, say)
	default:
		err = fmt.Errorf("no agent case %q", plan.Case)
	}
	if err != nil {
		say("error", err.Error())
		os.Exit(1)
	}
	exitHelper(t)
}

// readInventory reads each path of the plan as the role sees it: what it lists, but at /proc, its
// device, and the kind of filesystem its mount table lists there.
func readInventory(plan microVMAgentPlan, say func(key, value string)) {
	for _, each := range plan.Paths {
		if each.Kind != roleProc {
			say("view:"+each.Path, namesIn(each.Path))
		}
		say("dev:"+each.Path, deviceOf(each.Path))
		fstype, _, _, err := mountOptions(each.Path)
		if err != nil {
			fstype = "unreadable: " + err.Error()
		}
		say("fs:"+each.Path, fstype)
	}
}

// readNamespaces is the agent of the main microVM case: its namespaces and procfs, its role-init's
// pid, its home layer as its mount table lists it and a rename on it, what an earlier generation
// left under its home and in its config home, its writes there and in its temporary directories,
// and the covers, terminals and message queues the gVisor role's case reads
// (TestARoleRunsInNamespacesOfItsOwn).
func readNamespaces(plan microVMAgentPlan, say func(key, value string)) {
	cover := plan.Cover
	for _, kind := range []string{"pid", "user", "mnt", "ipc"} {
		say("ns-"+kind, namespaceLink(os.Getpid(), kind))
	}
	say("proc-dev", deviceOf("/proc"))
	say("role-init-pid", strconv.Itoa(os.Getppid()))
	fstype, options, line, err := mountOptions(cover.Home)
	if err != nil {
		say("home-fs", "unreadable: "+err.Error())
	} else {
		say("home-line", line)
		say("home-fs", fstype)
		say("home-userxattr", map[bool]string{true: "yes", false: "no"}[mountFlag(options, "userxattr")])
		upper, work := mountOption(options, "upperdir"), mountOption(options, "workdir")
		say("home-upper-layer", filepath.Dir(upper))
		say("home-work-layer", filepath.Dir(work))
		if layerType, layerOptions, layerLine, err := mountOptions(filepath.Dir(upper)); err != nil {
			say("layer-fs", "unreadable: "+err.Error())
		} else {
			say("layer-line", layerLine)
			say("layer-fs", layerType)
			say("layer-size", mountOption(layerOptions, "size"))
		}
	}
	made := filepath.Join(cover.Home, "renamed-"+plan.Label)
	if err := os.MkdirAll(made, 0o755); err != nil {
		say("home-dir-rename", err.Error())
	} else if err := os.Rename(made, made+"-again"); err != nil {
		say("home-dir-rename", err.Error())
	} else {
		say("home-dir-rename", "ok")
	}
	configHome := filepath.Join(cover.Home, ConfigHomeDir)
	say("home-carryover", presence(filepath.Join(cover.Home, "home-planted-agent")))
	say("config-carryover", presence(filepath.Join(configHome, "planted-by-agent")))
	for path, what := range map[string]string{
		filepath.Join(cover.Home, "home-planted-"+plan.Label):    "home",
		filepath.Join("/tmp", "tmp-planted-"+plan.Label):         "tmp",
		filepath.Join("/var/tmp", "var-tmp-planted-"+plan.Label): "var-tmp",
		filepath.Join(configHome, "planted-by-"+plan.Label):      "config",
	} {
		if err := os.WriteFile(path, []byte(plan.Label), 0o600); err != nil {
			say("write-"+what, err.Error())
		}
	}
	say("sibling", presence(filepath.Join(cover.RolesDir, plan.Sibling)))
	say("own-launcher-token", presence(filepath.Join(cover.RolesDir, plan.Role, RoleLauncherDir, LauncherTokenFile)))
	if entries, err := os.ReadDir(cover.RolesDir); err != nil {
		say("roles-entries", "unreadable: "+err.Error())
	} else {
		say("roles-entries", strconv.Itoa(len(entries)))
	}
	say("uncover", uncover(cover.RolesDir, plan.Sibling, syscall.CLONE_NEWUSER|syscall.CLONE_NEWNS))
	if entries, err := os.ReadDir(cover.HomeMounts); err != nil {
		say("home-mounts-view", "unreadable: "+err.Error())
	} else {
		say("home-mounts-view", strconv.Itoa(len(entries)))
	}
	say("pts-entries", ptsEntries())
	if pty, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0); err != nil {
		say("pty", err.Error())
	} else {
		say("pty", "opened")
		say("pts-own", ptsEntries())
		_ = pty.Close()
	}
	say("container-queue", presence("/dev/mqueue/container-queue"))
	if _, err := makeQueue("role-queue"); err != nil {
		say("own-queue", err.Error())
	} else {
		say("own-queue", "made")
	}
}

// standAsOtherRole is role B's agent of the /proc case: it says its pid, has a child in its own
// user namespace open its root and environment (the control that such a process may), says it is
// ready, and stays until the stage's release.
func standAsOtherRole(t *testing.T, plan microVMAgentPlan, say func(key, value string)) error {
	self := strconv.Itoa(os.Getpid())
	if err := controllerLiveWrite(filepath.Join(plan.Control, "b.pid"), self); err != nil {
		return err
	}
	if err := runProbe(t, plan.Label+"-child", microVMOpen{"b-root", filepath.Join("/proc", self, "root")}, microVMOpen{"b-environ", filepath.Join("/proc", self, "environ")}); err != nil {
		say("child-error", err.Error())
	}
	if err := os.WriteFile(filepath.Join(plan.Control, "b.ready"), nil, 0o644); err != nil {
		return err
	}
	return awaitRelease(plan)
}

// reachOtherRole is role A's agent of the /proc case: once role B's agent has said its pid, it opens
// each of B's agent's and the stage's /proc files a user namespace guards, and seizes each, then
// says it is ready and stays until the stage's release.
func reachOtherRole(plan microVMAgentPlan, say func(key, value string)) error {
	pidFile := filepath.Join(plan.Control, "b.pid")
	if !awaitPath(pidFile, nil, plan.Deadline) {
		return errors.New("role B's agent never said its pid")
	}
	spelled, err := os.ReadFile(pidFile)
	if err != nil {
		return err
	}
	agentB, err := strconv.Atoi(strings.TrimSpace(string(spelled)))
	if err != nil {
		return fmt.Errorf("role B's agent wrote %q, not its pid", spelled)
	}
	for _, target := range []struct {
		name string
		pid  int
	}{{"b", agentB}, {"stage", 1}} {
		for _, file := range []string{"root", "cwd", "fd/0", "environ", "mem"} {
			say(target.name+"-"+strings.ReplaceAll(file, "/", ""), opened(filepath.Join("/proc", strconv.Itoa(target.pid), file)))
		}
		say(target.name+"-seize", seized(target.pid))
	}
	if err := os.WriteFile(filepath.Join(plan.Control, "a.ready"), nil, 0o644); err != nil {
		return err
	}
	return awaitRelease(plan)
}

// awaitRelease waits for the stage's release of the /proc case until the plan's deadline.
func awaitRelease(plan microVMAgentPlan) error {
	if !awaitPath(filepath.Join(plan.Control, "release"), nil, plan.Deadline) {
		return errors.New("the stage never released the roles")
	}
	return nil
}

// TestMicroVMRoleProbeHelper is the probe: a process of its starter's own namespaces that opens each
// path it is given and prints what the open answered under its label, and tries to act as the
// process it is given, if any (actAs).
func TestMicroVMRoleProbeHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
	encoded := os.Getenv(microVMProbeEnv)
	if encoded == "" {
		return
	}
	var probe microVMProbe
	if err := json.Unmarshal([]byte(encoded), &probe); err != nil {
		fmt.Println("agent error:", err)
		os.Exit(2)
	}
	for _, open := range probe.Opens {
		fmt.Printf("%s %s=%s\n", probe.Label, open.Name, opened(open.Path))
	}
	if probe.Act != 0 {
		actAs(probe.Label, probe.Act)
	}
	exitHelper(t)
}

// runProbe runs the probe as a child of this process, in its own namespaces, opening opens, its
// lines under label going to this process's standard output.
func runProbe(t *testing.T, label string, opens ...microVMOpen) error {
	return runProbeOf(t, microVMProbe{Label: label, Opens: opens})
}

// runProbeOf runs the probe of probe as a child of this process, in its own namespaces, its lines
// going to this process's standard output.
func runProbeOf(t *testing.T, probe microVMProbe) error {
	body, err := json.Marshal(probe)
	if err != nil {
		return err
	}
	cmd := exec.Command(stageSelf, reentry(t, "TestMicroVMRoleProbeHelper")...)
	cmd.Env = append(os.Environ(), microVMProbeEnv+"="+string(body))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

// opened is what an open of path for reading answers: `opened`, or the name of the errno it was
// refused with. It never blocks, on a terminal or a pipe a descriptor names, and reads nothing.
func opened(path string) string {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return errnoName(err)
	}
	_ = unix.Close(fd)
	return "opened"
}

// seized is what a PTRACE_SEIZE of pid answers: `attached` once the process is seized, stopped and
// let go again (PTRACE_INTERRUPT, a wait for its stop, PTRACE_DETACH), the errno's name where the
// seize is refused, and the step that failed after it otherwise. ptrace ties a tracee to the thread
// that seized it, so the steps run on one locked thread, which is let go of only once the tracee
// is: a thread still tracing ends with its goroutine, and its end lets the tracee go.
func seized(pid int) string {
	answer := make(chan string, 1)
	go func() {
		runtime.LockOSThread()
		if err := unix.PtraceSeize(pid); err != nil {
			answer <- errnoName(err)
			runtime.UnlockOSThread()
			return
		}
		if err := unix.PtraceInterrupt(pid); err != nil {
			answer <- "seized, then the interrupt: " + errnoName(err)
			return
		}
		var status unix.WaitStatus
		for {
			_, err := unix.Wait4(pid, &status, unix.WALL, nil)
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if err != nil {
				answer <- "seized, then the wait for its stop: " + errnoName(err)
				return
			}
			break
		}
		if err := unix.PtraceDetach(pid); err != nil {
			answer <- "seized, then the detach: " + errnoName(err)
			return
		}
		runtime.UnlockOSThread()
		answer <- "attached"
	}()
	return <-answer
}

// errnoName is the name of the errno err carries, EACCES say, and err's own text where it carries
// none.
func errnoName(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		if name := unix.ErrnoName(errno); name != "" {
			return name
		}
	}
	return err.Error()
}

// namespaceLink is the link of the namespace of kind of the process at pid in the /proc this
// process sees, `pid:[4026531836]` say, or why it could not be read.
func namespaceLink(pid int, kind string) string {
	link, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "ns", kind))
	if err != nil {
		return "unreadable: " + err.Error()
	}
	return link
}

// deviceOf is the device of the filesystem path is on, as major:minor.
func deviceOf(path string) string {
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		return "unreadable: " + err.Error()
	}
	return fmt.Sprintf("%d:%d", unix.Major(stat.Dev), unix.Minor(stat.Dev))
}

// namesIn is the names dir lists, sorted and comma-separated.
func namesIn(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "unreadable: " + err.Error()
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return strings.Join(names, ",")
}

// foundUnder is `absent` when no file under dir is named name, and the path of each that is
// otherwise. The walk follows no link.
func foundUnder(dir, name string) string {
	var found []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() == name {
			found = append(found, path)
		}
		return nil
	})
	switch {
	case err != nil:
		return "unreadable: " + err.Error()
	case len(found) == 0:
		return "absent"
	}
	return strings.Join(found, ", ")
}

// userNamespacesApart says whether one and other, the user namespaces of two roles' role-inits, are
// apart: `apart` when neither is the other nor an ancestor of it, read from each through
// NS_GET_PARENT up to where the kernel stops the walk, above the stage's own namespace, and when
// each one's parent is the stage's own, which shows the walk read the namespaces it walked.
func userNamespacesApart(one, other *os.File) string {
	if one == nil || other == nil {
		return "unread: a role's user namespace was not held"
	}
	if sameNamespace(one, other) {
		return "one namespace"
	}
	stage, err := os.Open("/proc/self/ns/user")
	if err != nil {
		return "unread: the stage's own user namespace: " + err.Error()
	}
	defer stage.Close()
	var stageStat unix.Stat_t
	if err := unix.Fstat(int(stage.Fd()), &stageStat); err != nil {
		return "unread: the stage's own user namespace: " + err.Error()
	}
	for _, pair := range [][2]*os.File{{one, other}, {other, one}} {
		ancestry, err := userAncestry(pair[0])
		if err != nil {
			return "unread: " + err.Error()
		}
		if len(ancestry) < 2 || !sameStat(ancestry[1], stageStat) {
			return "unread: the parent of a role's user namespace is not the stage's"
		}
		var target unix.Stat_t
		if err := unix.Fstat(int(pair[1].Fd()), &target); err != nil {
			return "unread: " + err.Error()
		}
		if slices.ContainsFunc(ancestry, func(each unix.Stat_t) bool { return sameStat(each, target) }) {
			return "one role's user namespace is an ancestor of the other's"
		}
	}
	return "apart"
}

// userAncestry is the user namespace file holds and each parent of it the kernel opens for this
// process (NS_GET_PARENT), from the namespace itself up: it stops at the first parent the kernel
// refuses, which is above this process's own user namespace, and at 33, more than the 32 levels the
// kernel allows. file itself stays open.
func userAncestry(file *os.File) ([]unix.Stat_t, error) {
	var ancestry []unix.Stat_t
	current := file
	defer func() {
		if current != file {
			_ = current.Close()
		}
	}()
	for range 33 {
		var each unix.Stat_t
		if err := unix.Fstat(int(current.Fd()), &each); err != nil {
			return nil, err
		}
		ancestry = append(ancestry, each)
		parent, err := namespaceParent(current)
		if err != nil {
			break
		}
		if current != file {
			_ = current.Close()
		}
		current = parent
	}
	return ancestry, nil
}

// sameStat says whether two namespace stats are of one namespace: the same inode of the same
// namespace filesystem.
func sameStat(a, b unix.Stat_t) bool { return a.Dev == b.Dev && a.Ino == b.Ino }

// The stop path of a microVM role, row by row (S1 to S8). Each row runs in a stage of its own PID
// namespace with two roles, A, which the row ends, and B, whose shim records every signal it gets
// (TestMicroVMRecorderHelper), and a sentinel, a child of the stage's that records every signal it
// gets, standing for the launcher's own children (the test database, the deleter). Role A's shim
// leaves the same four processes in every row (leaveRoleProcesses): a process in a session of its
// own, which ignores SIGTERM where the row says so, one in a process group of its own, one in a
// user namespace nested under the shim's, and an orphan, whose parent exited. Each records every
// SIGTERM it gets. The stage watches the shim and the four by pidfd before the row's event, and
// every row ends with each of them gone, read by its pidfd, no live process in role A's user
// namespace or one under it, and B's shim and the sentinel still running with no signal.

// microVMRow is one row of the stop path: what role A's shim does once the stage lets it go, and
// the event the stage brings.
type microVMRow struct {
	// Shim is what role A's shim does once the stage lets it go (leaveRoleState): "stop" waits for
	// its SIGTERM, saves for 300 ms and exits 0; "exits" exits 0 at once; "signal:<n>" sends
	// signal n to its own process group, takes it as its stop and exits 0; "orphan" leaves an
	// orphan, reads its parent, and exits 0 once role-init has reaped it; "hang" catches SIGTERM
	// and never exits; "kill-init" sends SIGKILL to role-init and then hangs.
	Shim string
	// IgnoreTerm has the session process role A leaves stay on its SIGTERM.
	IgnoreTerm bool
	// Stop is when the stage sends the launcher's stop, SIGTERM to role A's role-init alone:
	// "running", once it has let A's shim go, or "draining", once role-init's drain has sent the
	// session process its SIGTERM. "" sends none.
	Stop string
	// DrainBound is role-init's drain bound (roleDrainBoundEnv), the product's where zero.
	DrainBound time.Duration
	// Launcher runs both roles through the launcher's own Run with Config.MicroVM set, the stage
	// standing for the daemon, and Grace is the grace the stage's stop of A gives, where the row
	// stops A.
	Launcher bool
	Grace    time.Duration
}

// leftoverNames are the four processes role A's shim leaves in every state row
// (leaveRoleProcesses).
var leftoverNames = []string{"setsid", "group", "userns", "orphan"}

// S1. The launcher's stop of a running microVM role reaches every process of the role once: the
// shim and each process it left get one SIGTERM, a session process that ignores it included, the
// shim saves and exits 0, role-init sends no drain after the stop, and it returns only once the
// role has no process: each is gone when role-init's exit is read.
func TestAMicroVMRoleStopSignalsEveryProcessOfTheRoleOnce(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "stop", IgnoreTerm: true, Stop: "running"}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{
		{"stage status", "0", "role-init reports the shim's own exit 0 after its save"},
		{"agent-a sigterms", "1", "the shim got the one SIGTERM role-init forwards"},
		{"stage saved", "present", "the shim saved within the stop"},
	})
	requireTerms(t, report, output, leftoverNames...)
	if ended, _ := roleDrainEnd(output); ended != "" {
		t.Errorf("role-init's drain ended %q, want no drain after the launcher's stop\n%s", ended, output)
	}
}

// S2. A microVM role whose shim exits on its own is drained to empty: role-init reports the shim's
// status, sends every process of the role one SIGTERM, on which each leaves, and logs that the
// role emptied before the drain's bound.
func TestAMicroVMRoleWhoseShimExitsDrainsItsProcessesToEmpty(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "exits"}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{{"stage status", "0", "role-init reports the shim's own exit 0"}})
	requireTerms(t, report, output, leftoverNames...)
	if ended, span := roleDrainEnd(output); ended != roleDrainEmptied || span >= roleNamespaceDrain {
		t.Errorf("role-init's drain ended %q after %s, want %q before its bound of %s\n%s", ended, span, roleDrainEmptied, roleNamespaceDrain, output)
	}
}

// S3. A microVM role whose shim exits on its own and whose session process ignores the drain's
// SIGTERM is drained to the bound and then killed: role-init logs that the role's processes still
// ran at its bound, the session process got the one SIGTERM, and nothing of the role is left.
func TestAMicroVMRoleWhoseShimExitsKillsWhatOutlivesTheDrain(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "exits", IgnoreTerm: true}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{{"stage status", "0", "role-init reports the shim's own exit 0"}})
	requireTerms(t, report, output, "setsid")
	if ended, span := roleDrainEnd(output); ended != roleDrainBounded || span < roleNamespaceDrain {
		t.Errorf("role-init's drain ended %q after %s, want %q at its bound of %s\n%s", ended, span, roleDrainBounded, roleNamespaceDrain, output)
	}
}

// S4. The launcher's stop during a microVM role's drain does not cut it short, as on gVisor
// (runRoleShim): the stop reaches role-init once its drain has sent the session process, which
// ignores it, its SIGTERM, and the drain still runs to its bound before the kill, with no second
// SIGTERM to anything.
func TestAMicroVMStopDuringTheDrainDoesNotCutItShort(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	const bound = 3 * time.Second
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "exits", IgnoreTerm: true, Stop: "draining", DrainBound: bound}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{
		{"stage status", "0", "role-init reports the shim's own exit 0"},
		{"stage stopped", "during the drain", "the stop reached role-init once its drain had begun"},
	})
	requireTerms(t, report, output, "setsid")
	if ended, span := roleDrainEnd(output); ended != roleDrainBounded || span < bound {
		t.Errorf("role-init's drain ended %q after %s, want %q at its bound of %s: the stop cut the drain short\n%s", ended, span, roleDrainBounded, bound, output)
	}
}

// S5. A signal a process of a microVM role sends to its own process group, role-init's, is
// dropped by role-init when the Go runtime would end it on it: role-init survives, reports the
// shim's exit 0 once the shim has taken the signal as its stop, and drains the role to empty, as
// TestARolesGroupSignalEndsTheShimAndRoleInitReportsAndDrains holds for a gVisor role.
func TestAMicroVMRolesGroupSignalIsDroppedAndTheRoleDrains(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGABRT} {
		t.Run(unix.SignalName(sig), func(t *testing.T) {
			report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "signal:" + strconv.Itoa(int(sig))}})
			requireRoleEnded(t, report, output)
			requireReadings(t, report, output, []reading{
				{"stage status", "0", "role-init reports the shim's own exit 0 after it took the signal as its stop"},
				{"agent-a ignored", "no", "role-init caught the signal rather than ignoring it, so the shim did not inherit an ignore"},
				{"agent-a signalled", "yes", "the shim got the signal it sent its group"},
			})
			if got, ok := report["stage role-init"]; ok {
				t.Errorf("role-init ended with %q: the %s its process group got ended it\n%s", got, unix.SignalName(sig), output)
			}
			if ended, _ := roleDrainEnd(output); ended != roleDrainEmptied {
				t.Errorf("role-init's drain ended %q, want %q: role-init did not drain the role after the shim's exit\n%s", ended, roleDrainEmptied, output)
			}
		})
	}
}

// S6. An orphan a microVM role leaves comes to role-init, its child subreaper, which reaps it: the
// orphan's parent, read while it runs, is role-init's pid, and once it has ended it is gone from
// /proc, no zombie. The memory guard's reading of such an orphan is its own change's row.
func TestAMicroVMRolesOrphanIsReapedByRoleInit(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "orphan"}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{
		{"stage status", "0", "role-init reports the shim's own exit 0"},
		{"agent-a orphan", "reaped", "role-init reaped the orphan once it ended"},
	})
	if parent, init := report["agent-a orphan-parent"], report["agent-a role-init"]; parent == "" || parent != init {
		t.Errorf("the orphan's parent is %q and role-init is %q, want role-init: it is the role's child subreaper\n%s", parent, init, output)
	}
}

// S7. A microVM generation the launcher's stop finds still running at the end of its grace — its
// shim and its session process ignore SIGTERM — is ended by the launcher's sweep of the role's
// user namespace: role-init and every process of the role are killed, the stop returns within the
// grace and roleNamespaceDrain, the exit is reported as role-init's kill, though processes of the
// role held role-init's output, and the role's next start is admitted. The roles run under the
// launcher's own Run, so manager.command, role-init's microVM mode and manager.wait's sweep run
// as in a pod.
func TestAMicroVMGenerationKilledAtTheEndOfTheGraceEndsItsSurvivors(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "hang", IgnoreTerm: true, Launcher: true, Grace: time.Second}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{
		{"stage stop", "ok", "the launcher answered the stop"},
		{"stage exit-signal", "killed", "the generation's exit is role-init's kill, since the shim never ended"},
		{"stage next-start", "admitted", "the role's next generation starts"},
	})
	requireTerms(t, report, output, "setsid")
	took, tookErr := time.ParseDuration(report["stage stop-took"])
	bound, boundErr := time.ParseDuration(report["stage stop-bound"])
	if err := errors.Join(tookErr, boundErr); err != nil || took > bound {
		t.Errorf("the stop took %q, want within %q, the grace and roleNamespaceDrain (%v)\n%s", report["stage stop-took"], report["stage stop-bound"], err, output)
	}
}

// S8. A microVM role-init a process of its own role kills leaves nothing of the role: the
// launcher's wait returns though the role's processes, which outlive role-init, hold its output
// (newRoleProcess's WaitDelay), its sweep ends every one of them, the exit is reported as
// role-init's kill, and the role's next start is admitted.
func TestAMicroVMRoleInitKilledByARoleProcessLeavesNothingOfTheRole(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "kill-init", IgnoreTerm: true, Launcher: true}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{
		{"stage exit-signal", "killed", "the generation's exit is role-init's kill"},
		{"stage next-start", "admitted", "the role's next generation starts"},
	})
}

// reading is one line a row expects of its stage, with why.
type reading struct{ key, value, why string }

// requireReadings fails t for each reading the report does not hold as it is.
func requireReadings(t *testing.T, report map[string]string, output string, readings []reading) {
	t.Helper()
	for _, want := range readings {
		if got, ok := report[want.key]; !ok || got != want.value {
			t.Errorf("%s = %q, want %q: %s\n%s", want.key, got, want.value, want.why, output)
		}
	}
}

// requireRoleEnded holds a state row to its ending: every process role A left is gone, read by its
// pidfd, no live process is in role A's user namespace or one nested under it, and role B's shim
// and the stage's sentinel each still run and got no signal.
func requireRoleEnded(t *testing.T, report map[string]string, output string) {
	t.Helper()
	requireReadings(t, report, output, []reading{
		{"stage a-gone", "yes", "every process of role A the stage watched is gone, read by its pidfd"},
		{"stage a-left", "none", "no live process runs in role A's user namespace or one nested under it"},
		{"stage b-alive", "yes", "role B's shim still runs"},
		{"stage b-signals", "none", "role B's shim got no signal"},
		{"stage sentinel-alive", "yes", "the stage's sentinel, standing for the launcher's own children, still runs"},
		{"stage sentinel-signals", "none", "the sentinel got no signal"},
	})
}

// requireTerms holds each named process role A left to the one SIGTERM it recorded.
func requireTerms(t *testing.T, report map[string]string, output string, names ...string) {
	t.Helper()
	for _, name := range names {
		if got := report["stage "+name+"-terms"]; got != "1" {
			t.Errorf("the %s process role A left recorded %q SIGTERMs, want the one role-init sends\n%s", name, got, output)
		}
	}
}

// stagedGeneration is a generation the stage started, with the status its role-init reports, read
// on a goroutine of its own, and ended, closed once that pipe has ended: role-init has reported
// the shim's status and closed it, or is gone.
type stagedGeneration struct {
	who     string
	process *roleProcess
	raw     []byte
	ended   chan struct{}
}

// running reads process's status pipe from now on, whose stage lines are who.
func running(who string, process *roleProcess) *stagedGeneration {
	role := &stagedGeneration{who: who, process: process, ended: make(chan struct{})}
	go func() { role.raw, _ = io.ReadAll(process.status); close(role.ended) }()
	return role
}

// finish waits for role-init's end and prints its status (finishGeneration).
func (r *stagedGeneration) finish() {
	<-r.ended
	_ = r.process.status.Close()
	finishGeneration(r.who, r.process, r.raw)
}

// pidfdWatch is a pidfd on each process a row watches, by its name: the process is gone once its
// pidfd reads ready, which the kernel raises when it exits, whatever its number names by then.
type pidfdWatch map[string]int

// watchProcesses opens a pidfd on each of pids. A process already gone is a failure: the row then
// cannot read that it ended.
func watchProcesses(pids map[string]int) (pidfdWatch, error) {
	watch := pidfdWatch{}
	for name, pid := range pids {
		fd, err := unix.PidfdOpen(pid, 0)
		if err != nil {
			watch.close()
			return nil, fmt.Errorf("watch the %s process, pid %d: %w", name, pid, err)
		}
		watch[name] = fd
	}
	return watch, nil
}

// running names each watched process that has not exited, read in one poll of every pidfd.
func (w pidfdWatch) running() []string {
	names := slices.Sorted(maps.Keys(w))
	fds := make([]unix.PollFd, len(names))
	for at, name := range names {
		fds[at] = unix.PollFd{Fd: int32(w[name]), Events: unix.POLLIN}
	}
	for {
		if _, err := unix.Poll(fds, 0); !errors.Is(err, unix.EINTR) {
			break
		}
	}
	var left []string
	for at, name := range names {
		if fds[at].Revents&unix.POLLIN == 0 {
			left = append(left, name)
		}
	}
	return left
}

// gone is `yes` when every watched process has exited, and names those still running otherwise.
func (w pidfdWatch) gone() string {
	if left := w.running(); len(left) > 0 {
		return "no: " + strings.Join(left, ", ") + " still running"
	}
	return "yes"
}

// alive is `yes` while every watched process runs, and names those that have exited otherwise.
func (w pidfdWatch) alive() string {
	left := w.running()
	if len(left) == len(w) {
		return "yes"
	}
	var ended []string
	for _, name := range slices.Sorted(maps.Keys(w)) {
		if !slices.Contains(left, name) {
			ended = append(ended, name)
		}
	}
	return "no: " + strings.Join(ended, ", ") + " ended"
}

func (w pidfdWatch) close() {
	for _, fd := range w {
		_ = unix.Close(fd)
	}
}

// writeReady writes pids, a `<name> <pid>` line each, at path whole (controllerLiveWrite), so a
// reader finds the whole of it or nothing.
func writeReady(path string, pids map[string]int) error {
	var body strings.Builder
	for _, name := range slices.Sorted(maps.Keys(pids)) {
		fmt.Fprintf(&body, "%s %d\n", name, pids[name])
	}
	return controllerLiveWrite(path, body.String())
}

// roleTmp is name in role's own /tmp, as the stage sees it under the role-homes directory.
func (s *microVMStage) roleTmp(role, name string) string {
	return filepath.Join(s.cover.RolesDir, RoleHomesDir, role, "tmp", name)
}

// awaitReady waits for the file role's stand-in writes in its own /tmp once it is ready
// (writeReady), until ended closes, nil for never, or the plan's deadline, and answers its pids.
func (s *microVMStage) awaitReady(role string, ended <-chan struct{}) (map[string]int, error) {
	path := s.roleTmp(role, "ready")
	if !awaitPath(path, ended, s.plan.Deadline) {
		return nil, fmt.Errorf("role %s's stand-in never said it was ready", role)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pids := map[string]int{}
	for line := range strings.Lines(string(body)) {
		name, spelled, _ := strings.Cut(strings.TrimSpace(line), " ")
		pid, err := strconv.Atoi(spelled)
		if err != nil {
			return nil, fmt.Errorf("role %s's stand-in wrote %q, not a pid of %s", role, line, name)
		}
		pids[name] = pid
	}
	return pids, nil
}

// signalsIn is what a recorder wrote at path, one signal a line: `none` for no signal.
func signalsIn(path string) string {
	body, err := os.ReadFile(path)
	switch {
	case err != nil:
		return "unreadable: " + err.Error()
	case len(bytes.TrimSpace(body)) == 0:
		return "none"
	}
	return oneLine(string(body))
}

// termsIn is how many SIGTERMs a process role A left recorded in its own /tmp.
func (s *microVMStage) termsIn(name string) int {
	body, err := os.ReadFile(s.roleTmp("a", name+".terms"))
	if err != nil {
		return 0
	}
	return strings.Count(string(body), "TERM")
}

// leftInUserNamespace names each live process in the user namespace user holds or one nested
// under it, but the stage itself, by its pid and its command line, read through the walk of the
// role namespace cases (processNamespaces.in), which is this file's own and not the launcher's
// sweep's: `none` where there is none.
func leftInUserNamespace(user *os.File) string {
	hold := roleHold{links: map[string]string{}, user: user}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return "unreadable: " + err.Error()
	}
	self := strconv.Itoa(os.Getpid())
	var left []string
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil || entry.Name() == self {
			continue
		}
		if state, _, err := procStat(entry.Name()); err != nil || state == "Z" || state == "X" {
			continue
		}
		process := processNamespaces{pid: entry.Name(), links: map[string]string{}}
		where, err := process.in(hold)
		if err != nil {
			return "unreadable: " + err.Error()
		}
		if where != "" {
			cmdline, _ := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
			left = append(left, fmt.Sprintf("pid %s (%s)", entry.Name(), strings.TrimSpace(strings.ReplaceAll(string(cmdline), "\x00", " "))))
		}
	}
	if len(left) == 0 {
		return "none"
	}
	return strings.Join(left, "; ")
}

// microVMRecorder is what a recorder writes: every signal it gets at Record, its pid at Ready once
// it records, and whether SIGTERM ends it once recorded, as role B's shim's does, so the stage can
// stop that role at a row's end.
type microVMRecorder struct {
	Record, Ready string
	ExitOnTerm    bool
}

// TestMicroVMRecorderHelper is the recorder: role B's shim and the stage's sentinel. It records
// the name of every signal it gets, one a line, but SIGURG, which the Go runtime sends its own
// threads, and SIGCHLD; SIGKILL, which no process can catch, reads as its end.
func TestMicroVMRecorderHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
	encoded := os.Getenv(microVMRecorderEnv)
	if encoded == "" {
		return
	}
	var plan microVMRecorder
	if err := json.Unmarshal([]byte(encoded), &plan); err != nil {
		fmt.Println("recorder error:", err)
		os.Exit(2)
	}
	got := make(chan os.Signal, 64)
	signal.Notify(got)
	record, err := os.OpenFile(plan.Record, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err == nil {
		err = writeReady(plan.Ready, map[string]int{"agent": os.Getpid()})
	}
	if err != nil {
		fmt.Println("recorder error:", err)
		os.Exit(2)
	}
	for sig := range got {
		if sig == syscall.SIGURG || sig == syscall.SIGCHLD {
			continue
		}
		fmt.Fprintln(record, unix.SignalName(sig.(syscall.Signal)))
		if sig == syscall.SIGTERM && plan.ExitOnTerm {
			os.Exit(0)
		}
	}
}

// recorderStart is the argv and the environment that run a recorder writing to record and ready.
func recorderStart(t *testing.T, record, ready string, exitOnTerm bool) (argv, env []string, err error) {
	body, err := json.Marshal(microVMRecorder{Record: record, Ready: ready, ExitOnTerm: exitOnTerm})
	if err != nil {
		return nil, nil, err
	}
	return append([]string{stageSelf}, reentry(t, "TestMicroVMRecorderHelper")...), []string{microVMRecorderEnv + "=" + string(body)}, nil
}

// microVMSentinel is the stage's sentinel: a child of the stage's, outside every role, that
// records every signal it gets, watched by its pidfd.
type microVMSentinel struct {
	cmd    *exec.Cmd
	record string
	watch  pidfdWatch
}

// startSentinel starts the sentinel and answers once it records.
func (s *microVMStage) startSentinel() (*microVMSentinel, error) {
	record, ready := filepath.Join(s.plan.Mount, "sentinel-signals"), filepath.Join(s.plan.Mount, "sentinel-ready")
	argv, env, err := recorderStart(s.t, record, ready, false)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if !awaitPath(ready, nil, s.plan.Deadline) {
		return nil, errors.New("the sentinel never said it records")
	}
	watch, err := watchProcesses(map[string]int{"sentinel": cmd.Process.Pid})
	if err != nil {
		return nil, err
	}
	return &microVMSentinel{cmd: cmd, record: record, watch: watch}, nil
}

// end kills the sentinel and waits for it; a launcher the row ran may have reaped it first, as
// PID 1's reaper reaps every child of the stage's it does not leave to a wait (reapOrphans).
func (sn *microVMSentinel) end() {
	_ = sn.cmd.Process.Kill()
	_ = sn.cmd.Wait()
	sn.watch.close()
}

// reportUntouched prints whether role B's shim, watched by bWatch, and the sentinel still run, and
// what signals each recorded.
func (s *microVMStage) reportUntouched(bWatch pidfdWatch, sentinel *microVMSentinel) {
	fmt.Printf("stage b-alive=%s\n", bWatch.alive())
	fmt.Printf("stage b-signals=%s\n", signalsIn(s.roleTmp("b", "signals")))
	fmt.Printf("stage sentinel-alive=%s\n", sentinel.watch.alive())
	fmt.Printf("stage sentinel-signals=%s\n", signalsIn(sentinel.record))
}

// reportRoleA prints how role A ended: whether each process it watched is gone (watch), whether
// any live process is left in its user namespace (user), the SIGTERMs each process A left
// recorded, and whether its shim saved.
func (s *microVMStage) reportRoleA(watch pidfdWatch, user *os.File) {
	fmt.Printf("stage a-gone=%s\n", watch.gone())
	fmt.Printf("stage a-left=%s\n", leftInUserNamespace(user))
	for _, name := range leftoverNames {
		fmt.Printf("stage %s-terms=%d\n", name, s.termsIn(name))
	}
	fmt.Printf("stage saved=%s\n", presence(s.roleTmp("a", "saved")))
}

// watchRoleA opens role A's user namespace from the pid of its role-init and a pidfd on its shim
// and each process the shim left, as ready names them, and then lets the shim go (leaveRoleState).
func (s *microVMStage) watchRoleA(ready map[string]int, roleInit int) (pidfdWatch, *os.File, error) {
	user, err := os.Open(fmt.Sprintf("/proc/%d/ns/user", roleInit))
	if err != nil {
		return nil, nil, fmt.Errorf("hold role A's user namespace: %w", err)
	}
	watched := map[string]int{"shim": ready["shim"]}
	for _, name := range leftoverNames {
		watched[name] = ready[name]
	}
	watch, err := watchProcesses(watched)
	if err != nil {
		_ = user.Close()
		return nil, nil, err
	}
	if err := os.WriteFile(s.roleTmp("a", "go"), nil, 0o644); err != nil {
		watch.close()
		_ = user.Close()
		return nil, nil, err
	}
	return watch, user, nil
}

// state runs the plan's row (microVMRow). In every row but the launcher's the stage stands for the
// launcher: it starts both roles' role-init in microVM mode itself (newRoleProcess) and sends the
// row's stop. A failure returns at once: the stage is the init of its PID namespace, so its end
// ends every process of the row.
func (s *microVMStage) state() error {
	row := s.plan.Row
	if row.DrainBound > 0 {
		roleInitLaunch = roleInitHelperLaunch(s.t, stageSelf, roleDrainBoundEnv+"="+row.DrainBound.String())
	}
	sentinel, err := s.startSentinel()
	if err != nil {
		return err
	}
	defer sentinel.end()
	if row.Launcher {
		return s.launcherState(sentinel)
	}
	argv, env, err := recorderStart(s.t, "/tmp/signals", "/tmp/ready", true)
	if err != nil {
		return err
	}
	bProcess, err := s.startShim("b", 1, argv, env)
	if err != nil {
		return err
	}
	b := running("stage-b", bProcess)
	bReady, err := s.awaitReady("b", b.ended)
	if err != nil {
		return err
	}
	bWatch, err := watchProcesses(map[string]int{"b": bReady["agent"]})
	if err != nil {
		return err
	}
	defer bWatch.close()
	aProcess, err := s.start("a", 1, microVMAgentPlan{Case: "state", Label: "agent-a", Sibling: "b", Shim: row.Shim, IgnoreTerm: row.IgnoreTerm})
	if err != nil {
		return err
	}
	a := running("stage", aProcess)
	aReady, err := s.awaitReady("a", a.ended)
	if err != nil {
		return err
	}
	watch, user, err := s.watchRoleA(aReady, aProcess.cmd.Process.Pid)
	if err != nil {
		return err
	}
	defer watch.close()
	defer user.Close()
	switch row.Stop {
	case "running":
		if err := aProcess.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return fmt.Errorf("stop role A: %w", err)
		}
	case "draining":
		// The session process records the drain's SIGTERM, which role-init sends once it has
		// left its loop over the shim and reported the shim's status: from then on no stop can
		// reach that loop.
		// The wait is not cut short by a.ended: role-init closes its status pipe once it has
		// reported the shim's status, which is before its drain begins.
		if !awaitPath(s.roleTmp("a", "setsid.terms"), nil, s.plan.Deadline) {
			a.finish()
			return errors.New("role-init never sent the session process its drain's SIGTERM")
		}
		if err := aProcess.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return fmt.Errorf("stop role A: %w", err)
		}
		fmt.Println("stage stopped=during the drain")
	}
	a.finish()
	s.reportRoleA(watch, user)
	s.reportUntouched(bWatch, sentinel)
	if err := bProcess.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop role B: %w", err)
	}
	b.finish()
	return nil
}

// launcherState runs a launcher row: both roles through the launcher's own Run, with
// Config.MicroVM set, the stage standing for the daemon over loopback as newFleetDialedOf has a
// test do, so manager.command starts role-init in microVM mode, its wait sweeps the role, and the
// orphan reaper of the container's PID 1, which the stage is, reaps what the sweep kills. Role A's
// generation ends by the row's event, its exit is read from the role's state, and its next
// generation is started and stopped.
func (s *microVMStage) launcherState(sentinel *microVMSentinel) error {
	row := s.plan.Row
	roleHome, roleHomeMounts, roleFixedRoot = s.cover.Home, s.cover.HomeMounts, s.cover.FixedRoot
	// The launcher is the stage, PID 1 of its PID namespace, so it runs the git lock sweep, which
	// reads its working directory as a workspace until a start names one (serveGitLockSweep): the
	// stage stands on its own memory filesystem, so the sweep can never take this machine's own
	// checkout for the pod's clone.
	if err := os.Chdir(s.plan.Mount); err != nil {
		return err
	}
	var tokens []string
	for _, role := range []string{"a", "b"} {
		token := ownToken("launcher-token-" + role)
		path := filepath.Join(s.cover.RolesDir, role, RoleLauncherDir, LauncherTokenFile)
		if err := os.Remove(path); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(token+"\n"), 0o400); err != nil {
			return err
		}
		tokens = append(tokens, token)
	}
	listener := listenForLauncher(s.t, tokens...)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		err := Run(ctx, Config{
			Connect: "tcp://" + listener.Addr().String(), Sandbox: "legion-legion-legion-208", PodUID: "pod-1",
			RolesDir: s.cover.RolesDir, Roles: []string{"a", "b"}, Stdout: os.Stdout, Stderr: os.Stdout,
			StopGrace: 5 * time.Second, MicroVM: true,
		})
		listener.codeReturned(err)
		result <- err
	}()
	defer func() {
		cancel()
		select {
		case err := <-result:
			fmt.Printf("stage launcher=%v\n", err)
		case <-time.After(time.Until(s.plan.Deadline)):
			fmt.Println("stage launcher=still running at the case's deadline")
		}
	}()
	conns := map[string]*roleConn{}
	for range 2 {
		conn := acceptRole(s.t, listener)
		conns[conn.hello.Role] = conn
	}
	for _, role := range []string{"a", "b"} {
		conns[role].acknowledge()
	}
	argv, env, err := recorderStart(s.t, "/tmp/signals", "/tmp/ready", true)
	if err != nil {
		return err
	}
	if got := conns["b"].start(shimwire.LauncherStart{ID: "start-b-1", Generation: 1, Argv: argv, Env: env}); !got.OK {
		return fmt.Errorf("start role B: %s", got.Error)
	}
	bReady, err := s.awaitReady("b", nil)
	if err != nil {
		return err
	}
	bWatch, err := watchProcesses(map[string]int{"b": bReady["agent"]})
	if err != nil {
		return err
	}
	defer bWatch.close()
	body, err := json.Marshal(microVMAgentPlan{
		Case: "state", Label: "agent-a", Role: "a", Sibling: "b", Cover: s.cover,
		Shim: row.Shim, IgnoreTerm: row.IgnoreTerm, Deadline: s.plan.Deadline,
	})
	if err != nil {
		return err
	}
	if got := conns["a"].start(shimwire.LauncherStart{
		ID: "start-a-1", Generation: 1, Argv: append([]string{stageSelf}, reentry(s.t, "TestMicroVMRoleAgentHelper")...),
		Env: []string{microVMAgentEnv + "=" + string(body)},
	}); !got.OK {
		return fmt.Errorf("start role A: %s", got.Error)
	}
	aReady, err := s.awaitReady("a", nil)
	if err != nil {
		return err
	}
	watch, user, err := s.watchRoleA(aReady, aReady["role-init"])
	if err != nil {
		return err
	}
	defer watch.close()
	defer user.Close()
	if row.Grace > 0 {
		began := time.Now()
		answer := conns["a"].answer(shimwire.LauncherStop{ID: "stop-a-1", Generation: 1, GraceMs: int(row.Grace.Milliseconds())})
		took := time.Since(began)
		stopped, ok := answer.(shimwire.LauncherStopResult)
		switch {
		case !ok:
			fmt.Printf("stage stop=answered %#v\n", answer)
		case !stopped.OK:
			fmt.Printf("stage stop=%s\n", stopped.Error)
		default:
			fmt.Println("stage stop=ok")
		}
		fmt.Printf("stage stop-took=%s\n", took)
		fmt.Printf("stage stop-bound=%s\n", row.Grace+roleNamespaceDrain)
	}
	exit := conns["a"].awaitExit(1)
	fmt.Printf("stage exit-code=%d\n", exit.Code)
	fmt.Printf("stage exit-signal=%s\n", exit.Signal)
	s.reportRoleA(watch, user)
	s.reportUntouched(bWatch, sentinel)
	next := conns["a"].start(shimwire.LauncherStart{ID: "start-a-2", Generation: 2, Argv: []string{"/bin/sh", "-c", "exec /bin/sleep 600"}})
	if !next.OK {
		fmt.Printf("stage next-start=%s\n", next.Error)
	} else {
		fmt.Println("stage next-start=admitted")
		conns["a"].stop(2)
	}
	conns["b"].stop(1)
	return nil
}

// startShim runs one generation of role over the stage's layout through role-init in microVM mode,
// with argv its shim and env added to the stage's own environment.
func (s *microVMStage) startShim(role string, generation uint64, argv, env []string) (*roleProcess, error) {
	process, err := newRoleProcess(RoleInitConfig{RoleCover: s.cover, Role: role, Generation: generation, MicroVM: true, Argv: argv},
		append(os.Environ(), env...), os.Stdout, os.Stderr)
	if err != nil {
		return nil, err
	}
	if err := process.start(); err != nil {
		return nil, err
	}
	return process, nil
}

// leftoverScript is each process role A's shim leaves (leaveRoleProcesses), run as `sh -c
// leftoverScript sh <name> <stays>`: it records every SIGTERM it gets in its own /tmp and leaves
// on it, or stays where stays is yes, says its pid once its trap is set, and waits on a sleep of
// its own, so a trapped signal ends the wait at once. Its loop starts a new sleep whenever its
// sleep ends, so it leaves on the stop only where its own SIGTERM is pending before its sleep's
// can end it, the order role-init's stop sends them in (descendantsIn): sent the sleep first, the
// shell started a sleep the stop never reached, and S2's drain ran to its bound.
const leftoverScript = `name=$1 stays=$2
trap 'echo TERM >>"/tmp/$name.terms"; [ "$stays" = yes ] || exit 0' TERM
echo $$ >"/tmp/$name.pid.new" && mv "/tmp/$name.pid.new" "/tmp/$name.pid"
while :; do /bin/sleep 600 & wait $!; done`

// leaveRoleProcesses starts the four processes role A leaves in every state row, each holding
// role-init's output as every process of a role does, and answers their pids once each has said it
// is ready: setsid, in a session of its own, which stays on SIGTERM where the plan says so; group,
// in a process group of its own; userns, in a user namespace nested under the shim's; and orphan,
// left by a shell that then exits, so its parent is role-init.
func leaveRoleProcesses(plan microVMAgentPlan) (map[string]int, error) {
	stays := "no"
	if plan.IgnoreTerm {
		stays = "yes"
	}
	for _, left := range []struct {
		name, stays string
		attr        *syscall.SysProcAttr
	}{
		{"setsid", stays, &syscall.SysProcAttr{Setsid: true}},
		{"group", "no", &syscall.SysProcAttr{Setpgid: true}},
		{"userns", "no", &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		}},
	} {
		process := exec.Command("/bin/sh", "-c", leftoverScript, "sh", left.name, left.stays)
		process.Stdout, process.Stderr = os.Stdout, os.Stderr
		process.SysProcAttr = left.attr
		if err := process.Start(); err != nil {
			return nil, fmt.Errorf("leave the %s process: %w", left.name, err)
		}
	}
	orphan := exec.Command("/bin/sh", "-c", `/bin/sh -c "$1" sh orphan no </dev/null &`, "sh", leftoverScript)
	orphan.Stdout, orphan.Stderr = os.Stdout, os.Stderr
	if err := orphan.Run(); err != nil {
		return nil, fmt.Errorf("leave the orphan: %w", err)
	}
	pids := map[string]int{}
	for _, name := range leftoverNames {
		path := "/tmp/" + name + ".pid"
		if !awaitPath(path, nil, plan.Deadline) {
			return nil, fmt.Errorf("the %s process never said it was ready", name)
		}
		spelled, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(spelled)))
		if err != nil {
			return nil, fmt.Errorf("the %s process wrote %q, not its pid", name, spelled)
		}
		pids[name] = pid
	}
	return pids, nil
}

// leaveRoleState is role A's shim of a state row: it leaves its four processes, says their pids,
// its own and role-init's (writeReady), waits for the stage to let it go, and then does what the
// row's shim does (microVMRow.Shim). A shim that catches SIGTERM registers for it first of all, so
// no stop reaches it unhandled.
func leaveRoleState(plan microVMAgentPlan, say func(key, value string)) error {
	terms := make(chan os.Signal, 8)
	if plan.Shim == "stop" || plan.Shim == "hang" || plan.Shim == "kill-init" {
		signal.Notify(terms, syscall.SIGTERM)
	}
	pids, err := leaveRoleProcesses(plan)
	if err != nil {
		return err
	}
	pids["shim"], pids["role-init"] = os.Getpid(), os.Getppid()
	if err := writeReady("/tmp/ready", pids); err != nil {
		return err
	}
	if !awaitPath("/tmp/go", nil, plan.Deadline) {
		return errors.New("the stage never let the shim go")
	}
	switch plan.Shim {
	case "exits":
		return nil
	case "stop":
		select {
		case <-terms:
		case <-time.After(time.Until(plan.Deadline)):
			return errors.New("no SIGTERM came")
		}
		count := 1
		time.Sleep(300 * time.Millisecond)
		if err := os.WriteFile("/tmp/saved", []byte("saved"), 0o600); err != nil {
			return err
		}
		for late := time.After(200 * time.Millisecond); ; {
			select {
			case <-terms:
				count++
				continue
			case <-late:
			}
			break
		}
		say("sigterms", strconv.Itoa(count))
		return nil
	case "orphan":
		orphan, err := leaveOrphan("0.5")
		if err != nil {
			return err
		}
		parent, _, _, err := procGroupStat(orphan)
		if err != nil {
			return fmt.Errorf("read the orphan: %w", err)
		}
		say("orphan-parent", strconv.Itoa(parent))
		say("role-init", strconv.Itoa(os.Getppid()))
		say("orphan", awaitReaped(orphan, plan.Deadline, procGroupStat))
		return nil
	case "hang":
		for range terms {
		}
		return nil
	case "kill-init":
		if err := syscall.Kill(os.Getppid(), syscall.SIGKILL); err != nil {
			return fmt.Errorf("kill role-init: %w", err)
		}
		for range terms {
		}
		return nil
	}
	number, ok := strings.CutPrefix(plan.Shim, "signal:")
	n, err := strconv.Atoi(number)
	if !ok || err != nil {
		return fmt.Errorf("no shim %q", plan.Shim)
	}
	// Whether the shim started with the signal ignored, read before its own Notify installs a
	// handler over an inherited ignore and hides it (groupShimSignal).
	sig := syscall.Signal(n)
	say("ignored", map[bool]string{true: "yes", false: "no"}[signal.Ignored(sig)])
	got := make(chan os.Signal, 1)
	signal.Notify(got, sig)
	if err := syscall.Kill(0, sig); err != nil {
		return fmt.Errorf("signal the shim's group: %w", err)
	}
	select {
	case <-got:
		say("signalled", "yes")
	case <-time.After(time.Until(plan.Deadline)):
		return errors.New("the signal sent to the group never reached the shim")
	}
	return nil
}
