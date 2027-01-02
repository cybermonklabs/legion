//go:build linux

package executor

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A request that does not name a pending stop is refused. Evidence written against the wrong
// request would settle a stop nobody asked for, so the refusal comes before anything is read or
// killed.
func TestEndProcessesRefusesARequestThatIsNotPending(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	if _, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: 9999}); !errors.Is(err, ErrStaleStop) {
		t.Fatalf("EndProcesses for a request that is not pending answered %v; want ErrStaleStop", err)
	}
}

// A refused request writes nothing, also for a session with a call that only its kept proof can
// end. The refusal comes before that proof is settled: the call gets no not_started, its kept
// attempt stays, and its right is left as it was. Both shapes of a stale request are refused: one
// while no stop is pending, and one naming another request while a stop is pending.
func TestEndProcessesWritesNothingForARequestThatIsNotPending(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "kept-under-a-stale-request"
	failNotStartedOnce(t, r, call)
	rights := r.log.LaunchTicketsForTest(t, ctx, r.sid, call)
	unchanged := func(when string) {
		t.Helper()
		if res, n, _ := r.log.result(t, r.sid, call); n != 0 {
			t.Fatalf("%s, the log holds %d results for the call (%+v); want none", when, n, res)
		}
		if kept, ok := r.e.keptAttempt(r.sid, call); !ok || kept.proven() == nil {
			t.Fatalf("%s, the call keeps %+v, %v; want its attempt with the gate proof, still kept", when, kept, ok)
		}
		if now := r.log.LaunchTicketsForTest(t, ctx, r.sid, call); !slices.Equal(now, rights) {
			t.Fatalf("%s, the call's rights are %v; want %v, unchanged", when, now, rights)
		}
	}
	if _, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: 9999}); !errors.Is(err, ErrStaleStop) {
		t.Fatalf("EndProcesses with no stop pending answered %v; want ErrStaleStop", err)
	}
	unchanged("after a request with no stop pending")
	request := r.requestStop(t)
	if _, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request + 1000}); !errors.Is(err, ErrStaleStop) {
		t.Fatalf("EndProcesses for another request than the pending %d answered %v; want ErrStaleStop", request, err)
	}
	unchanged("after a request other than the pending one")
}

// An executor with no delegated cgroup subtree cannot give group evidence. It refuses rather than
// reporting the incarnation as ended: the cgroup it sits in is not this session's to kill, and
// claiming the processes are gone without looking would settle the stop falsely.
func TestEndProcessesRefusesWithoutGroupEvidence(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	r.run("one", `true`)
	if res := r.result("one"); res.Status != "ok" {
		t.Fatalf("the tool did not run: %+v", res)
	}
	request := r.requestStop(t)
	_, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request})
	switch {
	case err == nil:
		t.Fatal("an executor with no delegated cgroup reported evidence it cannot collect")
	case errors.Is(err, command.ErrNoEvidence) && errors.Is(err, ErrSharedCgroup):
	default:
		t.Fatalf("EndProcesses answered %v; want ErrNoEvidence wrapping ErrSharedCgroup", err)
	}
}

// An outcome is never evidence. Whatever EndProcesses answers, a stop settles only on the durable
// evidence appended for each owed incarnation, so an executor that cannot append it must not
// answer an empty list, which would read as "no incarnation owes evidence".
func TestEndProcessesNeverAnswersAnEmptyListForOwedEvidence(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	r.run("one", `true`)
	if res := r.result("one"); res.Status != "ok" {
		t.Fatalf("the tool did not run: %+v", res)
	}
	request := r.requestStop(t)
	outcomes, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request})
	if err == nil && len(outcomes) == 0 {
		t.Fatal("EndProcesses answered an empty list while an incarnation owes evidence")
	}
}
