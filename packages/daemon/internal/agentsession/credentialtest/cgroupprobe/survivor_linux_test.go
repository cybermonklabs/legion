package cgroupprobe

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
)

// A call that returns while leaving a process behind must not be reported as ended.
//
// This is the shape that fails silently if the leaf is dropped when the child exits: the tool
// returns, its leaf is removed, the kill then has nothing to end and the drain reads no leaf at
// all, so it answers Empty=true while the left-behind process runs. Nothing looks wrong. The
// leaf must therefore survive the child's exit for as long as anything is in it.
//
// The control for this case is the version that answers Empty=true with the survivor alive.
func survivingProcessKeepsItsLeaf(t *testing.T) {
	t.Helper()
	const root = "/sys/fs/cgroup"
	var fs unix.Statfs_t
	if err := unix.Statfs(root, &fs); err != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		t.Fatalf("need cgroup v2 at %s: type=%#x error=%v", root, fs.Type, err)
	}
	binary := os.Getenv("LEGION_TEST_TOOLREAP")
	if binary == "" {
		t.Fatal("LEGION_TEST_TOOLREAP names no reaper binary")
	}

	leaf := makeLeaf(t, root, "legion-survivor-")
	dir := t.TempDir()
	socket := filepath.Join(dir, "reap.sock")
	const generation = int64(1)
	reaperCmd := exec.Command(binary, "--socket", socket, "--generation", strconv.FormatInt(generation, 10))
	reaperCmd.Stderr = os.Stderr
	if _, err := orphans.Start(reaperCmd); err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	go func() { _ = reaperCmd.Wait(); close(gone) }()
	t.Cleanup(func() { _ = reaperCmd.Process.Signal(syscall.SIGTERM); <-gone })

	client := dialWithin(t, socket, generation, 10*time.Second)
	defer client.Close()
	pinned, err := reaper.Pin(leaf)
	if err != nil {
		t.Fatal(err)
	}
	defer pinned.Close()
	if err := client.Bind(pinned.KernelID, leaf); err != nil {
		t.Fatal(err)
	}

	// The tool forks a process that outlives it, prints its pid, and returns at once.
	attempt := uuid.New()
	if err := client.Claim(attempt); err != nil {
		t.Fatal(err)
	}
	inR, inW, _ := os.Pipe()
	outR, outW, _ := os.Pipe()
	errR, errW, _ := os.Pipe()
	t.Cleanup(func() {
		for _, f := range []*os.File{inW, outR, errR} {
			_ = f.Close()
		}
	})
	child, err := client.Launch(attempt,
		[]string{"/bin/sh", "-c", `/bin/sleep 300 & echo $!`}, dir,
		[3]*os.File{inR, outW, errW}, false)
	for _, f := range []*os.File{inR, outW, errW} {
		_ = f.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	survivor := readPID(t, outR)
	t.Cleanup(func() { _ = syscall.Kill(survivor, syscall.SIGKILL) })

	// The tool itself is gone; the process it left is not.
	deadline := time.Now().Add(15 * time.Second)
	for syscall.Kill(child.PID, 0) == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if syscall.Kill(child.PID, 0) == nil {
		t.Fatalf("the tool %d did not return", child.PID)
	}
	if err := syscall.Kill(survivor, 0); err != nil {
		t.Fatalf("the process the tool left behind is already gone: %v", err)
	}
	if got := cgroupOf(t, survivor); !strings.Contains(got, "/call-") {
		t.Fatalf("the survivor is in %q, not the call's leaf; the leaf was dropped", got)
	}
	callLeaf := filepath.Join(leaf, filepath.Base(cgroupOf(t, survivor)))
	if _, err := os.Stat(callLeaf); err != nil {
		t.Fatalf("the survivor's call leaf is not %s under the generation's directory: %v", callLeaf, err)
	}

	// The drain must NOT report ended while that process runs.
	if err := client.Seal(); err != nil {
		t.Fatal(err)
	}
	challenge := reaper.Challenge{
		DrainID: uuid.NewString(), Cutoff: 11, Generation: generation,
		RequestSeq: 3, InstanceID: pinned.KernelID,
	}
	seen, err := client.Report(challenge, generation, 3)
	if err != nil {
		t.Fatalf("the challenged observation: %v", err)
	}
	if seen.Empty {
		t.Fatalf("the drain reported the calls ended while %d runs in the call's leaf", survivor)
	}

	// Once it is ended, the same question answers the other way — for a NEW drain, since the
	// first answer for a drain is replayed and must not change.
	if err := client.Kill(); err != nil {
		t.Fatal(err)
	}
	after := challenge
	after.DrainID = uuid.NewString()
	// One absolute deadline, taken before the loop. Comparing now with now+15s compares a moment
	// with a later moment every time and is always true, so the loop would spin until the outer
	// target killed the run with no reason printed, and the failure below could never fire.
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		seen, err = client.Report(after, generation, 3)
		if err != nil {
			t.Fatalf("the challenged observation after the kill: %v", err)
		}
		if seen.Empty {
			break
		}
		time.Sleep(20 * time.Millisecond)
		after.DrainID = uuid.NewString()
	}
	if !seen.Empty {
		t.Fatalf("the calls never read ended after the leaf of %d was killed; the leaf is still populated", survivor)
	}
	if syscall.Kill(survivor, 0) == nil {
		t.Fatalf("the survivor %d outlived the kill of its leaf", survivor)
	}
	if _, err := os.Stat(callLeaf); !os.IsNotExist(err) {
		t.Fatalf("the call leaf %s is still there after the drain read its calls ended: %v", callLeaf, err)
	}
	_ = reaperCmd.Process.Signal(syscall.SIGTERM)
	<-gone
	if err := os.Remove(leaf); err != nil {
		t.Fatalf("the generation's directory %s could not be removed once its reaper ended: %v", leaf, err)
	}
	t.Logf("tool %d returned leaving %d in its leaf; drain refused ended until the leaf was killed", child.PID, survivor)
}
