package daemon

import (
	"cmp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
)

// liveWaitRig is a task whose agent declared a wait and still runs. Its launcher says the agent's turns and their ends.
type liveWaitRig struct {
	*deadWaitRig
	runs *taskwayRuns
	said uint64
}

func newLiveWaitRig(t *testing.T) *liveWaitRig {
	t.Helper()
	r := &liveWaitRig{deadWaitRig: newWaitRig(newSecondLaunch(t), true)}
	r.restarts()
	return r
}

// restarts gives the daemon nothing but what its database holds: no state of an agent, and no message it had begun.
// As restoreAgentRuns does, it gives the daemon the run only while the run's process has not ended.
func (r *liveWaitRig) restarts() {
	registry := taskway.NewRegistry()
	if process := r.persisted(); process.ProcessEndedAt().IsZero() {
		registry.Ordered(r.second.Claim, taskway.Run{Generation: r.second.ProcessGeneration, PodUID: "pod-1"})
	}
	r.runs = newTaskwayRuns()
	r.runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true }, r.st, r.w.now, quietLogger())
	r.w.agentRuns = r.runs
	old := r.runner
	r.runner = &outbox{pool: old.pool, records: old.records, now: old.now, project: old.project, dispatchProject: old.dispatchProject,
		dispatch: old.dispatch, log: old.log, supervisor: old.supervisor, reportSender: old.reportSender, agentRuns: r.runs}
}

func (r *liveWaitRig) says(agent shimwire.LauncherAgent) {
	r.said++
	agent.Session = r.board.proof.Session
	agent.Conversation = agent.Session
	r.runs.AgentStateTold(r.second.Claim, "pod-1", r.said, shimwire.LauncherChild{Generation: r.second.ProcessGeneration, PID: 42, Agent: &agent})
}

func (r *liveWaitRig) runsTurn(turn string) { r.says(shimwire.LauncherAgent{Turn: turn}) }
func (r *liveWaitRig) compacts(turn string) {
	r.says(shimwire.LauncherAgent{Turn: turn, Compacting: true})
}

func (r *liveWaitRig) asksNothing(turn string) {
	r.says(shimwire.LauncherAgent{Turn: turn, Unasked: true})
}

func (r *liveWaitRig) rests() { r.says(shimwire.LauncherAgent{}) }

func (r *liveWaitRig) ends(number uint64, end shimwire.LauncherTurnEnd) {
	r.t.Helper()
	end.Number, end.Reason, end.At = number, cmp.Or(end.Reason, launcherwire.EndReasonCompleted), r.now
	if err := r.runs.TurnEnded(r.ctx, r.second.Claim, "pod-1", shimwire.LauncherTurnEnded{ID: end.Turn,
		Generation: r.second.ProcessGeneration, Session: r.board.proof.Session, End: end}); err != nil {
		r.t.Fatalf("save the end of %s: %v", end.Turn, err)
	}
}

// declared ends turn-1, in which the agent declared the wait, and lets the agent rest.
func (r *liveWaitRig) declared() {
	r.t.Helper()
	r.ends(1, shimwire.LauncherTurnEnd{Turn: "turn-1", Saved: []string{deadWaitID}})
	r.rests()
}

func (r *liveWaitRig) wantEnded(when string, want ...report.WaitEndReason) {
	r.t.Helper()
	if !slices.Equal(r.board.ended, want) {
		r.t.Errorf("%s the wait has the ends %q, want %q", when, r.board.ended, want)
	}
	if got := r.latest(); got.Launch != 2 {
		r.t.Errorf("%s the task is at launch %d, want launch 2, whose agent runs", when, got.Launch)
	}
}

func TestTheStartOfATurnEndsTheWaitThatAnEarlierTurnDeclared(t *testing.T) {
	t.Parallel()
	interrupted := []report.WaitEndReason{report.WaitEndInterrupted}
	for name, c := range map[string]struct {
		do   func(*liveWaitRig)
		want []report.WaitEndReason
	}{
		"the turn that declared it still runs": {do: func(r *liveWaitRig) { r.runsTurn("turn-1") }},
		"the agent rests":                      {do: (*liveWaitRig).declared},
		"a compaction runs": {do: func(r *liveWaitRig) {
			r.declared()
			r.compacts("turn-2")
		}},
		"a compaction has ended": {do: func(r *liveWaitRig) {
			r.declared()
			r.ends(2, shimwire.LauncherTurnEnd{Turn: "turn-2", Compaction: true})
			r.rests()
		}},
		"a turn that has asked the model nothing runs": {do: func(r *liveWaitRig) {
			r.declared()
			r.asksNothing("turn-2")
		}},
		"a turn that asked the model nothing has ended": {do: func(r *liveWaitRig) {
			r.declared()
			r.ends(2, shimwire.LauncherTurnEnd{Turn: "turn-2", Unasked: true})
			r.rests()
		}},
		"a person stopped a turn that had asked the model nothing": {want: interrupted, do: func(r *liveWaitRig) {
			r.declared()
			r.asksNothing("turn-2")
			r.ends(2, shimwire.LauncherTurnEnd{Turn: "turn-2", Reason: launcherwire.EndReasonStopped})
			r.rests()
		}},
		"the next turn asks the model after its start": {want: interrupted, do: func(r *liveWaitRig) {
			r.declared()
			r.asksNothing("turn-2")
			r.runsTurn("turn-2")
		}},
		"the next turn runs after one that asked nothing": {want: interrupted, do: func(r *liveWaitRig) {
			r.declared()
			r.ends(2, shimwire.LauncherTurnEnd{Turn: "turn-2", Unasked: true})
			r.runsTurn("turn-3")
		}},
		"the next turn runs": {want: interrupted, do: func(r *liveWaitRig) {
			r.declared()
			r.runsTurn("turn-2")
		}},
		"the next turn runs after a compaction": {want: interrupted, do: func(r *liveWaitRig) {
			r.declared()
			r.ends(2, shimwire.LauncherTurnEnd{Turn: "turn-2", Compaction: true})
			r.runsTurn("turn-3")
		}},
		"the next turn has ended, and no state named it": {want: interrupted, do: func(r *liveWaitRig) {
			r.declared()
			r.ends(2, shimwire.LauncherTurnEnd{Turn: "turn-2"})
			r.rests()
		}},
		"the next turn has ended, and the state still names it": {want: interrupted, do: func(r *liveWaitRig) {
			r.declared()
			r.runsTurn("turn-2")
			r.ends(2, shimwire.LauncherTurnEnd{Turn: "turn-2"})
		}},
		"the turn that declared it has ended, and the state still names it": {do: func(r *liveWaitRig) {
			r.runsTurn("turn-1")
			r.ends(1, shimwire.LauncherTurnEnd{Turn: "turn-1", Saved: []string{deadWaitID}})
		}},
		"the daemon started again in the next turn": {want: interrupted, do: func(r *liveWaitRig) {
			r.declared()
			r.restarts()
			r.runsTurn("turn-2")
		}},
		"the next turn goes on after the time of the wait": {want: []report.WaitEndReason{report.WaitEndDeadline}, do: func(r *liveWaitRig) {
			r.declared()
			r.runsTurn("turn-2")
			r.now = r.now.Add(2 * time.Hour)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newLiveWaitRig(t)
			c.do(r)
			r.passes(3)
			r.wantEnded("after three looks", c.want...)
			if len(r.sent) != 0 {
				t.Errorf("the agent got %d messages, the first %q, want none", len(r.sent), r.sent[0].Text)
			}
		})
	}
}

// A person looks at a waiting agent with /context, which Claude Code answers itself. The agent hears nothing of it, so its
// wait stands, and the daemon wakes it when the time comes.
func TestACommandThatAsksTheModelNothingLeavesTheAgentItsWakeUp(t *testing.T) {
	t.Parallel()
	r := newLiveWaitRig(t)
	r.declared()
	r.passes(1)
	r.asksNothing("turn-2")
	r.passes(3)
	r.wantEnded("while the command runs")
	r.ends(2, shimwire.LauncherTurnEnd{Turn: "turn-2", Unasked: true})
	r.rests()
	r.passes(3)
	r.wantEnded("after the command")
	r.now = r.now.Add(2 * time.Hour)
	r.passes(12)
	r.wantEnded("after the time", report.WaitEndDeadline)
	if len(r.sent) != 1 || r.sent[0].IdempotencyKey != "legion-task-wait/"+deadWaitID {
		t.Errorf("the agent got the messages %+v, want the one that the time of its wait came", r.sent)
	}
}

func TestAWaitOutlastsACompactionAndACommandAndEndsOnceAtTheFirstRequestToTheModel(t *testing.T) {
	t.Parallel()
	r := newLiveWaitRig(t)
	r.declared()
	r.compacts("turn-2")
	r.passes(2)
	r.ends(2, shimwire.LauncherTurnEnd{Turn: "turn-2", Compaction: true})
	r.asksNothing("turn-3")
	r.passes(2)
	r.ends(3, shimwire.LauncherTurnEnd{Turn: "turn-3", Unasked: true})
	r.rests()
	r.passes(2)
	r.asksNothing("turn-4")
	r.passes(2)
	r.wantEnded("before the first request to the model")
	r.runsTurn("turn-4")
	r.passes(3)
	r.wantEnded("at the first request to the model", report.WaitEndInterrupted)
	r.ends(4, shimwire.LauncherTurnEnd{Turn: "turn-4"})
	r.rests()
	r.now = r.now.Add(2 * time.Hour)
	r.passes(12)
	r.wantEnded("after that turn and after the time of the wait", report.WaitEndInterrupted)
	if len(r.sent) != 0 {
		t.Errorf("the agent got the messages %+v, want none for a wait that its own work ended", r.sent)
	}
}

func TestAWaitEndsWhenWhatTheDaemonMissesComesLater(t *testing.T) {
	t.Parallel()
	t.Run("the end of the turn that declared it", func(t *testing.T) {
		t.Parallel()
		r := newLiveWaitRig(t)
		r.runsTurn("turn-2")
		r.passes(1)
		r.wantEnded("before the end of turn-1 is saved")
		r.ends(1, shimwire.LauncherTurnEnd{Turn: "turn-1", Saved: []string{deadWaitID}})
		r.passes(1)
		r.wantEnded("after it", report.WaitEndInterrupted)
	})
	t.Run("the wait in Dispatch", func(t *testing.T) {
		t.Parallel()
		r := newLiveWaitRig(t)
		people := r.snapshot.People
		r.snapshot.People = nil
		r.declared()
		r.runsTurn("turn-2")
		r.passes(1)
		r.ends(2, shimwire.LauncherTurnEnd{Turn: "turn-2"})
		r.rests()
		r.snapshot.People = people
		r.passes(1)
		r.wantEnded("when Dispatch has the wait after both turns", report.WaitEndInterrupted)
	})
	t.Run("Dispatch's answer", func(t *testing.T) {
		t.Parallel()
		r := newLiveWaitRig(t)
		r.declared()
		r.runsTurn("turn-2")
		r.board.refuses = 2
		for range 2 {
			if err := r.w.applyTaskSnapshot(r.ctx, r.snapshot, nil, nil); err == nil || !strings.Contains(err.Error(), "503") {
				t.Fatalf("a look in which Dispatch does not take the end of the wait gives %v, want its answer, so that the look comes again", err)
			}
		}
		r.wantEnded("while Dispatch is away")
		r.passes(1)
		r.wantEnded("when Dispatch is back", report.WaitEndInterrupted)
	})
}

func TestAWaitThatDispatchTakesLateEndsAloneAndTheNextOneStands(t *testing.T) {
	t.Parallel()
	const nextID = "0d9b3b6e-4a0f-4f0e-9a55-6c0f3f6a7b21"
	r := newLiveWaitRig(t)
	late := r.snapshot.People
	r.snapshot.People = nil
	r.declared()
	r.runsTurn("turn-2")
	r.passes(1)
	r.snapshot.People = late
	r.passes(1)
	r.wantEnded("when Dispatch has the wait of turn-1 in turn-2", report.WaitEndInterrupted)
	next := *late.Waits[0].TaskWait
	next.ID, next.WakeAt = nextID, r.now.Add(time.Hour)
	r.snapshot.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: nextID, Current: true, TaskWait: &next}}}
	r.ends(2, shimwire.LauncherTurnEnd{Turn: "turn-2", Saved: []string{nextID}})
	r.rests()
	r.passes(2)
	r.ends(3, shimwire.LauncherTurnEnd{Turn: "turn-3", Compaction: true})
	r.rests()
	r.passes(2)
	r.wantEnded("while the wait of turn-2 stands", report.WaitEndInterrupted)
}

func TestAWaitForItsOwnJobEndsWithTheAgent(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	for name, c := range map[string]struct {
		ownJob   *bool
		stopped  bool
		restarts bool
		atOnce   bool
	}{
		"the agent died":        {ownJob: &yes, atOnce: true},
		"the agent was stopped": {ownJob: &yes, stopped: true, atOnce: true},
		"the agent died, and the daemon started again before it read the issue": {ownJob: &yes, restarts: true, atOnce: true},
		"the agent died, and it waited for something else":                      {ownJob: &no},
		"the agent died, and did not say what it is":                            {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newDeadWaitRig(t, true, c.stopped)
			r.snapshot.People.Waits[0].TaskWait.OwnJob = c.ownJob
			if c.restarts {
				again := &liveWaitRig{deadWaitRig: r}
				again.restarts()
				if again.runs.ordered(r.second.Claim, r.second.ProcessGeneration) {
					t.Fatal("the daemon that started again holds a run of the dead agent, want none")
				}
			}
			before := r.starts()
			r.passes(2)
			launch, starts, ended := uint64(2), 0, []report.WaitEndReason(nil)
			if c.atOnce {
				launch, starts, ended = 3, 1, []report.WaitEndReason{report.WaitEndAgentEnded}
			}
			if got := r.latest(); got.Launch != launch || r.starts() != before+starts || !slices.Equal(r.board.ended, ended) || len(r.sent) != 0 {
				t.Errorf("before the time of the wait the task is at launch %d after %d starts, with the ends %q and %d messages, "+
					"want launch %d, %d starts, the ends %q and no message", got.Launch, r.starts()-before, r.board.ended, len(r.sent), launch, starts, ended)
			}
		})
	}
	t.Run("the agent runs", func(t *testing.T) {
		t.Parallel()
		r := newLiveWaitRig(t)
		r.snapshot.People.Waits[0].TaskWait.OwnJob = &yes
		r.declared()
		r.passes(2)
		r.wantEnded("while the agent runs")
	})
}

// worksForAnotherIssue makes the task one that the team of another issue works on. Its own issue is in another project.
func (r *liveWaitRig) worksForAnotherIssue() {
	r.snapshot.Project = "SOURCE"
	r.snapshot.Attempts[0].TeamProject, r.snapshot.Attempts[0].TeamIssue = "LEGION", "LEGION-9"
}

func TestAWaitOnTheTaskOfAnotherIssueEndsAsWell(t *testing.T) {
	t.Parallel()
	t.Run("the next turn runs", func(t *testing.T) {
		t.Parallel()
		r := newLiveWaitRig(t)
		r.worksForAnotherIssue()
		r.declared()
		r.passes(1)
		r.wantEnded("while the agent rests")
		r.runsTurn("turn-2")
		r.passes(1)
		r.wantEnded("in the next turn", report.WaitEndInterrupted)
	})
	t.Run("its time comes", func(t *testing.T) {
		t.Parallel()
		r := newLiveWaitRig(t)
		r.worksForAnotherIssue()
		r.declared()
		r.passes(1)
		r.now = r.now.Add(2 * time.Hour)
		r.passes(3)
		r.wantEnded("after the time", report.WaitEndDeadline)
		if len(r.sent) != 1 || r.sent[0].Target != r.board.proof.Session {
			t.Errorf("the messages %+v went out, want one to the agent", r.sent)
		}
	})
}

func TestAWaitThatExpiresWhileTheDaemonIsDownIsReconciledForItsCurrentHolder(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		before  int
		refuses int
		exits   bool
	}{
		"the daemon knew the wait":            {before: 1},
		"the wait came while it was down":     {},
		"Dispatch does not take the end once": {before: 1, refuses: 1},
		"the holder exits after the deadline": {before: 1, exits: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newLiveWaitRig(t)
			r.declared()
			r.passes(c.before)
			if len(r.sent) != 0 {
				t.Fatalf("the agent got %d messages before the time of its wait, want none", len(r.sent))
			}
			starts := r.starts()
			r.now = r.now.Add(2 * time.Hour)
			if c.exits {
				r.clock.advance(2 * time.Hour)
				r.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				if err := r.m.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
					Locator: *r.second.ProcessLocator, Kind: runtime.Gone, At: r.clock.Now(),
				}}); err != nil {
					t.Fatalf("observe process exit after the deadline: %v", err)
				}
				if ended := r.persisted().ProcessEndedAt(); !ended.After(r.snapshot.People.Waits[0].TaskWait.WakeAt) {
					t.Fatalf("process end = %v, want it after the wait's deadline", ended)
				}
			}
			r.restarts()
			if !c.exits {
				r.rests()
			}
			r.board.refuses = c.refuses
			r.passes(12)
			if c.exits {
				if got := r.latest(); got.Launch != 3 || r.starts() != starts+1 || len(r.sent) != 0 ||
					!slices.Equal(r.board.ended, []report.WaitEndReason{report.WaitEndDeadline}) {
					t.Fatalf("after recovery and repeated reads, launch = %d, new starts = %d, notices = %d, wait ends = %v; want launch 3 once, no notice, and a deadline end",
						got.Launch, r.starts()-starts, len(r.sent), r.board.ended)
				}
				return
			}
			r.wantEnded("after the time", report.WaitEndDeadline)
			if got := r.starts(); got != starts {
				t.Fatalf("the live holder's wait expiration caused %d extra starts", got-starts)
			}
			if len(r.sent) != 1+c.refuses {
				t.Fatalf("the agent was sent %d messages, want %d", len(r.sent), 1+c.refuses)
			}
			for _, m := range r.sent {
				if m.Target != r.board.proof.Session || m.IdempotencyKey != "legion-task-wait/"+deadWaitID {
					t.Errorf("a message goes to %s with the key %q, want the agent's session and the wait's own key", m.Target, m.IdempotencyKey)
				}
			}
		})
	}
}

var _ dispatch.TaskWaitClient = (*deadWaitDispatch)(nil)
