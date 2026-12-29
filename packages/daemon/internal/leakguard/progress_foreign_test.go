package leakguard

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestAnotherWorktreesFetchOnDiskHoldsNothingUp(t *testing.T) {
	t.Parallel()
	const bound, writes = 6 * time.Second, 67
	for _, row := range []struct {
		name string
		proc func(t *testing.T, pid int) string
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
			write, finish, exited := foreignPackWriter(t, foreign)
			guard := testwait.Remaining(t)
			synctest.Test(t, func(t *testing.T) {
				write(t)
				read, stop := watchProgress(context.Background(), bound, packsArriving(proc, packs, bound))
				defer stop()
				defer joined(read, quiet.Process.Pid)()
				var heldUntil <-chan time.Time
				if row.held {
					held := time.NewTimer(bound + 2*time.Second)
					defer held.Stop()
					heldUntil = held.C
				}
				watchdog, cancel := context.WithTimeout(context.Background(), guard)
				defer cancel()
				tick := time.NewTicker(300 * time.Millisecond)
				defer tick.Stop()
				for n := 1; ; {
					select {
					case <-tick.C:
						write(t)
						n++
						if n == writes {
							tick.Stop()
							finish()
						}
					case <-heldUntil:
						if read.Err() != nil {
							t.Fatalf("the watch ended the read while a tmp_pack_* grew and which packs were the read's could not be read: %v", context.Cause(read))
						}
						return
					case <-read.Done():
						if row.held {
							t.Fatalf("the watch ended the read while a tmp_pack_* grew and which packs were the read's could not be read: %v", context.Cause(read))
						}
						select {
						case <-exited:
							t.Errorf("the watch ended the read only after another worktree's fetch had ended: its pack held the read up")
						default:
						}
						if got := stalledBy(read); got != bound {
							t.Errorf("the read's end names the bound %s, want %s (cause %v)", got, bound, context.Cause(read))
						}
						return
					case <-watchdog.Done():
						t.Fatal("the watch did not end a read that made no progress of its own")
					}
				}
			})
		})
	}
}

func TestHeldPacksReadsEachProcessOnce(t *testing.T) {
	proc := t.TempDir()
	pid := os.Getpid()
	group, err := syscall.Getpgid(pid)
	if err != nil {
		t.Fatal(err)
	}
	fds := filepath.Join(proc, strconv.Itoa(pid), "fd")
	if err := os.MkdirAll(fds, 0o700); err != nil {
		t.Fatal(err)
	}
	pack := filepath.Join(t.TempDir(), "tmp_pack_test")
	if err := os.WriteFile(pack, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(pack, filepath.Join(fds, "3")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(pack)
	if err != nil {
		t.Fatal(err)
	}
	fdReads := 0
	held, read := heldPacks(proc, []int{group}, map[string]os.FileInfo{"tmp_pack_test": info}, func(dir string) ([]os.DirEntry, error) {
		entries, err := os.ReadDir(dir)
		switch filepath.Clean(dir) {
		case proc:
			if err != nil || len(entries) != 1 {
				t.Fatalf("fixture process listing = %v, %v", entries, err)
			}
			return append(entries, entries[0]), nil
		case fds:
			fdReads++
		}
		return entries, err
	})
	if !read || !held["tmp_pack_test"] || fdReads != 1 {
		t.Fatalf("held packs = %v, read = %t, fd listings = %d, want the pack found in one fd listing", held, read, fdReads)
	}
}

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

func foreignPackWriter(t *testing.T, path string) (func(*testing.T), func(), <-chan struct{}) {
	t.Helper()
	const script = `exec 3>>"$1" || exit 2
while read -r next; do
	printf '%1024s' '' >&3 && printf x || exit 2
done
`
	writer := exec.CommandContext(testwait.Context(t), "sh", "-c", script, "_", path)
	writer.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := writer.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close() })
	out, err := writer.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	if err := writer.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = writer.Wait()
		close(done)
	}()
	finish := func() {
		_ = in.Close()
		<-done
	}
	t.Cleanup(finish)
	return func(t *testing.T) {
		t.Helper()
		if _, err := io.WriteString(in, "\n"); err != nil {
			t.Fatal(err)
		}
		var written [1]byte
		if _, err := io.ReadFull(out, written[:]); err != nil {
			t.Fatal(err)
		}
		at := time.Now()
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}, finish, done
}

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
