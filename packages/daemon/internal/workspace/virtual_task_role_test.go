//go:build linux

package workspace

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwstest"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
	"golang.org/x/sys/unix"
)

type taskRolePlan struct {
	Issue                    Workspace
	Run, Root, State, Remote string
	Tools                    map[string]string
	Base                     string
}

// The shim's provisioning entry runs in a slave mount namespace with admin.sock covered.
// The fake sidecar mounts in the container's namespace, after the role is running.
func TestTaskCopyMountedByShimInRole(t *testing.T) {
	t.Parallel()
	probe := exec.Command("unshare", "-Urnm", "/bin/true")
	if out, err := probe.CombinedOutput(); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("role namespace prerequisite: %v: %s", err, out)
		}
		t.Skipf("role namespace prerequisite unavailable: %v: %s", err, out)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestTaskCopyRoleStageHelper$", "-test.v", "-test.timeout=5m")
	cmd.Env = append(os.Environ(), "TASKCOPY_STAGE=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS, UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}, GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}, GidMappingsEnableSetgroups: false}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("namespaced task provision: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "task copies mounted and read: plan-1 plan-1.2") {
		t.Fatalf("no role evidence:\n%s", out)
	}
}

func TestTaskCopyRoleStageHelper(t *testing.T) {
	// Not parallel: a helper process with a mount namespace and layout of its own.
	if os.Getenv("TASKCOPY_STAGE") == "" {
		return
	}
	if err := unix.Mount("none", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		t.Fatal(err)
	}
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(testwait.Context(t), run, req)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"plan-1", "plan-1.2"} {
		pushRemoteBranch(t, run.remote, "legion/WIDGETS-42."+part, part+".txt")
	}
	root := WorkspaceRoot(req.StateDir)
	if err := unix.Mount(root, root, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(root, unix.MNT_DETACH)
	if err := unix.Mount("none", root, "", unix.MS_SHARED, ""); err != nil {
		t.Fatal(err)
	}
	server := vwstest.ServeRecord(t, func(r *vwsv1.Request) *vwsv1.Envelope {
		m := r.GetMountTaskCopy()
		if m == nil {
			return vwstest.Failure(vwsv1.Error_PERMISSION, "record only")
		}
		dest := issue.Dir + "." + m.Part
		if err := os.MkdirAll(dest, 0o755); err != nil {
			return vwstest.Failure(vwsv1.Error_INTERNAL, err.Error())
		}
		if out, err := exec.Command("mount", "-t", "tmpfs", "-o", "size=2m", "tmpfs", dest).CombinedOutput(); err != nil {
			return vwstest.Failure(vwsv1.Error_INTERNAL, fmt.Sprintf("mount: %v %s", err, out))
		}
		return vwstest.Response(&vwsv1.Response{Member: &vwsv1.Response_MountTaskCopy{MountTaskCopy: &vwsv1.MountTaskCopyResult{WorkspacePath: dest, MountId: m.CommitId}}})
	})
	adminSocket := filepath.Join(server.Run, "admin", "admin.sock")
	listener, err := net.Listen("unix", adminSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	control, err := net.Dial("unix", adminSocket)
	if err != nil {
		t.Fatalf("container cannot reach admin control: %v", err)
	}
	control.Close()
	plan := taskRolePlan{Issue: issue, Run: server.Run, Root: root, State: req.StateDir, Remote: run.remote, Tools: run.tools, Base: commitOf(t, issue.Clone, "main@origin")}
	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestTaskCopyRoleHelper$", "-test.v", "-test.timeout=4m")
	cmd.Env = append(os.Environ(), "TASKCOPY_ROLE="+string(body))
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS, UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}, GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}, GidMappingsEnableSetgroups: false}
	out, err := cmd.CombinedOutput()
	fmt.Print(string(out))
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"plan-1", "plan-1.2"} {
		if err := unix.Unmount(issue.Dir+"."+part, 0); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTaskCopyRoleHelper(t *testing.T) {
	// Not parallel: the shim stand-in runs in its own role namespace.
	raw := os.Getenv("TASKCOPY_ROLE")
	if raw == "" {
		return
	}
	var p taskRolePlan
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("none", "/", "", unix.MS_REC|unix.MS_SLAVE, ""); err != nil {
		t.Fatal(err)
	}
	admin := filepath.Join(p.Run, "admin")
	if err := unix.Mount("tmpfs", admin, "tmpfs", unix.MS_RDONLY, "size=1m"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(admin, "admin.sock")); !os.IsNotExist(err) {
		t.Fatalf("admin socket visible: %v", err)
	}
	virtualWorkspaceRoot, virtualWorkspaceStateDir, taskVWSRunDir = p.Root, p.State, p.Run
	run := &k6Runner{recordingRunner: &recordingRunner{t: t, remote: p.Remote, tools: p.Tools, timeout: testTimeout}}
	for _, part := range []string{"plan-1", "plan-1.2"} {
		task, err := ProvisionTask(testwait.Context(t), testwait.Context(t), run, p.Issue.Dir, "legion/WIDGETS-42."+part, func(line string) { t.Log(line) })
		if err != nil {
			t.Fatal(err)
		}
		var stat unix.Statfs_t
		if err := unix.Statfs(task.Dir, &stat); err != nil || stat.Type != unix.TMPFS_MAGIC {
			t.Fatalf("task is not the sidecar's tmpfs mount: type=%x, %v", stat.Type, err)
		}
		body, err := os.ReadFile(filepath.Join(task.Dir, part+".txt"))
		if err != nil || string(body) != "pushed from another clone\n" {
			t.Fatalf("role read task = %q, %v", body, err)
		}
		adds := run.vwsAdds()
		if adds[len(adds)-1].base != p.Base {
			t.Fatalf("base=%s want %s", adds[len(adds)-1].base, p.Base)
		}
	}
	fmt.Println("task copies mounted and read: plan-1 plan-1.2")
}
