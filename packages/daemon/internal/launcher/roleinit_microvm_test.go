//go:build linux

package launcher

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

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
	microVMStageEnv = "LEGION_ROLE_INIT_TEST_MICROVM_STAGE"
	microVMAgentEnv = "LEGION_ROLE_INIT_TEST_MICROVM_AGENT"
	microVMProbeEnv = "LEGION_ROLE_INIT_TEST_MICROVM_PROBE"
)

// Each helper of this file is the test binary re-executed with its own LEGION_ marker, which Guard
// would take out, so TestMain runs none in such a child (helperChildVariables, main_test.go).
func init() {
	helperChildVariables = append(helperChildVariables, microVMStageEnv, microVMAgentEnv, microVMProbeEnv)
}

// microVMPlan is what the stage builds and runs: a role layout under Mount, which it covers with a
// memory filesystem of its own, and the generations of Case. Deadline is when a wait of the stage's
// or of its agents' gives up: the case's beforeDeadline, which ends before the stage's own
// -test.timeout (reentry), so a wait spent to it still leaves the stage its time to print what it
// read.
type microVMPlan struct {
	Mount    string
	Case     string
	Deadline time.Time
}

// microVMAgentPlan is what one generation's agent reports on: its case, the label its lines carry,
// its role and the sibling role whose directory it must not reach, the cover its namespace is built
// over, the paths a role's namespace replaces with the kind of each (the inventory), and the
// directory both roles and the stage share to say when each is ready (the /proc case).
type microVMAgentPlan struct {
	Case       string
	Label      string
	Role       string
	Sibling    string
	Cover      RoleCover
	Generation uint64
	Paths      []microVMPath
	Control    string
	Deadline   time.Time
}

// microVMPath is one path a role's namespace replaces, as the stage resolved it, with what its
// namespace puts there.
type microVMPath struct {
	Path string
	Kind roleReplacementKind
}

// microVMProbe is what the probe opens: each path by its name, which its line under Label carries.
type microVMProbe struct {
	Label string
	Opens []microVMOpen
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
	for _, want := range []struct{ key, value, why string }{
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
	} {
		if got, ok := report[want.key]; !ok || got != want.value {
			t.Errorf("%s = %q, want %q: %s\n%s", want.key, got, want.value, want.why, output)
		}
	}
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
		for _, want := range []struct{ key, value, why string }{
			{"agent container-queue", "absent", "the role's /dev/mqueue shows none of the container's queues"},
			{"agent own-queue", "made", "the role can make a queue in its own /dev/mqueue"},
			{"stage role-queue", "absent", "the container's /dev/mqueue shows none of the role's queues"},
		} {
			if got := report[want.key]; got != want.value {
				t.Errorf("%s = %q, want %q: %s\n%s", want.key, got, want.value, want.why, output)
			}
		}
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
// made it.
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

// microVMStageReport runs the stage of plan in a user, mount, PID and IPC namespace of its own
// (roleStageAttr, with an IPC namespace of the stage's own), with its layout on stageMountPoint and
// the case's beforeDeadline as the plan's Deadline, and answers every `<who> <key>=<value>` line it
// and its roles printed (reported), with its whole output for a failure's message. It waits for the
// stage to end with no bound of its own (reentry): the stage is the init of its PID namespace, so
// its end ends every process of its roles, and its own -test.timeout ends it.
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
	// Once the stage has exited, its output is read for a second more at most: a process that
	// still held the pipe would otherwise hold this wait.
	stage.WaitDelay = time.Second
	stage.Env = append(os.Environ(), microVMStageEnv+"="+string(encoded))
	attr := roleStageAttr()
	attr.Cloneflags |= syscall.CLONE_NEWIPC
	stage.SysProcAttr = attr
	output, err := stage.CombinedOutput()
	if err != nil {
		t.Fatalf("the stage: %v\n%s", err, output)
	}
	return reported(string(output)), string(output)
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
	if err := privateMounts(); err != nil {
		return err
	}
	if err := stageOwnProc(); err != nil {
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
	agent.Role, agent.Cover, agent.Generation, agent.Deadline = role, s.cover, generation, s.plan.Deadline
	body, err := json.Marshal(agent)
	if err != nil {
		return nil, err
	}
	process, err := newRoleProcess(RoleInitConfig{
		RoleCover: s.cover, Role: role, Generation: generation, MicroVM: true,
		Argv: append([]string{stageSelf}, reentry(s.t, "TestMicroVMRoleAgentHelper")...),
	}, append(os.Environ(), microVMAgentEnv+"="+string(body)), os.Stdout, os.Stderr)
	if err != nil {
		return nil, err
	}
	if err := process.start(); err != nil {
		return nil, err
	}
	return process, nil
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
		fmt.Printf("stage ns-%s=%s\n", kind, namespaceLink(kind))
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
// environment — then lets both agents end. It reads no role's status: the case is what each could
// open while both ran.
func (s *microVMStage) proc() error {
	control := filepath.Join(s.plan.Mount, "control")
	if err := os.MkdirAll(control, 0o755); err != nil {
		return err
	}
	type started struct {
		who     string
		process *roleProcess
		raw     []byte
		ended   chan struct{}
	}
	var roles []*started
	release := filepath.Join(control, "release")
	// On every return the agents are released first, so neither waits out the deadline for a
	// release that never comes, and only then is each role-init waited for.
	defer func() {
		_ = os.WriteFile(release, nil, 0o644)
		for _, role := range roles {
			<-role.ended
			_ = role.process.status.Close()
			finishGeneration(role.who, role.process, role.raw)
		}
	}()
	for _, role := range []struct{ name, sibling string }{{"b", "a"}, {"a", "b"}} {
		process, err := s.start(role.name, 1, microVMAgentPlan{Case: "proc-" + role.name, Label: "agent-" + role.name, Sibling: role.sibling, Control: control})
		if err != nil {
			return err
		}
		one := &started{who: "stage-" + role.name, process: process, ended: make(chan struct{})}
		go func() { one.raw, _ = io.ReadAll(one.process.status); close(one.ended) }()
		roles = append(roles, one)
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
		say("ns-"+kind, namespaceLink(kind))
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
	if err := os.WriteFile(filepath.Join(plan.Control, "b.pid"), []byte(self), 0o644); err != nil {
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
// path it is given and prints what the open answered under its label.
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
	exitHelper(t)
}

// runProbe runs the probe as a child of this process, in its own namespaces, opening opens, its
// lines under label going to this process's standard output.
func runProbe(t *testing.T, label string, opens ...microVMOpen) error {
	body, err := json.Marshal(microVMProbe{Label: label, Opens: opens})
	if err != nil {
		return err
	}
	probe := exec.Command(stageSelf, reentry(t, "TestMicroVMRoleProbeHelper")...)
	probe.Env = append(os.Environ(), microVMProbeEnv+"="+string(body))
	probe.Stdout, probe.Stderr = os.Stdout, os.Stderr
	return probe.Run()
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

// namespaceLink is the link of this process's namespace of kind, `pid:[4026531836]` say.
func namespaceLink(kind string) string {
	link, err := os.Readlink(filepath.Join("/proc/self/ns", kind))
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
