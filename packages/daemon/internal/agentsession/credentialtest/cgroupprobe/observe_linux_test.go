package cgroupprobe

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
)

// The production Pin, Check, Empty, Kill and Observe run against a fresh private cgroup v2 leaf,
// with a process outside the leaf that must survive the kill.
func TestObserveARealCgroupLeaf(t *testing.T) {
	if os.Getenv("LEGION_PROBE_PARENT_cgroup") == "" {
		t.Skip("guest of credentialtest:cgroup_probe_test only")
	}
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

	outside := exec.Command("/bin/sh", "-c", "sleep 300")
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

	inside := exec.Command("/bin/sh", "-c", "sleep 300")
	if err := inside.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inside.Process.Kill(); _ = inside.Wait() })
	if err := os.WriteFile(filepath.Join(leaf, "cgroup.procs"), []byte(strconv.Itoa(inside.Process.Pid)), 0o644); err != nil {
		t.Fatalf("move a process into the leaf: %v", err)
	}
	if empty, err := pinned.Empty(); err != nil || empty {
		t.Fatalf("a leaf holding a live process read empty=%v, %v; want populated", empty, err)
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
	t.Log("Pin/Check/Empty/Kill/Observe on a real leaf; populated before kill, empty after; outside control alive")
}
