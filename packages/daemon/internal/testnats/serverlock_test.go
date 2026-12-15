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
// an issue pod have PID namespaces of their own and share one network namespace.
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
		child.Env = append(os.Environ(), lockChildEnv+"="+url, "TMPDIR="+tmpdir)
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
// first user made, can still lock it, and holds out a second open while it does.
func TestALockFileItsOpenerCannotWriteCanBeLocked(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "server.lock")
	if err := os.WriteFile(path, nil, 0o444); err != nil {
		t.Fatal(err)
	}
	if f, err := os.OpenFile(path, os.O_RDWR, 0); !errors.Is(err, fs.ErrPermission) {
		if err == nil {
			_ = f.Close()
		}
		t.Skipf("this process can open a file of mode 0444 for writing (%v), as root or a holder of CAP_DAC_OVERRIDE can, so it cannot stand for a user who cannot", err)
	}
	release, held, err := tryFlock(path)
	if err != nil || held {
		t.Fatalf("lock a file this user cannot write: held %v, %v; want the lock", held, err)
	}
	defer release()
	if _, held, err := tryFlock(path); err != nil || !held {
		t.Fatalf("a second open of the locked file: held %v, %v; want held", held, err)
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
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o644 {
		t.Fatalf("a lock file made under umask 077 has mode %v, want -rw-r--r--", mode)
	}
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
	if err := testwait.Receive(t, "the try of a lock path that is a FIFO", tried); err == nil {
		t.Fatal("a lock path that is a FIFO was locked; want it refused")
	}
}

func TestTwoServersHaveTwoLocks(t *testing.T) {
	t.Parallel()
	one, two := "nats://127.0.0.1:4222", "nats://127.0.0.1:4223"
	if externalLockName(one) == externalLockName(two) {
		t.Fatalf("%s and %s share the lock %s", one, two, externalLockName(one))
	}
}
