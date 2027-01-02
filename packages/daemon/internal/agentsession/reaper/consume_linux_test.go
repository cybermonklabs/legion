package reaper

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The reaper records the identity of the process it started at the moment it started it, so a
// later reconciliation can tell that process from a pid the kernel reused.
func TestAStartedChildCarriesItsConsumeIdentity(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	child, err := s.Start(id, []string{"/bin/sleep", "300"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child.PID, syscall.SIGKILL) })

	if child.Start == 0 {
		t.Fatal("the child carries no start time")
	}
	if child.BootID == "" {
		t.Fatal("the child carries no boot id")
	}
	if boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		if want := trimLine(string(boot)); child.BootID != want {
			t.Fatalf("the child's boot id is %q; this boot is %q", child.BootID, want)
		}
	}
	for _, ns := range []struct {
		kind string
		got  uint64
	}{{"pid", child.PIDNS}, {"cgroup", child.CgroupNS}} {
		if ns.got == 0 {
			t.Fatalf("the child carries no %s namespace", ns.kind)
		}
		var stat syscall.Stat_t
		if err := syscall.Stat(filepath.Join("/proc", strconv.Itoa(child.PID), "ns", ns.kind), &stat); err != nil {
			t.Fatal(err)
		}
		if ns.got != stat.Ino {
			t.Fatalf("the child's %s namespace is %d; the process is in %d", ns.kind, ns.got, stat.Ino)
		}
	}
}

// A reaper that cannot answer is not a reason to wait: the client gives an explicit refusal
// within its deadline, which the executor turns into missing evidence.
func TestAnUnansweringReaperRefusesRatherThanBlocks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	client, err := Dial(filepath.Join(dir, "reap.sock"), 7)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	client.Deadline = 200 * time.Millisecond

	s.pause()
	defer s.resume()
	done := make(chan error, 1)
	go func() {
		_, err := client.Attempts()
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNoAnswer) {
			t.Fatalf("a stopped reaper answered %v; want ErrNoAnswer", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the client waited on a reaper that cannot answer")
	}
}

// The reaper answers the observation it first gave for a drain, unchanged, however many times the
// executor asks and whatever the cgroup reads later.
func TestADrainsObservationIsAnsweredUnchanged(t *testing.T) {
	t.Parallel()
	s := listenTest(t, t.TempDir(), 7)
	leaf, stop := populatedLeaf(t)
	challenge := Challenge{DrainID: "drain-1", Cutoff: 11, Generation: 7, RequestSeq: 3, InstanceID: leaf.KernelID}

	first, err := s.Report(leaf, challenge, 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	if first.Empty {
		t.Fatal("a populated leaf was reported empty")
	}
	stop()
	again, err := s.Report(leaf, challenge, 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Fatalf("the same drain was answered %+v then %+v; a retry must repeat the first report", first, again)
	}
}

// A reaper that restarted re-sends the report it already gave for a drain, so a retry after a
// crash can never produce a second, different observation.
func TestARestartedReaperRepeatsItsReport(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	leaf, stop := populatedLeaf(t)
	challenge := Challenge{DrainID: "drain-1", Cutoff: 11, Generation: 7, RequestSeq: 3, InstanceID: leaf.KernelID}
	first, err := s.Report(leaf, challenge, 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	restarted := listenTest(t, dir, 7)
	stop()
	again, err := restarted.Report(leaf, challenge, 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Fatalf("after a restart the drain was answered %+v; the first report was %+v", again, first)
	}
}

// Only an aborted right whose abort is kept proves that no process of it can exist. A claimed
// right proves nothing yet, since a launch may still use it, and a started attempt is never such
// a proof, even after its child has gone.
func TestNoForkIsProvedOnlyByAKeptAbort(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	claimed, aborted, started := uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{claimed, aborted, started} {
		if err := s.Claim(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Abort(aborted); err != nil {
		t.Fatal(err)
	}
	child, err := s.Start(started, []string{"/bin/true"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child.PID, syscall.SIGKILL) })

	for _, want := range []struct {
		id    uuid.UUID
		proof bool
		why   string
	}{
		{claimed, false, "a claimed right can still be used by a launch, so it proves nothing yet"},
		{aborted, true, "an irreversibly aborted right can never fork"},
		{started, false, "a started attempt forked a process, whatever became of it"},
	} {
		got, err := s.NoFork(want.id)
		if err != nil {
			t.Fatal(err)
		}
		if got != want.proof {
			t.Fatalf("NoFork answered %v for the attempt where %s", got, want.why)
		}
	}
	if _, err := s.NoFork(uuid.New()); !errors.Is(err, ErrNoClaim) {
		t.Fatalf("NoFork claimed a proof for an attempt this reaper never held: %v", err)
	}
}
