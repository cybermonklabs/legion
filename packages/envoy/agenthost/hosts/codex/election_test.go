package codex

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const electHelperVar = "CODEX_ELECTION_HELPER_LOCK"

func TestMain(m *testing.M) {
	if lock := os.Getenv(electHelperVar); lock != "" {
		os.Exit(electionHelper(lock))
	}
	if os.Getenv(fakeCodexVar) == "1" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func electionHelper(lock string) int {
	lease, err := Elect(context.Background(), lock)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 3
	}
	fmt.Println("owner")
	_, _ = io.Copy(io.Discard, os.Stdin)
	_ = lease.Release()
	return 0
}

type elector struct {
	cmd   *exec.Cmd
	owner chan struct{}
	stdin io.WriteCloser
}

func startElector(t *testing.T, lock string) *elector {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), electHelperVar+"="+lock)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	e := &elector{cmd: cmd, owner: make(chan struct{}), stdin: stdin}
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if scanner.Text() == "owner" {
				close(e.owner)
			}
		}
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return e
}

func (e *elector) isOwnerWithin(d time.Duration) bool {
	select {
	case <-e.owner:
		return true
	case <-time.After(d):
		return false
	}
}

func TestElectionHandsOwnershipToTheNextServerWhenTheOwnerDies(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "codex-servers", "4242-98765.lock")
	first := startElector(t, lock)
	if !first.isOwnerWithin(5 * time.Second) {
		t.Fatal("the first server of the incarnation did not become its owner")
	}
	second := startElector(t, lock)
	if second.isOwnerWithin(500 * time.Millisecond) {
		t.Fatal("a second server became owner while the first owner still lived")
	}
	if err := first.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	killed := time.Now()
	if !second.isOwnerWithin(2 * time.Second) {
		t.Fatal("the waiting server did not take over within 2s of the owner's death")
	}
	t.Logf("takeover %s after the owner was killed", time.Since(killed).Round(time.Millisecond))
	third := startElector(t, lock)
	if third.isOwnerWithin(500 * time.Millisecond) {
		t.Fatal("a third server became owner while the successor lived")
	}
}

func TestElectionWaitEndsWithTheContext(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "owner.lock")
	held, err := Elect(t.Context(), lock)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	started := time.Now()
	lease, err := Elect(ctx, lock)
	if lease != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Elect behind a held lock = %v, %v; want no lease and the context's deadline", lease, err)
	}
	if waited := time.Since(started); waited > 2*time.Second {
		t.Fatalf("Elect returned %s after its context ended", waited)
	}
}

func TestReleasedOwnershipPassesOnInTheSameProcess(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "owner.lock")
	first, err := Elect(t.Context(), lock)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		next, err := Elect(t.Context(), lock)
		if err == nil {
			err = next.Release()
		}
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("a second lease was granted while the first was held: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the waiting election did not take the released lock")
	}
}

func TestAbandonedWaitNeverKeepsTheLock(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "owner.lock")
	for round := range 20 {
		held, err := Elect(t.Context(), lock)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			if lease, err := Elect(ctx, lock); lease != nil || err == nil {
				t.Errorf("round %d: a cancelled wait returned a lease", round)
			}
		}()
		time.Sleep(20 * time.Millisecond)
		cancel()
		<-done
		if err := held.Release(); err != nil {
			t.Fatal(err)
		}
		next, err := electWithin(t, lock, 2*time.Second)
		if err != nil {
			t.Fatalf("round %d: after a cancelled wait and the owner's release, no server could take the lock: %v", round, err)
		}
		if err := next.Release(); err != nil {
			t.Fatal(err)
		}
	}
}

func electWithin(t *testing.T, lock string, d time.Duration) (*Lease, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	return Elect(ctx, lock)
}

func TestOwnerLockIsStablePerIncarnation(t *testing.T) {
	base := "/data/codex-envoy"
	for _, row := range []struct {
		name string
		in   Incarnation
		want string
	}{
		{"kernel start ticks", Incarnation{PID: 4242, Started: "98765"}, "/data/codex-envoy/codex-servers/4242-98765.lock"},
		{"ps start text", Incarnation{PID: 7, Started: "ps:Sat Jan  2 14:00:00 2027"}, "/data/codex-envoy/codex-servers/7-x" + fmt.Sprintf("%x", "ps:Sat Jan  2 14:00:00 2027") + ".lock"},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := LockPath(base, row.in)
			if err != nil || got != row.want {
				t.Fatalf("LockPath = %q, %v; want %q", got, err, row.want)
			}
		})
	}
	if a, _ := LockPath(base, Incarnation{PID: 4242, Started: "1"}); a == mustLock(t, base, Incarnation{PID: 4242, Started: "2"}) {
		t.Fatal("a reused pid with another start shares the old incarnation's lock")
	}
	for _, bad := range []Incarnation{{PID: 0, Started: "1"}, {PID: 4242, Started: ""}} {
		if got, err := LockPath(base, bad); err == nil {
			t.Fatalf("LockPath(%+v) = %q with no error", bad, got)
		}
	}
	if got, err := LockPath("relative", Incarnation{PID: 1, Started: "1"}); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("LockPath with a relative base = %q, %v", got, err)
	}
}

func mustLock(t *testing.T, base string, in Incarnation) string {
	t.Helper()
	path, err := LockPath(base, in)
	if err != nil {
		t.Fatal(err)
	}
	return path
}
