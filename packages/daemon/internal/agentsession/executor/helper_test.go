//go:build linux

package executor

import (
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A helper is forked by the generation's reaper, inside the session's own instance, and the key it
// comes back with is the generation's. The pool reuses an entry only while that key is unchanged,
// so the key is what this asserts rather than the fact that a process appeared.
func TestAHelperIsForkedInTheSessionsOwnGeneration(t *testing.T) {
	t.Parallel()
	// No delegated subtree is needed to fork a helper: a generation has a reaper either way, and
	// what this asserts is the fork, its process identity and the generation key. Only ending a
	// helper needs the subtree, which is the case below.
	r := newRig(t)
	ctx := testwait.Context(t)
	r.run("one", `true`)

	key, err := r.e.HelperGeneration(r.sid)
	if err != nil {
		t.Fatalf("the executor holds no generation for a session whose tool just ran: %v", err)
	}
	stdio := helperStdio(t)
	child, err := r.e.LaunchHelper(ctx, Helper{
		Session: r.sid, Epoch: r.epoch, Dir: r.work,
		ID: "tools:list", Argv: []string{"/bin/sh", "-c", "read line; exit 0"}, Stdio: stdio,
	})
	if err != nil {
		t.Fatalf("LaunchHelper: %v", err)
	}
	if child.PID <= 0 || child.StartTicks == 0 {
		t.Fatalf("the helper came back without a process identity: %+v", child)
	}
	if child.Incarnation != key.Incarnation || child.Generation != key.Generation || child.CgroupID != key.CgroupID {
		t.Fatalf("the helper names generation %+v; the session's is %+v", child, key)
	}
	if child.Attempt == uuid.Nil {
		t.Fatal("the helper was launched without a consumed fork right")
	}
}

// A helper asked for on a session this executor runs nothing for is refused, not answered with an
// empty key: a pool must not read silence as permission to reuse what it minted earlier.
func TestAHelperIsRefusedWithoutAnOpenGeneration(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	if _, err := r.e.HelperGeneration(uuid.New()); !errors.Is(err, ErrNoHelperGeneration) {
		t.Fatalf("a session with no generation answered %v; want ErrNoHelperGeneration", err)
	}
	_, err := r.e.LaunchHelper(ctx, Helper{
		Session: uuid.New(), Epoch: 1, Dir: r.work, ID: "tools:list", Argv: []string{"/bin/true"}, Stdio: helperStdio(t),
	})
	if !errors.Is(err, ErrNoHelperGeneration) {
		t.Fatalf("a helper launched outside a generation answered %v; want ErrNoHelperGeneration", err)
	}
}

// After the session's processes are ended, the generation is gone, so every pool entry minted
// under it must be unusable. The check is the key and the refusal, never a signal to the helper's
// pid: after a stop that pid may belong to another process entirely.
func TestAPoolCannotReuseAHelperAfterTheSessionStops(t *testing.T) {
	t.Parallel()
	r := newRigWithCgroup(t, delegatedCgroupRoot(t))
	ctx := testwait.Context(t)
	r.run("one", `true`)
	before, err := r.e.LaunchHelper(ctx, Helper{
		Session: r.sid, Epoch: r.epoch, Dir: r.work,
		ID: "tools:list", Argv: []string{"/bin/sh", "-c", "read line; exit 0"}, Stdio: helperStdio(t),
	})
	if err != nil {
		t.Fatalf("LaunchHelper: %v", err)
	}

	request := r.requestStop(t)
	if _, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request}); err != nil {
		t.Fatalf("EndProcesses: %v", err)
	}
	// The drain ends every leaf of the generation, the helper's among them, and it is ordered
	// before the completion: the stop cannot settle while the helper is still in the instance.
	if err := r.completeStop(t, request); err != nil {
		t.Fatalf("the stop did not complete after the helper's leaf was ended: %v", err)
	}
	after, err := r.e.HelperGeneration(r.sid)
	if err == nil && after.Generation == before.Generation && after.CgroupID == before.CgroupID {
		t.Fatalf("the pool's entry still reads current after the stop: %+v", after)
	}
	if _, err := r.e.LaunchHelper(ctx, Helper{
		Session: r.sid, Epoch: r.epoch, Dir: r.work, ID: "tools:list", Argv: []string{"/bin/true"}, Stdio: helperStdio(t),
	}); err == nil {
		t.Fatal("a helper was launched into a stopped session's generation")
	}
}

// helperStdio is three descriptors a helper can take while the test holds the other ends. Its
// stdin is a pipe whose write end the test keeps open until cleanup, so a helper that reads a line
// is still running when the reaper reads its identity: with /dev/null it read end of file at once,
// and it could exit before the read, which answers no start time for a process that has exited.
func helperStdio(t *testing.T) [3]*os.File {
	t.Helper()
	in, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = hold.Close()
		_ = in.Close()
	})
	files := [3]*os.File{in}
	for i := 1; i < len(files); i++ {
		f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		files[i] = f
	}
	return files
}

// Two helpers of one generation are two launches, and one helper retried is one launch. Before
// Helper.ID the attempt was derived from the generation alone, so the second helper asked for the
// right the first had consumed and was refused as already started — a collision that reads like a
// duplicate launch and is not one.
func TestEachHelperOfAGenerationHasItsOwnForkRight(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	r.run("one", `true`)

	first, err := r.e.LaunchHelper(ctx, Helper{
		Session: r.sid, Epoch: r.epoch, Dir: r.work, ID: "tools:list",
		Argv: []string{"/bin/sh", "-c", "read line; exit 0"}, Stdio: helperStdio(t),
	})
	if err != nil {
		t.Fatalf("the first helper: %v", err)
	}
	second, err := r.e.LaunchHelper(ctx, Helper{
		Session: r.sid, Epoch: r.epoch, Dir: r.work, ID: "mcp:slot-3",
		Argv: []string{"/bin/sh", "-c", "read line; exit 0"}, Stdio: helperStdio(t),
	})
	if err != nil {
		t.Fatalf("a second helper of the same generation: %v", err)
	}
	if first.Attempt == second.Attempt {
		t.Fatalf("two helpers share the attempt %s, so they share one fork right", first.Attempt)
	}
	if first.Generation != second.Generation || first.CgroupID != second.CgroupID {
		t.Fatalf("two helpers of one generation disagree about it: %+v, %+v", first, second)
	}
	if _, err := r.e.LaunchHelper(ctx, Helper{
		Session: r.sid, Epoch: r.epoch, Dir: r.work, Argv: []string{"/bin/true"}, Stdio: helperStdio(t),
	}); err == nil {
		t.Fatal("a helper with no ID was launched, and it would share the generation's right")
	}
}
