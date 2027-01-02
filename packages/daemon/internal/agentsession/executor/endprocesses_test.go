//go:build linux

package executor

import (
	"errors"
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
