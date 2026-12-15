package testnats

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
// take the server's lock; once the test ends, it can.
func TestATakenExternalServerIsLockedForABinaryWithAnotherTMPDIR(t *testing.T) {
	t.Parallel()
	url := fmt.Sprintf("nats://lock-test.invalid/%d", os.Getpid())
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
	if os.Geteuid() == 0 {
		t.Skip("root writes every file, so it cannot be a user who cannot write the lock file")
	}
	path := filepath.Join(t.TempDir(), "server.lock")
	if err := os.WriteFile(path, nil, 0o444); err != nil {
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
}

func TestTwoServersHaveTwoLocks(t *testing.T) {
	t.Parallel()
	one, two := "nats://127.0.0.1:4222", "nats://127.0.0.1:4223"
	if externalLockName(one) == externalLockName(two) {
		t.Fatalf("%s and %s share the lock %s", one, two, externalLockName(one))
	}
}
