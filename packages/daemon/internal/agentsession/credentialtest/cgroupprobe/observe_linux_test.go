package cgroupprobe

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
)

func observeRealCgroupLeaf(t *testing.T) {
	t.Helper()
	const root = "/sys/fs/cgroup"
	var fs unix.Statfs_t
	if err := unix.Statfs(root, &fs); err != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		t.Fatalf("need cgroup v2 at %s: type=%#x error=%v", root, fs.Type, err)
	}
	leaf, err := os.MkdirTemp(root, "legion-observe-")
	if err != nil {
		t.Fatalf("create child cgroup: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(leaf) })

	outside := exec.Command("/bin/sleep", "300")
	if err := outside.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = outside.Process.Kill(); _ = outside.Wait() })

	pinned, err := reaper.Pin(leaf)
	if err != nil {
		t.Fatalf("Pin refused a real cgroup leaf: %v", err)
	}
	t.Cleanup(func() { _ = pinned.Close() })
	if pinned.KernelID == 0 {
		t.Fatal("the kernel gave no identity for a real cgroup leaf")
	}
	if err := pinned.Check(); err != nil {
		t.Fatalf("Check refused the unchanged leaf: %v", err)
	}
	if empty, err := pinned.Empty(); err != nil || !empty {
		t.Fatalf("a fresh leaf read empty=%v, %v; want empty", empty, err)
	}

	inside := exec.Command("/bin/sleep", "300")
	inside.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: pinned.FD()}
	if err := inside.Start(); err != nil {
		t.Fatalf("clone into the pinned leaf: %v", err)
	}
	t.Cleanup(func() { _ = inside.Process.Kill(); _ = inside.Wait() })
	if empty, err := pinned.Empty(); err != nil || empty {
		t.Fatalf("a leaf holding a cloned process read empty=%v, %v; want populated", empty, err)
	}

	challenge := reaper.Challenge{DrainID: "guest-drain", Cutoff: 11, Generation: 7, RequestSeq: 3, InstanceID: pinned.KernelID}
	got, err := pinned.Observe(challenge, 7, 3)
	if err != nil {
		t.Fatalf("Observe refused its own challenge: %v", err)
	}
	if got.Empty {
		t.Fatal("Observe reported a populated leaf as empty")
	}
	other := challenge
	other.InstanceID = pinned.KernelID + 1
	if _, err := pinned.Observe(other, 7, 3); !errors.Is(err, reaper.ErrChallengeBinding) {
		t.Fatalf("Observe accepted a challenge naming another instance: %v", err)
	}
	if _, err := pinned.Observe(challenge, 8, 3); !errors.Is(err, reaper.ErrChallengeBinding) {
		t.Fatalf("Observe accepted a challenge for another generation: %v", err)
	}

	if err := pinned.Kill(); err != nil {
		t.Fatalf("Kill the leaf: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, err := pinned.Observe(challenge, 7, 3)
		if err != nil {
			t.Fatalf("Observe after Kill: %v", err)
		}
		if got.Empty {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatal("the leaf never read empty after cgroup.kill")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := outside.Process.Signal(unix.Signal(0)); err != nil {
		t.Fatalf("the control outside the leaf did not survive cgroup.kill: %v", err)
	}
	state, err := os.ReadFile("/proc/" + strconv.Itoa(outside.Process.Pid) + "/stat")
	if err != nil {
		t.Fatalf("read the outside control's state: %v", err)
	}
	fields := strings.Fields(string(state[strings.LastIndexByte(string(state), ')')+1:]))
	if len(fields) == 0 || fields[0] == "Z" || fields[0] == "X" {
		t.Fatalf("the outside control is not running after cgroup.kill: state %q", fields)
	}
	t.Logf("Pin/Check/Empty/Kill/Observe on a real leaf; populated after CLONE_INTO_CGROUP, empty after kill; outside control in state %s", fields[0])
}
