//go:build linux

package launcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"golang.org/x/sys/unix"
)

// The rig the microVM cases of this package share: the stage that stands for a microVM pod's
// container (microVMStageReport, asMicroVMStage, enterMicroVMStage), and the probe that a role's
// agent or a stage starts to read what a process of its namespaces can open and do
// (TestMicroVMRoleProbeHelper).

// microVMStageReport runs the role stage of plan (TestMicroVMRoleStageHelper) as a microVM stage
// (asMicroVMStage), with its layout on stageMountPoint and the case's beforeDeadline as the plan's
// Deadline, and answers every `<who> <key>=<value>` line the stage and its roles' agents printed
// (reported), with its whole output for a failure's message. It waits for the stage to end with no
// bound of its own (reentry): the stage is the init of its PID namespace, so its end ends every
// process it started, and its own -test.timeout ends it.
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
	stage.Env = testexec.SelfEnv(os.Environ(), microVMStageEnv+"="+string(encoded))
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

// microVMProbe is what the probe opens: each path by its name, which its line under Label carries,
// and, where Act names a process, what it reads when it tries to act as that process (actAs).
type microVMProbe struct {
	Label string
	Opens []microVMOpen
	Act   int
}

type microVMOpen struct{ Name, Path string }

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
	cmd.Env = testexec.SelfEnv(os.Environ(), microVMProbeEnv+"="+string(body))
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

// The mountinfo reader (mountLines, lastMountAt) takes a mount's filesystem type and super options
// from the two fields after the lone `-` that ends a mountinfo line's optional fields, whatever
// optional fields come before it, finds a mount point the table escapes by its own name, reads the
// last mount the table lists at a path, and finds nothing at a path no mount is at. The lines are
// written in mountinfo's format (proc_pid_mountinfo(5)) as Linux writes a microVM role's home
// overlay and its home layer; TestAMicroVMRoleRunsInNamespacesOfItsOwnWithoutAPIDNamespace logs the
// two lines it matched on the runner, which may stand in for these.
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
		mount, found := lastMountAt(mountLines(table), tc.path)
		if mount.fstype != tc.fstype || mount.options != tc.options || found != tc.found || found && !strings.Contains(table, mount.line) {
			t.Errorf("the mount at %s reads %q %q (found %v, line %q), want %q %q (found %v)", tc.path, mount.fstype, mount.options, found, mount.line, tc.fstype, tc.options, tc.found)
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
