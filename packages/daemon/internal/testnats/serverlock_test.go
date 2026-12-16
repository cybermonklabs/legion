package testnats

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// lockChildEnv names, for TestTheExternalLockChild, the server URL whose lock it tries.
const lockChildEnv = "TESTNATS_LOCK_CHILD_URL"

func TestTheExternalLockChild(t *testing.T) {
	url := os.Getenv(lockChildEnv)
	if url == "" {
		t.Skip(lockChildEnv + " is not set: this test is the child of TestATakenExternalServerIsLockedForABinaryWithAnotherTMPDIR")
	}
	release, held, err := tryLockExternal(externalLockName(url))
	if err != nil {
		t.Fatal(err)
	}
	if held {
		fmt.Println("lock: held")
		return
	}
	release()
	fmt.Println("lock: taken")
}

// While a test holds the external server, another test binary run with a TMPDIR of its own cannot
// take the server's lock; once the test ends, it can. The URL is random, not the PID: the roles of
// a gVisor issue pod have PID namespaces of their own and share one network namespace.
func TestATakenExternalServerIsLockedForABinaryWithAnotherTMPDIR(t *testing.T) {
	t.Parallel()
	url := "nats://lock-test.invalid/" + rand.Text()
	if name := externalLockName(url); !strings.HasPrefix(name, "@") {
		t.Cleanup(func() { _ = os.Remove(name) })
	}
	pool := &serverPool{free: []*server{{url: url}}}
	tmpdir := t.TempDir()
	try := func(t *testing.T) string {
		child := exec.Command(os.Args[0], "-test.run", "^TestTheExternalLockChild$", "-test.count=1")
		child.Env = testexec.SelfEnv(os.Environ(), lockChildEnv+"="+url, "TMPDIR="+tmpdir)
		out, err := child.CombinedOutput()
		if err != nil {
			t.Fatalf("the child failed: %v\n%s", err, out)
		}
		for _, got := range []string{"held", "taken"} {
			if strings.Contains(string(out), "lock: "+got) {
				return got
			}
		}
		t.Fatalf("the child reported no try of the lock:\n%s", out)
		return ""
	}
	t.Run("held", func(t *testing.T) {
		take(t, pool)
		if got := try(t); got != "held" {
			t.Fatalf("a binary with TMPDIR=%s tried the lock %s while a test held the server: %s, want held", tmpdir, externalLockName(url), got)
		}
	})
	if got := try(t); got != "taken" {
		t.Fatalf("a binary tried the lock %s once the test that held the server ended: %s, want taken", externalLockName(url), got)
	}
}

// A user who cannot write the lock file, as another user cannot write one of mode 0644 that the
// first user made, can still lock it, holds out a second open while it does, and leaves the file's
// mode as it was.
func TestALockFileItsOpenerCannotWriteCanBeLocked(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "server.lock")
	if err := os.WriteFile(path, nil, 0o444); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err == nil {
		_ = f.Close()
		t.Skip("this process can open a file of mode 0444 for writing, as root or a holder of CAP_DAC_OVERRIDE can, so it cannot stand for a user who cannot")
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatal(err)
	}
	release, held, err := tryFlock(path)
	if err != nil || held {
		t.Fatalf("lock a file this user cannot write: held %v, %v; want the lock", held, err)
	}
	defer release()
	if _, held, err := tryFlock(path); err != nil || !held {
		t.Fatalf("a second open of the locked file: held %v, %v; want held", held, err)
	}
	requireMode(t, path, 0o444)
}

// A link another user plants at the lock path, to a file of the victim's, neither opens nor
// changes that file: a symbolic link is not followed, and a second hard link is refused.
func TestALinkAtTheLockPathLeavesItsTargetAlone(t *testing.T) {
	for _, c := range []struct {
		name string
		link func(target, path string) error
		want error
	}{
		{"a symbolic link", os.Symlink, syscall.ELOOP},
		{"a hard link", os.Link, errNoPlainLockFile},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			target, path := filepath.Join(dir, "netrc"), filepath.Join(dir, "server.lock")
			if err := os.WriteFile(target, []byte("private\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := c.link(target, path); err != nil {
				t.Fatal(err)
			}
			release, _, err := tryFlock(path)
			if release != nil {
				release()
			}
			if !errors.Is(err, c.want) {
				t.Errorf("the try of a lock path that is %s answered %v, want %v", c.name, err, c.want)
			}
			requireMode(t, target, 0o600)
		})
	}
}

// requireMode fails t unless the file at path has the permission bits mode.
func requireMode(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != mode {
		t.Fatalf("%s has mode %v, want %v", path, got, mode)
	}
}

// A lock file made under a strict umask still gets mode 0644, so another user can open it. Not
// parallel: the umask is the process's.
func TestALockFileMadeUnderAStrictUmaskIsOpenToEveryUser(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	path := filepath.Join(t.TempDir(), "server.lock")
	release, held, err := tryFlock(path)
	if err != nil || held {
		t.Fatalf("lock a new file: held %v, %v; want the lock", held, err)
	}
	release()
	requireMode(t, path, 0o644)
}

// A FIFO at the lock path is refused at once, rather than holding the open until a writer comes.
func TestALockPathThatIsNoRegularFileIsRefused(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "server.lock")
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	tried := make(chan error, 1)
	go func() {
		release, _, err := tryFlock(path)
		if release != nil {
			release()
		}
		tried <- err
	}()
	err := testwait.ReceiveWithin(t, 10*time.Second, "the try of a lock path that is a FIFO", "its open waits for a writer to the FIFO", tried)
	if !errors.Is(err, errNoPlainLockFile) {
		t.Fatalf("the try of a lock path that is a FIFO answered %v, want %v", err, errNoPlainLockFile)
	}
}

func TestTwoServersHaveTwoLocks(t *testing.T) {
	t.Parallel()
	one, two := "nats://127.0.0.1:4222", "nats://127.0.0.1:4223"
	if externalLockName(one) == externalLockName(two) {
		t.Fatalf("%s and %s share the lock %s", one, two, externalLockName(one))
	}
}
