package cgroupprobe

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/subreaper"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var orphans = subreaper.NewGuard()

// TestMain makes this process the reaper of its descendants' orphans. A tool's descendant whose
// parent is killed reparents to PID 1, and this container's PID 1 may be a sleep that never
// waits: the exited process then stays a zombie, `kill(pid, 0)` answers nil, and a test that
// requires disappearance reads a dead process as alive. Owning them here makes disappearance a
// true statement in both guest images rather than only under systemd.
func TestMain(m *testing.M) {
	stop, err := orphans.Serve(func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "cgroupprobe: "+format+"\n", args...)
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "cgroupprobe: reap this guest's orphans: %v\n", err)
		os.Exit(1)
	}
	defer stop()
	os.Exit(testwait.Run(m))
}

// With no cgroup option clone3 must fail, not fall back to starting the process
// elsewhere. Omitting cgroup.kill must leave the populated control failing;
// killing a parent instead must kill the outside control and fail this probe.
func TestCgroupProbe(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_PROBE_PARENT_cgroup") == "" {
		t.Skip("guest of credentialtest:cgroup_probe_test only")
	}
	for _, name := range []string{"cgroups", "systemd"} {
		t.Run(name, func(t *testing.T) {
			for _, ns := range []string{"cgroup", "pid"} {
				guest, err := os.Readlink("/proc/self/ns/" + ns)
				if err != nil {
					t.Fatal(err)
				}
				parent := os.Getenv("LEGION_PROBE_PARENT_" + ns)
				if parent == "" || parent == guest {
					t.Fatalf("%s namespace is not private: parent=%q guest=%q", ns, parent, guest)
				}
				t.Logf("private %s namespace: parent=%s guest=%s", ns, parent, guest)
			}
			var kernel unix.Utsname
			if err := unix.Uname(&kernel); err != nil {
				t.Fatal(err)
			}
			t.Logf("kernel=%s %s %s", unix.ByteSliceToString(kernel.Sysname[:]), unix.ByteSliceToString(kernel.Release[:]), unix.ByteSliceToString(kernel.Machine[:]))
			if name == "systemd" {
				comm, err := os.ReadFile("/proc/1/comm")
				if err != nil || strings.TrimSpace(string(comm)) != "systemd" {
					t.Fatalf("PID 1 is not systemd: %q, %v", comm, err)
				}
				out, err := exec.CommandContext(t.Context(), "systemctl", "is-system-running", "--wait").CombinedOutput()
				t.Logf("systemctl is-system-running --wait: %s", out)
				if err != nil || strings.TrimSpace(string(out)) != "running" {
					t.Fatalf("system manager is not running: %q, %v", out, err)
				}
			}
			t.Run("kernel", probeCgroup)
			t.Run("leaf", observeRealCgroupLeaf)
			t.Run("swap", swapRealCgroupLeaf)
			t.Run("stop", stopRealSession)
			t.Run("survivor", survivingProcessKeepsItsLeaf)
			t.Run("own", ownCgroupRoutesAgree)
		})
	}
}

func probeCgroup(t *testing.T) {
	t.Helper()
	const root = "/sys/fs/cgroup"
	var fs unix.Statfs_t
	if err := unix.Statfs(root, &fs); err != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		t.Fatalf("need cgroup v2 at %s: type=%#x error=%v", root, fs.Type, err)
	}
	// Never kill or populate the container/runner's root cgroup. Only this
	// freshly created leaf, in the private namespace, is writable by this test.
	leaf, err := os.MkdirTemp(root, "legion-cgroup-probe-")
	if err != nil {
		t.Fatalf("create child cgroup: %v", err)
	}
	t.Cleanup(func() {
		// Best-effort cleanup is confined to this test's leaf, even on failure.
		_ = os.WriteFile(filepath.Join(leaf, "cgroup.kill"), []byte("1"), 0)
		if err := os.Remove(leaf); err != nil {
			t.Errorf("remove probe cgroup: %v", err)
		}
	})
	fd, err := unix.Open(leaf, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	if populated(t, leaf) {
		t.Fatal("new cgroup is not empty")
	}
	outside := exec.CommandContext(t.Context(), "/bin/sleep", "30")
	if err := outside.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = outside.Process.Kill(); _ = outside.Wait() })
	controlGroup := membership(t, outside.Process.Pid)
	want := "/" + filepath.Base(leaf)
	if controlGroup == want {
		t.Fatal("outside control already belongs to the test cgroup")
	}
	child := exec.CommandContext(t.Context(), "/bin/sleep", "30")
	child.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: fd}
	if err := child.Start(); err != nil {
		t.Fatalf("clone3(CLONE_INTO_CGROUP): %v", err)
	}
	waited := false
	t.Cleanup(func() {
		if !waited {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	if got := membership(t, child.Process.Pid); got != want {
		t.Fatalf("clone3 child cgroup=%q, want %q; no parent-side move is allowed", got, want)
	}
	if !populated(t, leaf) {
		t.Fatal("live clone3 child was invisible in cgroup.events (control)")
	}
	pids, err := os.ReadFile(filepath.Join(leaf, "cgroup.procs"))
	if err != nil || strings.TrimSpace(string(pids)) != strconv.Itoa(child.Process.Pid) {
		t.Fatalf("cgroup.procs=%q, error=%v; want only child %d", pids, err, child.Process.Pid)
	}
	t.Logf("clone3(CLONE_INTO_CGROUP): child=%d cgroup=%s populated=1; outside control=%d cgroup=%s", child.Process.Pid, want, outside.Process.Pid, controlGroup)
	if err := os.WriteFile(filepath.Join(leaf, "cgroup.kill"), []byte("1"), 0); err != nil {
		t.Fatalf("write child cgroup.kill: %v", err)
	}
	err = child.Wait()
	waited = true
	status, ok := child.ProcessState.Sys().(syscall.WaitStatus)
	if err == nil || !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("child did not die from cgroup.kill: state=%v error=%v", child.ProcessState, err)
	}
	testwait.Eventually(t, "killed cgroup to read populated 0", func() bool { return !populated(t, leaf) })
	stat, readErr := os.ReadFile(fmt.Sprintf("/proc/%d/stat", outside.Process.Pid))
	_, tail, hasCommand := strings.Cut(string(stat), ") ")
	state := strings.Fields(tail)
	if err := outside.Process.Signal(syscall.Signal(0)); err != nil || readErr != nil || !hasCommand ||
		len(state) == 0 || state[0] == "Z" || state[0] == "X" || membership(t, outside.Process.Pid) != controlGroup {
		t.Fatalf("cgroup.kill harmed or hid the outside control: signal=%v read=%v stat=%q", err, readErr, stat)
	}
	t.Log("child cgroup.kill=1; child reaped after SIGKILL; populated=0; outside control still alive")
}

func membership(t *testing.T, pid int) string {
	t.Helper()
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if path, ok := strings.CutPrefix(line, "0::"); ok && strings.HasPrefix(path, "/") {
			return path
		}
	}
	t.Fatalf("PID %d has no readable unified cgroup membership: %q", pid, data)
	return ""
}

func populated(t *testing.T, group string) bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(group, "cgroup.events"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		switch line {
		case "populated 0":
			return false
		case "populated 1":
			return true
		}
	}
	t.Fatalf("missing populated flag in cgroup.events: %q", data)
	return true
}
