package testnats

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

// lockChildEnv names, for TestTheExternalLockChild, the server URL whose lock it tries.
const lockChildEnv = "TESTNATS_LOCK_CHILD_URL"

func TestTheExternalLockChild(t *testing.T) {
	url := os.Getenv(lockChildEnv)
	if url == "" {
		t.Skip(lockChildEnv + " is not set: this test is the child of TestATakenExternalServerIsLockedForABinaryWithAnotherTMPDIR")
	}
	f, err := os.OpenFile(externalLockPath(url), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	switch err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); {
	case err == nil:
		fmt.Println("lock: taken")
	case errors.Is(err, syscall.EWOULDBLOCK):
		fmt.Println("lock: held")
	default:
		t.Fatal(err)
	}
}

// While a test holds the external server, another test binary on the machine, run with a TMPDIR of
// its own, cannot take the server's lock; once the test ends, it can.
func TestATakenExternalServerIsLockedForABinaryWithAnotherTMPDIR(t *testing.T) {
	t.Parallel()
	url := fmt.Sprintf("nats://lock-test.invalid/%d", os.Getpid())
	t.Cleanup(func() { _ = os.Remove(externalLockPath(url)) })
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
			t.Fatalf("a binary with TMPDIR=%s tried the lock while a test held the server: %s, want held", tmpdir, got)
		}
	})
	if got := try(t); got != "taken" {
		t.Fatalf("a binary tried the lock once the test that held the server ended: %s, want taken", got)
	}
}

func TestTwoServersHaveTwoLocks(t *testing.T) {
	t.Parallel()
	one, two := "nats://127.0.0.1:4222", "nats://127.0.0.1:4223"
	if externalLockPath(one) == externalLockPath(two) {
		t.Fatalf("%s and %s share the lock path %s", one, two, externalLockPath(one))
	}
}
