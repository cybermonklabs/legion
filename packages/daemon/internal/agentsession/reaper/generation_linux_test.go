package reaper

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/google/uuid"
)

// The generation's pinned cgroup is written durably before any fork, so a reaper that crashes
// between the record and the first start still names the instance its children were placed in.
func TestTheGenerationRecordsItsInstanceBeforeAnyFork(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenUnbound(t, dir, 7)
	if err := s.Bind(41, ""); err != nil {
		t.Fatal(err)
	}

	recorded, err := readGeneration(filepath.Join(dir, generationName))
	if err != nil {
		t.Fatal(err)
	}
	if recorded.Generation != 7 || recorded.InstanceID != 41 {
		t.Fatalf("the durable record is %+v; want generation 7 bound to instance 41", recorded)
	}

	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	child, err := s.Start(id, []string{"/bin/true"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child.PID, syscall.SIGKILL) })
	after, err := readGeneration(filepath.Join(dir, generationName))
	if err != nil {
		t.Fatal(err)
	}
	if after.InstanceID != 41 || !after.Started {
		t.Fatalf("after the first start the record is %+v; want the same instance, marked started", after)
	}
}

// A reaper refuses to fork before its generation names the instance its children belong to, so no
// process can exist that no record covers.
func TestNoForkBeforeTheInstanceIsRecorded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenUnbound(t, dir, 7)
	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Start(id, []string{"/bin/true"}, dir); !errors.Is(err, ErrNoInstance) {
		t.Fatalf("a child was forked before the generation named its instance: %v", err)
	}
}

// A reaper that restarts reads its generation's instance back. An instance it never recorded is
// unknown, not absent: the caller is refused rather than told there is none.
func TestARestartedReaperKnowsItsInstanceOrSaysItDoesNot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenUnbound(t, dir, 7)
	if err := s.Bind(41, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	restarted := listenTest(t, dir, 7)
	instance, err := restarted.Instance()
	if err != nil {
		t.Fatal(err)
	}
	if instance != 41 {
		t.Fatalf("the restarted reaper names instance %d; it recorded 41", instance)
	}

	fresh := listenUnbound(t, t.TempDir(), 7)
	if _, err := fresh.Instance(); !errors.Is(err, ErrNoInstance) {
		t.Fatalf("a reaper with no record answered %v; an unrecorded instance is unknown", err)
	}
}

// The generation's instance is bound once. A second, different instance is refused, so no record
// can be moved to a cgroup the generation's children were never in.
func TestTheGenerationsInstanceIsBoundOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenUnbound(t, dir, 7)
	if err := s.Bind(41, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Bind(41, ""); err != nil {
		t.Fatalf("binding the same instance again was refused: %v", err)
	}
	if err := s.Bind(42, ""); !errors.Is(err, ErrInstanceChanged) {
		t.Fatalf("the generation's instance was moved to another cgroup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, generationName)); err != nil {
		t.Fatal(err)
	}
}
