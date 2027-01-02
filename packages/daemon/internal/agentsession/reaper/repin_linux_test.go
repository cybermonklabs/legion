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
			repinLeaves(&Instance{path: dir}, held, Pin)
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

// The same rule as TestARestartedReaperPinsOnlyTheLeafItCloned, on a leg with no cgroup v2: the
// pin reads an ordinary directory laid out as a leaf (cgroup.events and cgroup.kill) and gives it
// the kernel id 7. A cloned line that names another id must leave the directory unpinned, so the
// drain's kill never writes its cgroup.kill and the removed leaf covers the clone. Control: a
// cloned line that names id 7 pins it, the drain reads it populated, and the kill writes it. Pin by
// path alone, as before, and the first case fails at "the kill reached".
func TestARestartedReaperPinsOnlyTheLeafItClonedByItsID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		leafID uint64
	}{
		{name: "a_directory_of_another_id_at_its_name", leafID: 8},
		{name: "control_the_leaf_of_its_id", leafID: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// repinLeaves walks only the instance's path, and KillCalls only asks that one is held.
			instanceDir := t.TempDir()
			instance := &Instance{path: instanceDir}
			id := uuid.New()
			leafPath := filepath.Join(instanceDir, callLeafPrefix+id.String())
			if err := os.Mkdir(leafPath, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(leafPath, "cgroup.events"), []byte("populated 1\nfrozen 0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(leafPath, "cgroup.kill"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			// An Instance over the directory's descriptor, read and killed through it as a pinned
			// cgroup is, with the kernel id 7.
			pinAs7 := func(path string) (*Instance, error) {
				dir, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
				if err != nil {
					return nil, err
				}
				t.Cleanup(func() { _ = dir.Close() })
				return &Instance{path: path, dir: dir, KernelID: 7}, nil
			}
			held := map[uuid.UUID]*attempt{id: {state: StateClaimed, cloned: true, leafID: tc.leafID}}
			repinLeaves(instance, held, pinAs7)
			at := held[id]
			s := &Supervisor{sealed: true, attempts: held, instance: instance}
			killErr := s.KillCalls()
			killed, err := os.ReadFile(filepath.Join(leafPath, "cgroup.kill"))
			if err != nil {
				t.Fatal(err)
			}
			ended, endErr := s.callsEnded()
			if tc.leafID != 7 {
				if at.leaf != nil || !at.leafGone || at.leafUnread != nil {
					t.Fatalf("a directory of another id at the leaf's name was taken as the leaf: pinned %v, gone %v, unread %v", at.leaf != nil, at.leafGone, at.leafUnread)
				}
				if killErr != nil || len(killed) != 0 {
					t.Fatalf("the kill reached a cgroup that is not the attempt's: wrote %q, %v", killed, killErr)
				}
				if endErr != nil || !ended {
					t.Fatalf("callsEnded answered %v, %v for a clone whose leaf the kernel removed; want true, nil", ended, endErr)
				}
				return
			}
			if at.leaf == nil || at.leafGone || at.leafUnread != nil {
				t.Fatalf("the leaf of the cloned line's id was not pinned again: gone %v, unread %v", at.leafGone, at.leafUnread)
			}
			if killErr != nil || string(killed) != "1" {
				t.Fatalf("the kill did not reach the attempt's own leaf: wrote %q, %v", killed, killErr)
			}
			if endErr != nil || ended {
				t.Fatalf("callsEnded answered %v, %v while the attempt's leaf reads populated; want false, nil", ended, endErr)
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
			repinLeaves(instance, held, Pin)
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
