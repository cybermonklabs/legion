//go:build linux

package executor

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The positive shutdown, end to end against the real log: a tool runs, a stop is requested, the
// executor ends the session's processes and appends the evidence, the aggregate settles, and the
// stop completes.
//
// Every step is the real one. The stop is a real request written by the session's owner, not a
// sequence number the test chose; the evidence is what EndProcesses appends after taking the
// log's drain challenge and reading the cgroup under it; and the completion is the log's own,
// which refuses while any incarnation still owes evidence.
//
// It needs a delegated cgroup v2 subtree, because an executor without one cannot give group
// evidence at all and refuses by design. On a machine that has none this fails rather than
// skips when LEGION_REQUIRE_CGROUP2 is set, so a leg meant to prove shutdown cannot report green
// by not running it.
func TestAStopCompletesOnTheEvidenceTheExecutorAppends(t *testing.T) {
	t.Parallel()
	root := delegatedCgroupRoot(t)
	r := newRigWithCgroup(t, root)
	ctx := testwait.Context(t)

	r.run("one", `true`)
	if res := r.result("one"); res.Status != event.StatusOK {
		t.Fatalf("the tool did not run: %+v", res)
	}
	gen := r.e.sessionState(r.sid).gen
	if gen == nil || gen.scope != scopeDelegated {
		t.Fatalf("the session's generation is %+v; this case needs a delegated cgroup", gen)
	}

	request := r.requestStop(t)
	outcomes, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request})
	if err != nil {
		t.Fatalf("EndProcesses: %v", err)
	}
	if len(outcomes) == 0 {
		t.Fatal("EndProcesses answered no outcome for an incarnation that owed evidence")
	}
	for _, outcome := range outcomes {
		if outcome.Status != command.OutcomeEnded {
			t.Fatalf("incarnation %s ended as %q; want %q", outcome.Incarnation, outcome.Status, command.OutcomeEnded)
		}
	}

	// The outcomes are a progress report. What settles the stop is the durable evidence, so the
	// test asks the log rather than believing the answer it was just given.
	status, err := r.log.StopStatus(ctx, r.sid)
	if err != nil {
		t.Fatal(err)
	}
	if owed := owedHere(status, r.e.cfg.ID); len(owed) != 0 {
		t.Fatalf("the executor still owes evidence after reporting ended: %+v", owed)
	}

	// And the completion is the log's: it refuses one while anything still owes evidence, so a
	// stop that completes here completed on the evidence above.
	if err := r.completeStop(t, request); err != nil {
		t.Fatalf("the stop did not complete on the evidence the executor appended: %v", err)
	}
}

// A stop whose evidence the executor cannot collect must not complete. This is the control for
// the case above: without it a green completion could mean the log never required anything.
func TestAStopDoesNotCompleteWithoutTheEvidence(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	r.run("one", `true`)
	if res := r.result("one"); res.Status != event.StatusOK {
		t.Fatalf("the tool did not run: %+v", res)
	}
	request := r.requestStop(t)

	// This executor has no delegated subtree, so it refuses rather than reporting ended.
	if _, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request}); !errors.Is(err, command.ErrNoEvidence) {
		t.Fatalf("EndProcesses answered %v; want ErrNoEvidence", err)
	}
	err := r.completeStop(t, request)
	if err == nil {
		t.Fatal("the stop completed with no evidence appended")
	}
	if !strings.Contains(err.Error(), "evidence") {
		t.Fatalf("the stop was refused for %v; want a refusal naming the missing evidence", err)
	}
}
