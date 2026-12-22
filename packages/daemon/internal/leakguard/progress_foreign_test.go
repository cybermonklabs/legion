package leakguard

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// In an object store several worktrees share, another worktree's fetch writes a tmp_pack_* of its
// own into the read's pack directory, held open by a process of no process group of the read's,
// and it is no progress of the read's (packsArriving): a read that makes no progress of its own
// ends its bound after it began, while that pack still grows. The watch reads the pack directory
// from disk, as a push's is, and the foreign fetch is a real process that holds tmp_pack_foreign
// open and writes it every 300 ms for 20 s (packWriter), longer than a pack must live for any two
// samples to find it, and has written it before the watch starts. A quiet process of the read's
// own, a sleep in a group that joins the read, makes each sample read /proc for the read's
// groups' open files (heldPacks). Where /proc cannot be read, here a directory that holds none of
// it, every tmp_pack_* counts, and the foreign pack holds the read past its bound; so it does where
// /proc can be listed but the open files of a process of the read's groups cannot be read, here a
// directory that lists the quiet process with its open files unreadable, since what that process
// holds is not known.
func TestAnotherWorktreesFetchOnDiskHoldsNothingUp(t *testing.T) {
	t.Parallel()
	const bound, writes = 6 * time.Second, 67
	for _, row := range []struct {
		name string
		// proc makes the /proc the watch reads, for the quiet process pid.
		proc func(t *testing.T, pid int) string
		// held is whether the foreign pack must hold the read past its bound.
		held bool
	}{
		{"/proc read", func(t *testing.T, _ int) string {
			if _, err := os.ReadDir("/proc/self/fd"); err != nil {
				t.Skipf("this system's /proc cannot be read (%v), so every tmp_pack_* counts", err)
			}
			return "/proc"
		}, false},
		{"no /proc", func(t *testing.T, _ int) string { return t.TempDir() }, true},
		{"a process's open files unreadable", func(t *testing.T, pid int) string {
			if os.Geteuid() == 0 {
				t.Skip("root reads a directory of mode 0, so no open files are unreadable")
			}
			proc := t.TempDir()
			fds := filepath.Join(proc, strconv.Itoa(pid), "fd")
			for _, dir := range []string{filepath.Join(proc, "self", "fd"), fds} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(fds, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(fds, 0o700) })
			return proc
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			quiet := exec.Command("sleep", "600")
			quiet.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := quiet.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = syscall.Kill(-quiet.Process.Pid, syscall.SIGKILL)
				testwait.Returns(t, "the quiet process to end after its group's kill", func() { _ = quiet.Wait() })
			})
			proc := row.proc(t, quiet.Process.Pid)
			packs := t.TempDir()
			foreign := filepath.Join(packs, "tmp_pack_foreign")
			_, exited := packWriter(t, foreign, writes, "")
			testwait.Eventually(t, "the foreign fetch to write its pack", func() bool {
				info, err := os.Stat(foreign)
				return err == nil && info.Size() > 0
			})
			read, stop := watchProgress(context.Background(), bound, packsArriving(proc, packs, bound))
			defer stop()
			defer joined(read, quiet.Process.Pid)()
			if row.held {
				time.Sleep(bound + 2*time.Second)
				if read.Err() != nil {
					t.Fatalf("the watch ended the read while a tmp_pack_* grew and which packs were the read's could not be read: %v", context.Cause(read))
				}
				return
			}
			testwait.Receive(t, "the watch to end a read that makes no progress of its own", read.Done())
			select {
			case <-exited:
				t.Errorf("the watch ended the read only after another worktree's fetch had ended: its pack held the read up")
			default:
			}
			if got := stalledBy(read); got != bound {
				t.Errorf("the read's end names the bound %s, want %s (cause %v)", got, bound, context.Cause(read))
			}
		})
	}
}

// A pack counted at a sample that could not read the open files of a process of the read's
// groups, and gone at the next, gives an end there (packsArriving) only while those files still
// cannot be read: the pack may have been the read's own, and git may still compare what it
// fetched. Once they can be read, the gone pack was never the read's, and gives none. Each row
// samples by hand, with a fake /proc that lists a quiet process of a group of its own with its
// open files unreadable, and a pack written just before; the pack is removed before the second
// sample, and the readable row makes the open files readable first.
func TestAPackGoneWhileAProcessCannotBeReadCountsOnlyWhileItCannot(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory of mode 0, so no open files are unreadable")
	}
	const bound = 2 * time.Minute
	for _, row := range []struct {
		name     string
		readable bool
	}{
		{"still unreadable", false},
		{"readable again", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			quiet := exec.Command("sleep", "600")
			quiet.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := quiet.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = syscall.Kill(-quiet.Process.Pid, syscall.SIGKILL)
				testwait.Returns(t, "the quiet process to end after its group's kill", func() { _ = quiet.Wait() })
			})
			proc := t.TempDir()
			fds := filepath.Join(proc, strconv.Itoa(quiet.Process.Pid), "fd")
			for _, dir := range []string{filepath.Join(proc, "self", "fd"), fds} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(fds, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(fds, 0o700) })
			packs := t.TempDir()
			pack := filepath.Join(packs, "tmp_pack_x")
			if err := os.WriteFile(pack, make([]byte, 1024), 0o600); err != nil {
				t.Fatal(err)
			}
			arriving := packsArriving(proc, packs, bound)
			progressed, groups := time.Now().Add(-time.Minute), []int{quiet.Process.Pid}
			if at := arriving(progressed, groups); at.IsZero() {
				t.Fatal("a sample that could not read a process's open files answered the zero time, want the pack's last write")
			}
			if err := os.Remove(pack); err != nil {
				t.Fatal(err)
			}
			if row.readable {
				if err := os.Chmod(fds, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			gone := time.Now()
			at := arriving(progressed, groups)
			switch {
			case row.readable && !at.IsZero():
				t.Errorf("the sample that found the pack gone, once the open files could be read, answered %s, want the zero time", at)
			case !row.readable && at.Before(gone):
				t.Errorf("the sample that found the pack gone, while the open files still could not be read, answered %s, want its own time, no sooner than %s", at, gone)
			}
		})
	}
}

// packWriter starts a process, in a process group of its own, that holds the file at path open,
// writes 1 KiB to it every 300 ms, writes times, then closes it, and where renamed is not empty
// renames it there 200 ms later, and ends: a fetch's index-pack as the watch sees it, which closes
// the pack before it writes the pack's .promisor and renames it. It answers the process and a
// channel closed once the process has ended. The test's end stops the process's group.
func packWriter(t *testing.T, path string, writes int, renamed string) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	const script = `exec 3>>"$1"
i=0
while [ "$i" -lt "$2" ]; do
	sleep 0.3
	printf '%1024s' '' >&3
	i=$((i + 1))
done
exec 3>&-
if [ -n "$3" ]; then sleep 0.2; mv "$1" "$3"; fi
`
	writer := exec.Command("sh", "-c", script, "_", path, strconv.Itoa(writes), renamed)
	writer.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := writer.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = writer.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-writer.Process.Pid, syscall.SIGKILL)
		testwait.Receive(t, "the pack writer to end after its group's kill", exited)
	})
	return writer, exited
}
