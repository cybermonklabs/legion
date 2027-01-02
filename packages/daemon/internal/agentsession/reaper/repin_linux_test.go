package reaper

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A restarted reaper answers that its calls ended only for clones it can still account for. A
// leaf it could not read again, and a clone with no child named and no leaf held, are answered
// as unobservable, never as ended, so a drain cannot discharge a right whose clone may run.
//
// Controls, in the same test: a leaf the kernel removed and a failed exec with no leaf are
// covered, and the same supervisor answers ended. Skip the Pin error in repinLeaves, or drop the
// unobservable checks in callsEnded, and the first two cases fail at "answered ended".
//
// The instance is an ordinary directory: repinLeaves only walks its path, and Pin refuses an
// ordinary directory as it refuses any cgroup it cannot read, so no cgroup v2 is needed here.
func TestARestartedReaperNeverCoversACloneItCannotSee(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		state     State
		leafID    uint64
		dirAtLeaf bool
		wantEnded bool
	}{
		{name: "a_leaf_that_cannot_be_read", state: StateClaimed, leafID: 42, dirAtLeaf: true},
		{name: "a_clone_with_no_child_and_no_leaf", state: StateClaimed},
		{name: "control_a_leaf_the_kernel_removed", state: StateClaimed, leafID: 42, wantEnded: true},
		{name: "control_a_failed_exec_with_no_leaf", state: StateFailed, wantEnded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			id := uuid.New()
			if tc.dirAtLeaf {
				if err := os.Mkdir(filepath.Join(dir, callLeafPrefix+id.String()), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			held := map[uuid.UUID]*attempt{id: {state: tc.state, cloned: true, leafID: tc.leafID}}
			repinLeaves(&Instance{path: dir}, held)
			if held[id].leaf != nil {
				t.Fatalf("a leaf that is not a cgroup was pinned for attempt %s", id)
			}
			s := &Supervisor{sealed: true, attempts: held}
			ended, err := s.callsEnded()
			if tc.wantEnded {
				if err != nil || !ended {
					t.Fatalf("callsEnded answered %v, %v for a clone the journal covers; want true, nil", ended, err)
				}
				return
			}
			if ended {
				t.Fatal("callsEnded answered ended for a clone the restarted reaper cannot see")
			}
			if !errors.Is(err, errCallUnobservable) {
				t.Fatalf("callsEnded answered %v; want errCallUnobservable", err)
			}
		})
	}
}

// A restarted reaper pins again only the leaf its cloned line named, by kernel id. A cgroup made
// at the leaf's name after that leaf was removed is another cgroup: it is not pinned, so the
// drain's kill never reaches a process in it, and the removed leaf covers the clone.
//
// Control: the leaf the clone was made into is pinned again, its process is killed by the drain,
// and the drain answers ended only after that. Pin the leaf by path alone, as before, and the
// first case fails at "the kill ended a process in a cgroup that is not the attempt's".
func TestARestartedReaperPinsOnlyTheLeafItCloned(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		replaced bool
	}{
		{name: "a_cgroup_made_at_its_name_later", replaced: true},
		{name: "control_the_leaf_the_clone_was_made_into"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			instancePath := leafCgroup(t)
			instance, err := Pin(instancePath)
			if err != nil {
				t.Fatalf("Pin refused a real cgroup: %v", err)
			}
			t.Cleanup(func() { _ = instance.Close() })
			id := uuid.New()
			leafPath := filepath.Join(instancePath, callLeafPrefix+id.String())
			if err := os.Mkdir(leafPath, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = os.WriteFile(filepath.Join(leafPath, "cgroup.kill"), []byte("1"), 0)
				testwait.Eventually(t, "the leaf to be removed", func() bool {
					err := os.Remove(leafPath)
					return err == nil || errors.Is(err, os.ErrNotExist)
				})
			})
			atPath, err := Pin(leafPath)
			if err != nil {
				t.Fatal(err)
			}
			leafID := atPath.KernelID
			if err := atPath.Close(); err != nil {
				t.Fatal(err)
			}
			if tc.replaced {
				// The cloned line names a leaf that no longer exists: no cgroup has this id.
				leafID++
			}
			fd, err := unix.Open(leafPath, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			inside := exec.Command("/bin/sleep", "300")
			inside.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: fd}
			err = inside.Start()
			_ = unix.Close(fd)
			if err != nil {
				t.Fatalf("clone a process into the cgroup at the leaf's name: %v", err)
			}
			reaped := make(chan error, 1)
			go func() {
				_, err := inside.Process.Wait()
				reaped <- err
			}()
			t.Cleanup(func() {
				_ = inside.Process.Kill()
				<-reaped
			})

			held := map[uuid.UUID]*attempt{id: {state: StateClaimed, cloned: true, leafID: leafID}}
			repinLeaves(instance, held)
			at := held[id]
			if at.leafUnread != nil {
				t.Fatalf("the leaf could not be read: %v", at.leafUnread)
			}
			s := &Supervisor{sealed: true, attempts: held, instance: instance}
			if tc.replaced {
				if at.leaf != nil || !at.leafGone {
					t.Fatalf("a cgroup of another id at the leaf's name was taken as the leaf: pinned %v, gone %v", at.leaf != nil, at.leafGone)
				}
				if err := s.KillCalls(); err != nil {
					t.Fatal(err)
				}
				// cgroup.kill signals every process in the cgroup before the write returns, so a
				// kill that reached this one ends it well inside this wait.
				select {
				case err := <-reaped:
					reaped <- err
					t.Fatal("the kill ended a process in a cgroup that is not the attempt's")
				case <-time.After(2 * time.Second):
				}
				if ended, err := s.callsEnded(); err != nil || !ended {
					t.Fatalf("callsEnded answered %v, %v for a clone whose leaf the kernel removed; want true, nil", ended, err)
				}
				return
			}
			if at.leaf == nil || at.leaf.KernelID != leafID || at.leafGone {
				t.Fatalf("the leaf the clone was made into was not pinned again (gone %v)", at.leafGone)
			}
			t.Cleanup(func() { _ = at.leaf.Close() })
			if ended, err := s.callsEnded(); err != nil || ended {
				t.Fatalf("callsEnded answered %v, %v while a process runs in the attempt's leaf; want false, nil", ended, err)
			}
			if err := s.KillCalls(); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the kill to end the process in the attempt's leaf", reaped)
			reaped <- nil
			testwait.Eventually(t, "the drain to answer that the calls ended", func() bool {
				ended, err := s.callsEnded()
				if err != nil {
					t.Logf("read the calls: %v", err)
				}
				return ended
			})
		})
	}
}
