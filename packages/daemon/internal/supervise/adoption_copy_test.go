package supervise

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// issueCopy is the issue's own working copy, which the first task of its plan works in, and
// taskBCopy the working copy of its task b, beside it (claim.TaskBranch), by their branches.
const (
	issueCopy = "legion/LEGION-209"
	taskBCopy = "legion/LEGION-209.b"
)

// copyRig is two claims of one issue, each a machine of its own: the implementer, which takes the
// phase task of task a in the issue's own working copy, and the tester, whose phase task adopts
// the working copy its branch names. The tester's machine reads the implementer's published view
// as the daemon reads each machine of the issue (internal/daemon's claimInTurn and
// claimBackgroundWork), through the same allocation-free snapshot reads (Machine.AdoptionHold,
// Machine.AdoptionClaim). running is the report of background work the implementer's session
// sent; each copy decision and each adoption and prompt is a real machine's.
type copyRig struct {
	t           *testing.T
	implementer *harness
	tester      *harness
	running     bool
}

func newCopyRig(t *testing.T) *copyRig {
	t.Helper()
	r := &copyRig{t: t, implementer: adoptingHarness(t), tester: newHarnessOf(t, testerClaim())}
	r.tester.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
		return runtime.GitIdentity{Name: "legion-tester[bot]", Email: "7+legion-tester[bot]@users.noreply.github.com"}, nil
	}
	r.tester.deps.IssueInTurn = func(adoption AdoptionCopy) (claim.Token, bool) {
		token, in := r.implementer.m.AdoptionHold(adoption)
		return token, in != NotInCopy
	}
	r.tester.deps.IssueBackgroundWork = r.background
	r.tester.restart()
	r.tester.reach(StateReady)
	return r
}

func (r *copyRig) background(_ context.Context, adoption AdoptionCopy) (AdoptionBackgroundHold, error) {
	c, in := r.implementer.m.AdoptionClaim(adoption)
	if !r.running || in == NotInCopy {
		return AdoptionBackgroundHold{}, nil
	}
	return AdoptionBackgroundHold{Holder: c.Token, HolderGeneration: c.Generation, Kinds: []string{"async-job"}}, nil
}

// takeTask has the implementer's agent take a phase task in branch's copy, adopting that copy
// and acknowledging its prompt. Empty branch means the issue's own working copy.
func (r *copyRig) takeTask(branch string) {
	r.t.Helper()
	d := Delivery{Phase: phase.Implementing, Branch: branch}
	r.implementer.must(RequestDeliver{Claim: testToken, Task: "implement the task", Phase: d.Phase, Generation: 5, Branch: branch})
	if adoptions := r.implementer.wantCalls("AdoptWorkingCopy", 1); adoptions[0].Branch != branch {
		r.t.Fatalf("the implementer adopted %q, want %q", adoptions[0].Branch, branch)
	}
	r.implementer.wantAgentCopy(d.BranchOf(testerClaim().Issue), "once the implementer's agent took its phase task's prompt")
}

// deliverTesterTask hands the tester the phase task of the task whose working copy is branch ("" for
// the issue's own).
func (r *copyRig) deliverTesterTask(branch string) {
	r.t.Helper()
	r.tester.must(RequestDeliver{Claim: testerToken, Task: "test the task", Phase: phase.Testing, Generation: 5, Branch: branch})
}

func (r *copyRig) wantTesterHeld(why string) {
	r.t.Helper()
	r.tester.wantPrompts(0)
	r.tester.wantCalls("AdoptWorkingCopy", 0)
	if p := r.tester.pending(); p.Prompted {
		r.t.Fatalf("the tester's task %+v was put to its agent while %s, want it held", p, why)
	}
}

func (r *copyRig) wantTesterSent(branch, when string) {
	r.t.Helper()
	if sent := r.tester.wantPrompts(1)[0]; sent.Message != "test the task" {
		r.t.Fatalf("the tester was sent %+v %s, want its task", sent, when)
	}
	if adoptions := r.tester.wantCalls("AdoptWorkingCopy", 1); adoptions[0].Branch != branch {
		r.t.Fatalf("the tester adopted %q %s, want %q", adoptions[0].Branch, when, branch)
	}
}

// wantAgentCopy is the working copy h's machine publishes its agent works in (ClaimView.AgentCopy).
func (h *harness) wantAgentCopy(want, when string) {
	h.t.Helper()
	h.settle(h.m)
	if got := h.m.View().AgentCopy; got != want {
		h.t.Fatalf("the agent works in %q %s, want %q", got, when, want)
	}
}

// wantWorkedCopies is the copies h's machine publishes its agent's jobs may run in
// (ClaimView.WorkedCopies).
func (h *harness) wantWorkedCopies(want []string, when string) {
	h.t.Helper()
	h.settle(h.m)
	if got := h.m.View().WorkedCopies; !slices.Equal(got, want) {
		h.t.Fatalf("the copies the claim's jobs may run in are %v %s, want %v", got, when, want)
	}
}

// The tasks of a plan of several each work a working copy of their own, so a phase task of task b
// adopts its copy and goes while the implementer of task a is in a turn, or has the prompt of task
// a's task on its way, in the issue's own copy: the adoption of one copy does nothing to the
// other. A phase task of the copy that turn or send is in waits, as every phase task of an issue
// of one task does, and goes at that turn's end. The copy is the task's branch, and the issue's
// own branch named is the copy no branch names (Delivery.BranchOf).
func TestAPhaseTaskOfAnotherWorkingCopyGoesWhileAClaimOfItsIssueWorks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		branch string
		held   bool
	}{
		{name: "task b's own working copy", branch: taskBCopy},
		{name: "the issue's own working copy", held: true},
		{name: "the issue's own working copy, by its branch", branch: issueCopy, held: true},
	} {
		t.Run("in a turn, "+tc.name, func(t *testing.T) {
			r := newCopyRig(t)
			r.takeTask("")
			r.implementer.must(StreamTurnStart{Claim: testToken})
			r.implementer.wantState(StateWorking)

			r.deliverTesterTask(tc.branch)
			if !tc.held {
				r.wantTesterSent(tc.branch, "while task a's turn ran in another working copy")
				return
			}
			r.wantTesterHeld("task a's turn ran in its working copy")
			if lines := r.tester.logs.lines("phase task waits rather than adopt the working copy they share",
				"inTurn="+string(testToken), "branch="+issueCopy); len(lines) != 1 {
				t.Fatalf("turn hold lines = %v, want one naming the implementer and the copy", lines)
			}

			r.implementer.must(StreamTurnEnd{Claim: testToken})
			r.tester.must(IssueTurnEnded{Claim: testerToken})
			r.wantTesterSent(tc.branch, "once task a's turn ended")
		})
		t.Run("with a send in flight, "+tc.name, func(t *testing.T) {
			r := newCopyRig(t)
			gated := newGatedConn()
			r.implementer.conns.Register(testToken, gated)
			if err := r.implementer.m.Handle(r.implementer.ctx, RequestDeliver{Claim: testToken, Task: "implement task a",
				Phase: phase.Implementing, Generation: 5}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the implementer's send of task a", gated.entered)
			if v := r.implementer.m.View(); !sendInFlight(r.implementer.m) || !v.holds(issueCopy) {
				t.Fatalf("the implementer's send in flight = %v and its lease holds %q = %v, want task a's send in flight and %q held",
					sendInFlight(r.implementer.m), issueCopy, v.holds(issueCopy), issueCopy)
			}

			r.deliverTesterTask(tc.branch)
			if !tc.held {
				r.wantTesterSent(tc.branch, "while task a's send was in flight to another working copy")
			} else {
				r.wantTesterHeld("task a's send was in flight to its working copy")
			}
			gated.release <- struct{}{}
			r.implementer.settle(r.implementer.m)
		})
	}
}

// Background work goes on in the working copy of the task whose turn started it after that task
// retires: the agent's copy is that of the last phase task whose prompt it took
// (ClaimView.AgentCopy), which the retirement keeps. So the implementer's job, reported running
// after task a's turn ended and its task retired, holds the tester's phase task of the issue's own
// copy until the session reports that nothing runs, and holds no phase task of task b's copy. An
// agent of a process this daemon launched that has taken no phase task is in the issue's own copy,
// where the process started (ClaimView.JobCopies): its job holds that copy and not task b's.
func TestAPhaseTaskWaitsOnlyForBackgroundWorkThatMayRunInItsWorkingCopy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		branch  string
		took    bool
		held    bool
		agentIn string
	}{
		{name: "task b's copy, beside a job of task a's", branch: taskBCopy, took: true, agentIn: issueCopy},
		{name: "task a's copy, under a job of task a's", took: true, held: true, agentIn: issueCopy},
		{name: "the issue's copy, beside a retired task b's job", took: true, agentIn: taskBCopy},
		{name: "task b's copy, under a retired task b's job", branch: taskBCopy, took: true, held: true, agentIn: taskBCopy},
		{name: "the issue's copy, under a job of an agent that has taken no phase task", held: true},
		{name: "task b's copy, beside a job of an agent that has taken no phase task", branch: taskBCopy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCopyRig(t)
			if tc.took {
				r.takeTask(tc.agentIn)
				r.implementer.must(StreamTurnStart{Claim: testToken})
				r.implementer.must(StreamTurnEnd{Claim: testToken})
				if p := r.implementer.claim().Pending; p != nil {
					t.Fatalf("the implementer holds %+v after its task's turn and result, want it retired", p)
				}
			}
			r.implementer.wantAgentCopy(tc.agentIn, "with the job reported running")
			r.running = true

			r.deliverTesterTask(tc.branch)
			if !tc.held {
				r.wantTesterSent(tc.branch, "beside a job in another working copy")
				return
			}
			r.wantTesterHeld("a job that may run in its working copy was reported running")
			if lines := r.tester.logs.lines("holds on background activity", "background="+string(testToken)); len(lines) != 1 {
				t.Fatalf("background hold lines = %v, want one naming the implementer", lines)
			}

			r.running = false
			r.tester.observe(runtime.Alive)
			r.wantTesterSent(tc.branch, "once the job's session reported nothing running")
		})
	}
}

// The working copy a claim's agent works in is that of the last phase task whose prompt it took:
// the prompt's acknowledgement says so, and the task's retirement keeps it, since what the turn
// started goes on there. A send of a phase task in another copy leaves the copy unknown until its
// prompt is taken, since a send that fails leaves the agent where it was, and so does a prompt the
// agent acknowledged and then answered busy. A daemon start reads the copy off an acknowledged
// task the claim holds, and the let-go of the claim's process forgets it. The copies its jobs may
// run in are each copy it took (ClaimView.WorkedCopies), which neither a lost prompt nor a busy
// answer forgets.
func TestTheWorkingCopyAClaimsAgentWorksInIsThatOfThePhaseTaskItLastTook(t *testing.T) {
	h := adoptingHarness(t)
	h.wantAgentCopy("", "before any phase task")
	h.wantWorkedCopies(nil, "before any phase task")

	h.must(RequestDeliver{Claim: testToken, Task: "implement task b", Phase: phase.Implementing, Generation: 5, Branch: taskBCopy})
	h.wantAgentCopy(taskBCopy, "once the agent took task b's prompt")
	h.wantWorkedCopies([]string{taskBCopy}, "once the agent took task b's prompt")
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending %+v after task b's turn and result, want it retired", p)
	}
	h.wantAgentCopy(taskBCopy, "after task b retired")

	h.conn.FailPrompt(errBoom)
	h.must(RequestDeliver{Claim: testToken, Task: "implement task a", Phase: phase.Implementing, Generation: 5})
	h.wantAgentCopy("", "while the transport lost task a's prompt")
	h.wantWorkedCopies([]string{taskBCopy}, "while the transport lost task a's prompt")
	h.conn.FailPrompt(nil)
	h.observe(runtime.Alive)
	h.wantAgentCopy(issueCopy, "once the agent took task a's prompt")
	h.wantWorkedCopies([]string{taskBCopy, issueCopy}, "once the agent took task a's prompt")

	prompts := h.prompts()
	sent := prompts[len(prompts)-1].DeliveryID
	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: sent, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
	h.wantState(StateWorking)
	h.wantAgentCopy("", "while the agent's busy answer kept it in a turn of its own")
	h.wantWorkedCopies([]string{taskBCopy, issueCopy}, "while the agent's busy answer kept it in a turn of its own")
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.wantAgentCopy(issueCopy, "once the agent took task a's prompt after its own turn")
	h.wantWorkedCopies([]string{taskBCopy, issueCopy}, "once the agent took task a's prompt again")

	h.restart()
	h.wantAgentCopy(issueCopy, "after a daemon start, read off the acknowledged task")
	h.wantWorkedCopies([]string{issueCopy}, "after a daemon start, read off the acknowledged task alone")

	h.dies()
	h.wantAgentCopy("", "once the claim's process was let go")
	h.wantWorkedCopies(nil, "once the claim's process was let go")
}

// The copies a claim's jobs may run in (ClaimView.WorkedCopies) are every copy whose phase task's
// prompt the agent took in the process it runs: a job stays in the copy its turn started it in
// after the agent moves on. A refused claim write rebuilds the machine over the row while the same
// process and its jobs run on, so it keeps them, and adds the copy of an acknowledged task the row
// holds. A daemon start knows only that copy, and the let-go of the claim's process forgets them
// all, since its jobs end with it. The fault: the rebuild after a refused write started the list
// again from the row's task alone, so a copy the agent had left no longer held another claim's
// adoption while the agent's job still wrote there.
func TestTheCopiesAClaimsJobsMayRunInOutliveARefusedWriteAndEndWithItsProcess(t *testing.T) {
	h := newHarness(t)
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
		return runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}, nil
	}
	s := &refusingStore{memStore: h.store, err: checkRefusal(), now: h.clock.Now}
	h.deps.Store, h.deps.PauseStopped = s, s.PauseStopped
	h.restart()
	h.reach(StateReady)
	h.wantWorkedCopies(nil, "before any phase task")

	h.must(RequestDeliver{Claim: testToken, Task: "implement task b", Phase: phase.Implementing, Generation: 5, Branch: taskBCopy})
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending %+v after task b's turn and result, want it retired", p)
	}
	h.must(RequestDeliver{Claim: testToken, Task: "implement task a", Phase: phase.Implementing, Generation: 5})
	h.wantAgentCopy(issueCopy, "once the agent took task a's prompt")
	h.wantWorkedCopies([]string{taskBCopy, issueCopy}, "once the agent took task a's prompt after task b's")

	s.refuseWhere(refuseMethod("PutClaimAndDelivery"))
	if err := h.handle(StreamTurnStart{Claim: testToken}); !errors.Is(err, s.err) {
		t.Fatalf("the turn start of task a returned %v, want the store's refusal", err)
	}
	s.refuseWhere(nil)
	h.wantAgentCopy(issueCopy, "after the refused write, read off the acknowledged task")
	h.wantWorkedCopies([]string{taskBCopy, issueCopy}, "after a refused write rebuilt the machine over the same process")

	h.restart()
	h.wantWorkedCopies([]string{issueCopy}, "after a daemon start, read off the acknowledged task alone")

	h.dies()
	h.wantWorkedCopies(nil, "once the claim's process was let go")
}

// A successful adoption followed by a lost prompt leaves the agent's location ambiguous.
// A rebuild must not infer that location from the new task, or from a turn that tentatively
// confirmed it before the send answered. Retiring the last taken task also leaves no durable
// copy fact: an idle rebuilt claim holds nothing, but its jobs must hold every possible copy.
func TestAnUnknownWorkingCopyAfterARebuildBroadensOnlyExistingWorkHolds(t *testing.T) {
	t.Run("a lost cross-copy prompt", func(t *testing.T) {
		h := adoptingHarness(t)
		h.must(RequestDeliver{Claim: testToken, Task: "task a", Phase: phase.Implementing})
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamTurnEnd{Claim: testToken})
		h.conn.FailPrompt(errBoom)
		h.must(RequestDeliver{Claim: testToken, Task: "task b", Phase: phase.Implementing, Branch: taskBCopy})
		h.wantCalls("AdoptWorkingCopy", 2) // Adoption succeeded; only Prompt failed.
		h.wantAgentCopy("", "after the cross-copy prompt was lost")
		h.restart()
		h.wantAgentCopy("", "after rebuilding the lost cross-copy prompt")
	})
	t.Run("a confirmation with no acknowledgement", func(t *testing.T) {
		h := adoptingHarness(t)
		c := h.claim()
		c.State = StateWorking
		c.Pending = &Delivery{ID: "possibly-foreign-turn", Phase: phase.Implementing, Branch: taskBCopy,
			ConfirmedAt: h.clock.Now()}
		h.start(c)
		h.wantAgentCopy("", "with a turn confirmed before the send's acknowledgement")
	})
	t.Run("no work in an unknown copy", func(t *testing.T) {
		r := newCopyRig(t)
		r.implementer.restart()
		r.implementer.wantAgentCopy("", "after rebuilding an idle claim")
		r.deliverTesterTask(taskBCopy)
		r.wantTesterSent(taskBCopy, "beside an idle claim whose copy is unknown")
	})
	t.Run("a retired task", func(t *testing.T) {
		r := newCopyRig(t)
		r.takeTask("")
		r.implementer.must(StreamTurnStart{Claim: testToken})
		r.implementer.must(StreamTurnEnd{Claim: testToken})
		r.implementer.restart()
		r.implementer.wantAgentCopy("", "after rebuilding a claim whose task retired")
		adoption := AdoptionCopy{Issue: testerClaim().Issue, Branch: taskBCopy, Claim: testerToken}
		if token, in := r.implementer.m.AdoptionHold(adoption); in != NotInCopy {
			t.Fatalf("idle rebuilt claim %s held adoption with no turn or send", token)
		}
		r.running = true
		r.deliverTesterTask(taskBCopy)
		r.wantTesterHeld("a rebuilt claim's job may use any copy")
		r.running = false
		r.tester.observe(runtime.Alive)
		r.wantTesterSent(taskBCopy, "once that job ended")
	})
}

// A worker's own active turn still holds adoption even when its new task names another copy.
func TestAReceivingAgentsTurnHoldsAPhaseTaskOfAnotherCopy(t *testing.T) {
	h := adoptingHarness(t)
	h.must(RequestDeliver{Claim: testToken, Task: "task a", Phase: phase.Implementing})
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	h.conn.SetStreaming(true)
	h.must(RequestDeliver{Claim: testToken, Task: "task b", Phase: phase.Implementing, Branch: taskBCopy})
	h.wantState(StateWorking)
	h.wantPrompts(1)
	h.wantCalls("AdoptWorkingCopy", 1)
	h.wantAgentCopy(issueCopy, "while the agent's own turn still runs")
	h.conn.SetStreaming(false)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.wantPrompts(2)
	h.wantCalls("AdoptWorkingCopy", 2)
	h.wantAgentCopy(taskBCopy, "once its own turn ended and it took task b")
}

type adoptionStateConn struct {
	runtime.Conn
	beforeState func()
}

func (c adoptionStateConn) GetState(ctx context.Context) (runtime.ConnState, error) {
	c.beforeState()
	return c.Conn.GetState(ctx)
}

// The final in-memory check closes the slow get_state window as well as the report-scan
// window: a turn that starts during that request must hold the same copy, not a different one.
func TestAPhaseTaskRechecksItsWorkingCopyAfterAskingItsAgent(t *testing.T) {
	for _, branch := range []string{"", taskBCopy} {
		t.Run("branch="+branch, func(t *testing.T) {
			r := newCopyRig(t)
			r.takeTask("")
			r.tester.conns.Register(testerToken, adoptionStateConn{Conn: r.tester.conn, beforeState: func() {
				r.implementer.must(StreamTurnStart{Claim: testToken})
			}})
			r.deliverTesterTask(branch)
			if branch == "" {
				r.wantTesterHeld("task a's turn started during get_state")
			} else {
				r.wantTesterSent(branch, "beside task a's turn that started during get_state")
			}
		})
	}
}

func TestAnIdleTesterKeepsItsBusyRefusedTaskThroughCompactionWhileAnotherClaimHoldsAdoption(t *testing.T) {
	t.Parallel()
	r := newCopyRig(t)
	h := r.tester
	checks := 0
	inTurn := h.deps.IssueInTurn
	h.deps.IssueInTurn = func(copy AdoptionCopy) (claim.Token, bool) {
		checks++
		return inTurn(copy)
	}
	h.restart()
	g := newGatedConn()
	g.FailPrompt(busyRefusal())
	h.conns.Register(h.token, g)
	const task = "outbox:42"
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, ID: task, Task: "test the branch", Phase: phase.Testing, Generation: 7, Entry: 4}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the send", g.entered)
	g.SetStreaming(true)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
		t.Fatal(err)
	}
	g.release <- struct{}{}
	h.m.Wait()
	h.wantState(StateWorking)
	if p := h.pending(); p.ID != task || p.SendFailures != 1 || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after refusal = %+v, want the original task unread with one refusal", p)
	}

	g.SetStreaming(false)
	g.FailPrompt(nil)
	r.implementer.must(StreamTurnStart{Claim: testToken})
	before := checks
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	if checks <= before {
		t.Fatal("the explicit end did not try adoption")
	}
	before = checks
	h.observe(runtime.Alive)
	if checks <= before {
		t.Fatal("the idle sweep did not try adoption")
	}
	before = checks
	if err := h.m.Compact(h.ctx, testCompactInstructions); err != nil {
		t.Fatal(err)
	}
	h.m.Wait()
	h.wantState(StateIdle)
	if checks <= before || len(g.Compactions()) != 1 || len(g.Prompts()) != 1 {
		t.Fatalf("compacted %d times, inspected adoption %d times, sent %d prompts; want a compact, a recheck and no resend while held", len(g.Compactions()), checks-before, len(g.Prompts()))
	}

	// Copy-release wakes rate-limit a recently refused send so two claims cannot
	// wake each other's next failure. The other claim still holds the copy when
	// that interval ends in this fixture, as it did throughout the compaction.
	h.advance(h.deps.Timeouts.Probe)
	before = checks
	h.must(IssueTurnEnded{Claim: h.token})
	if checks <= before || len(g.Prompts()) != 1 {
		t.Fatalf("the task did not remain held after the refusal interval: checks=%d, prompts=%+v",
			checks-before, g.Prompts())
	}
	r.implementer.must(StreamTurnEnd{Claim: testToken})
	if v := r.implementer.m.View(); v.holds(issueCopy) {
		t.Fatalf("the implementer's turn ended but its lease still holds the copy: %+v", v.CopyLease)
	}
	g.release <- struct{}{}
	h.must(IssueTurnEnded{Claim: h.token})
	if sent := g.Prompts(); len(sent) != 2 || sent[1].DeliveryID != task {
		t.Fatalf("prompts after the holder ended = %+v, want one retry under %s", sent, task)
	}
}
