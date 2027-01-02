//go:build linux

package executor

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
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
// A launch right the executor consumed keeps its incarnation owing until the right is closed, or
// until independent evidence discharges it. The second case refuses the call's handoff in the
// log, so the right stays consumed: the stop is held while the right is open and no evidence is
// written, and it completes once EndProcesses appends the drain's authenticated empty, which
// discharges the right its challenge covered in the transaction that writes it.
//
// The third case is the control for that discharge. A Run is held after the log granted its
// call's right and before it asks the reaper to clone: a consumer paused past its consume. The
// drain's empty discharges the right while it is paused. When it resumes, the reaper, whose
// admission the drain sealed before it read its calls ended, refuses the clone: the tool never
// runs, no process is in the generation's cgroup, and the discharge stands. With the seal checks
// in the reaper's startWithEnv removed, the resumed Run clones and the tool runs, and this fails.
//
// It needs a delegated cgroup v2 subtree, because an executor without one cannot give group
// evidence at all and refuses by design. On a machine that has none this fails rather than
// skips when LEGION_REQUIRE_CGROUP2 is set, so a leg meant to prove shutdown cannot report green
// by not running it. //packages/daemon/internal/agentsession/executor:executor_lost_recovery_test
// runs it in a privileged container with a delegated subtree and PostgreSQL.
func TestAStopCompletesOnTheEvidenceTheExecutorAppends(t *testing.T) {
	t.Parallel()
	root := delegatedCgroupRoot(t)
	t.Run("a_tool_ran_and_its_stop_completes", func(t *testing.T) {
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
	})
	t.Run("a_failed_handoff_holds_the_stop_until_end_processes_closes_it", func(t *testing.T) {
		r := newRigWithCgroup(t, root)
		ctx := testwait.Context(t)
		var refused atomic.Int32
		r.log.setFailClose(func(reason, detail string) error {
			if reason == "handoff" && strings.HasPrefix(detail, "call ") {
				refused.Add(1)
				return errors.New("test: the log does not take this handoff")
			}
			return nil
		})

		r.run("one", `true`)
		testwait.Eventually(t, "the tool of call one to exit", func() bool {
			rec, err := toolwrap.ReadRecord(recordPath(r.dir, r.sid, "one"))
			return err == nil && rec != nil && rec.State == toolwrap.StateExited
		})
		// The follower holds the result while the right is open, trying the handoff again.
		if testwait.Holds(time.Second, testwait.Poll, func() bool {
			_, _, ok := r.log.result(t, r.sid, "one")
			return ok
		}) {
			t.Fatal("the result of call one was sent while its right was still open")
		}
		incarnation, err := uuid.Parse(r.e.incarnation)
		if err != nil {
			t.Fatal(err)
		}
		started, ok := r.log.started(t, r.sid, "one")
		if !ok || started.AttemptID == nil {
			t.Fatalf("the log started call one as %+v, %v; want it under an attempt", started, ok)
		}
		attempt := *started.AttemptID
		// The control: the refusal was asked, and the log still holds the call's right consumed.
		// Without both, the rest of this case would test a right that was never held open.
		if refused.Load() == 0 {
			t.Fatal("the executor never asked the log to hand off call one's right")
		}
		if state := openTicketState(t, r, incarnation, attempt); state != "consumed" {
			t.Fatalf("the log holds call one's right %s as %q; want it consumed after its handoff was refused", attempt, state)
		}
		testwait.Eventually(t, "the follower to try the refused handoff again", func() bool { return refused.Load() >= 2 })

		request := r.requestStop(t)
		// The hold: the right is open and no evidence is written, so the log refuses the stop.
		err = r.completeStop(t, request)
		if err == nil {
			t.Fatal("the stop completed while a launch right of the incarnation was open and no evidence was written")
		}
		if !strings.Contains(err.Error(), "evidence") {
			t.Fatalf("the stop was refused for %v; want a refusal naming the evidence still owed", err)
		}

		// The drain's authenticated empty is the independent evidence that the child is gone. It
		// discharges the consumed right its challenge covered, so the refused handoff no longer
		// holds the stop once that evidence lands.
		outcomes, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request})
		if err != nil {
			t.Fatalf("EndProcesses: %v", err)
		}
		// The follower's settle reads the right closed by the discharge and sends the result.
		if res := r.result("one"); res.Status != event.StatusOK {
			t.Fatalf("the tool's result after the discharge is %+v; want its normal result", res)
		}
		if len(outcomes) != 1 || outcomes[0].Incarnation != incarnation || outcomes[0].Status != command.OutcomeEnded {
			t.Fatalf("EndProcesses answered %+v; want incarnation %s ended on its evidence", outcomes, incarnation)
		}
		if state := openTicketState(t, r, incarnation, attempt); state != "" {
			t.Fatalf("the log still holds call one's right %s as %q after the evidence; want it discharged", attempt, state)
		}
		status, err := r.log.StopStatus(ctx, r.sid)
		if err != nil {
			t.Fatal(err)
		}
		if owed := owedHere(status, r.e.cfg.ID); len(owed) != 0 {
			t.Fatalf("the executor still owes evidence after its right was discharged: %+v", owed)
		}
		if err := r.completeStop(t, request); err != nil {
			t.Fatalf("the stop did not complete once the evidence discharged the right: %v", err)
		}

		// The close the executor kept for the discharged right is dropped by EndProcesses once the
		// log no longer holds the right open, not kept to be tried against a reaper whose
		// generation may be retired by now. The control above saw it kept, and the log still
		// refuses the handoff, so a try would be counted.
		if kept := keptCloses(r); kept != 0 {
			t.Fatalf("the executor still keeps %d closes for a right the evidence discharged", kept)
		}
		before := refused.Load()
		r.e.retryCloses(ctx, r.sid)
		if refused.Load() != before {
			t.Fatal("the executor tried again the close of a right the evidence had discharged")
		}
	})
	t.Run("a_consumer_paused_past_its_consume_cannot_fork_after_the_drain", func(t *testing.T) {
		r := newRigWithCgroup(t, root)
		ctx := testwait.Context(t)
		gen := r.generation()
		if gen == nil || gen.scope != scopeDelegated || gen.launcher == nil || gen.instance == nil {
			t.Fatalf("the session's generation is %+v; this case needs a delegated cgroup and its reaper", gen)
		}
		incarnation, err := uuid.Parse(r.e.incarnation)
		if err != nil {
			t.Fatal(err)
		}
		consumed := make(chan uuid.UUID, 1)
		resume := make(chan struct{})
		var resumeOnce sync.Once
		release := func() { resumeOnce.Do(func() { close(resume) }) }
		t.Cleanup(release)
		r.log.setAfterConsume(func(attempt uuid.UUID) {
			consumed <- attempt
			<-resume
		})
		mark := r.file("ran")
		run := r.command("held", shellArgs{Command: "touch " + mark + "; exec sleep 300"})
		done := make(chan error, 1)
		go func() { done <- r.e.Run(ctx, run) }()
		var attempt uuid.UUID
		select {
		case attempt = <-consumed:
		case <-ctx.Done():
			t.Fatal("the call's right was never consumed")
		}
		r.log.setAfterConsume(nil)
		// The control: the log holds the right consumed, and the reaper holds its claim and has
		// cloned nothing. Without both, this case would test a right nobody was about to use.
		if state := openTicketState(t, r, incarnation, attempt); state != "consumed" {
			t.Fatalf("the log holds the paused call's right %s as %q; want it consumed", attempt, state)
		}
		if at, err := attemptIn(gen.launcher, attempt); err != nil || at.State != reaper.StateClaimed || at.Cloned {
			t.Fatalf("the reaper holds the paused attempt as %+v, %v; want it claimed and never cloned", at, err)
		}

		request := r.requestStop(t)
		if err := r.completeStop(t, request); err == nil {
			t.Fatal("the stop completed while a consumer was paused past its consume and no evidence was written")
		}
		outcomes, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request})
		if err != nil {
			t.Fatalf("EndProcesses: %v", err)
		}
		if len(outcomes) != 1 || outcomes[0].Incarnation != incarnation || outcomes[0].Status != command.OutcomeEnded {
			t.Fatalf("EndProcesses answered %+v; want incarnation %s ended on its evidence", outcomes, incarnation)
		}
		if state := openTicketState(t, r, incarnation, attempt); state != "" {
			t.Fatalf("the log holds the paused call's right %s as %q after the drain; want it discharged", attempt, state)
		}

		// The consumer resumes after the empty reading and asks the reaper to clone.
		release()
		var runErr error
		select {
		case runErr = <-done:
		case <-ctx.Done():
			t.Fatal("the resumed Run never returned")
		}
		if !errors.Is(runErr, command.ErrNotStarted) {
			t.Fatalf("the resumed Run answered %v; want ErrNotStarted, its clone refused by the sealed reaper", runErr)
		}
		if at, err := attemptIn(gen.launcher, attempt); err != nil || at.Cloned || at.State == reaper.StateStarted || at.State == reaper.StateFailed {
			t.Fatalf("the reaper holds the resumed attempt as %+v, %v; want it never cloned", at, err)
		}
		if testwait.Holds(time.Second, testwait.Poll, func() bool { return fileExists(mark) }) {
			t.Fatal("the consumer paused past its consume forked its tool after the drain")
		}
		if empty, err := gen.instance.Empty(); err != nil || !empty {
			t.Fatalf("the generation's cgroup reads empty=%v (%v) after the refused clone; want no process in it", empty, err)
		}
		if state := openTicketState(t, r, incarnation, attempt); state != "" {
			t.Fatalf("the log holds the right %s as %q after the refused clone; want the discharge to stand", attempt, state)
		}
		status, err := r.log.StopStatus(ctx, r.sid)
		if err != nil {
			t.Fatal(err)
		}
		if owed := owedHere(status, r.e.cfg.ID); len(owed) != 0 {
			t.Fatalf("the executor owes evidence after the refused clone: %+v", owed)
		}
		if err := r.completeStop(t, request); err != nil {
			t.Fatalf("the stop did not complete after the refused clone: %v", err)
		}
	})
}

// keptCloses counts the closes the executor keeps for the rig's session.
func keptCloses(r *rig) int {
	r.e.closes.mu.Lock()
	defer r.e.closes.mu.Unlock()
	return len(r.e.closes.pending[r.sid])
}

// openTicketState is the state the log holds for one launch right of an incarnation, read from
// the rights it still holds open, or "" when that right is not open.
func openTicketState(t *testing.T, r *rig, incarnation, attempt uuid.UUID) string {
	t.Helper()
	open, err := r.log.OpenLaunchTickets(testwait.Context(t), r.sid, r.e.cfg.ID, incarnation)
	if err != nil {
		t.Fatal(err)
	}
	for _, ticket := range open {
		if ticket.AttemptID == attempt {
			return ticket.State
		}
	}
	return ""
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
