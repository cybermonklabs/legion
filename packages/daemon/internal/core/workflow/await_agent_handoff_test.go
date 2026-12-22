package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func TestStepAwaitAgent(t *testing.T) {
	t.Parallel()
	for _, c := range awaitAgentSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := c.start
			for i, st := range c.steps {
				given := clone(s)
				got, effects := Step(s, st.event)
				if !reflect.DeepEqual(s, given) {
					t.Fatalf("event %d (%s) changed the state Step was given; this case catches: %s", i+1, st.event.Kind, c.control)
				}
				if !reflect.DeepEqual(got, st.state) {
					t.Errorf("after event %d (%s) the state is\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(got), encoded(st.state), c.control)
				}
				if !reflect.DeepEqual(effects, st.effects) {
					t.Errorf("event %d (%s) emitted\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(effects), encoded(st.effects), c.control)
				}
				s = st.state
			}
		})
	}
}

// The owner's case: an agent turns busy again between an agent_available and the start it lets on,
// and the engine's start hands the core the start it found busy. Each scenario applies its events in
// order, changing what the record holds between them where the world moves (another task takes or
// frees the agent, or the runner's load reads again a run the busy start never opened), and keeps
// the composed step's obligation table as the core's effects open, close and withdraw episodes. The
// core must open no second wait for the start, and in the end owe exactly one start of it, whose
// step obligation is the one obligation left open.
func TestAnAgentBusyAgainBeforeItsStartKeepsOneObligationAndStartsOnce(t *testing.T) {
	t.Parallel()
	mBusy := func(s *State) { s.Tasks[1].State = TaskRunning }
	mDone := func(s *State) { s.Tasks[1].State = TaskDone }
	// unopened is the runner's next load once the start the agent was busy for opened no run: the
	// record holds no run of the entry the core's owe raised.
	unopened := func(s *State) {
		s.Runs = slices.DeleteFunc(slices.Clone(s.Runs), func(r Run) bool { return r.Task == "a" && r.Place == 4 && r.Role == Reviewer })
	}
	type event struct {
		before func(*State)
		event  Event
	}
	for _, c := range []struct {
		name   string
		start  State
		events []event
		awaits int
		owes   int
	}{
		{
			name:  "the start's wait is open: an agent_available finds the agent still busy, then the engine's start hands it the start twice",
			start: waitsForReviewer(busyReviewer("")),
			events: []event{
				{nil, NewAgentAvailable(250, 3)},
				{nil, NewAwaitAgent(260, reviewerStart())},
				{nil, NewAwaitAgent(270, reviewerStart())},
				{mDone, NewAgentAvailable(300, 3)},
			},
			awaits: 0, owes: 1,
		},
		{
			name:  "the core owed the start at an agent_available, then the engine's start found the agent busy again and hands it back twice",
			start: freedReviewer(),
			events: []event{
				{nil, NewAgentAvailable(300, 3)},
				{func(s *State) { mBusy(s); unopened(s) }, NewAwaitAgent(320, reviewerStart())},
				{nil, NewAwaitAgent(330, reviewerStart())},
				{mDone, NewAgentAvailable(400, 3)},
			},
			awaits: 1, owes: 2,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			open := map[string]bool{}
			for _, o := range c.start.Owed {
				open[episodeOf(ObligationStep, subjectOf(c.start.Issue, o.Task, o.Place, o.Role, o.Entry), int64(o.Effect))] = true
			}
			for _, w := range c.start.AgentWaiters {
				if w.Episode != 0 {
					open[episodeOf("start", agentWaitSubject(c.start.Issue, w), int64(w.Episode))] = true
				}
			}
			s := c.start
			var awaits, owes int
			for i, e := range c.events {
				if e.before != nil {
					s = with(s, e.before)
				}
				next, effects := Step(s, e.event)
				for _, f := range effects {
					switch f.Kind {
					case EffectAwaitAgent:
						awaits++
					case EffectOweTask:
						owes++
					case EffectOpen:
						named := episodeOf(f.Open.Kind, f.Open.Subject, f.Open.Episode)
						if open[named] {
							t.Errorf("event %d (%s) opened %s, which is open already", i+1, e.event.Kind, named)
						}
						open[named] = true
					case EffectClose:
						named := episodeOf(f.Close.Kind, f.Close.Subject, f.Close.Episode)
						if !open[named] {
							t.Errorf("event %d (%s) closed %s, which is not open", i+1, e.event.Kind, named)
						}
						delete(open, named)
					case EffectMoot:
						named := episodeOf(f.Moot.Kind, f.Moot.Subject, f.Moot.Episode)
						if !open[named] {
							t.Errorf("event %d (%s) withdrew %s, which is not open", i+1, e.event.Kind, named)
						}
						delete(open, named)
					}
				}
				if e.event.Kind == EventAwaitAgent {
					var held []string
					for named := range open {
						held = append(held, named)
					}
					if len(held) != 1 || !strings.HasPrefix(held[0], "start "+issueKey+"/a/4/reviewer/agent-wait episode ") {
						t.Errorf("after event %d (%s) the obligations open are %v, want exactly one, the start obligation of the reviewer's wait", i+1,
							e.event.Kind, held)
					}
				}
				s = next
			}
			if awaits != c.awaits || owes != c.owes {
				t.Errorf("the events emitted %d await_agent and %d owe_task, want %d and %d", awaits, owes, c.awaits, c.owes)
			}
			var left []string
			for named := range open {
				left = append(left, named)
			}
			if len(left) != 1 || !strings.HasPrefix(left[0], ObligationStep+" "+issueKey+"/a/4/reviewer/") {
				t.Errorf("the obligations left open are %v, want exactly one, the step obligation of the reviewer's start at place 4", left)
			}
			if len(s.Owed) != 1 || len(s.AgentWaiters) != 0 || s.Tasks[0].Wait != "" {
				t.Errorf("the issue ends owing %+v and waiting %+v, task a's wait %q; want one owed start and no wait", s.Owed, s.AgentWaiters, s.Tasks[0].Wait)
			}
		})
	}
}

// reviewerStart is the start of task a's reviewing step at place 4, carrying the tester's pass.
func reviewerStart() Owe {
	return Owe{Claim: cReviewer, Role: Reviewer, Task: "a", Place: 4, Phase: Reviewing, Report: testHandoff(VerdictPass, "tests pass", testBody)}
}

// reviewerWaiter is the wait the core keeps for reviewerStart from since, under episode.
func reviewerWaiter(since core.Time, episode core.EffectID) AgentWaiter {
	return AgentWaiter{Generation: 3, Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer, ClaimAgent: cReviewer, Since: since,
		Episode: episode, Start: reviewerStart()}
}

// awaitsReviewer is the await_agent of reviewerStart from since, as effect id, and its start
// obligation's open.
func awaitsReviewer(id core.EffectID, since core.Time) []Effect {
	return []Effect{{ID: id, Kind: EffectAwaitAgent, Owe: reviewerStart(), AgentWait: AgentWaitIdentity{Generation: 3, Since: since, ClaimAgent: cReviewer}},
		{ID: id + 1, Kind: EffectOpen, Open: core.Open{Kind: "start", Subject: "LEG-7/a/4/reviewer/agent-wait", Episode: int64(id), Owner: owner,
			WorkLimit: core.StartBound}}}
}

func awaitAgentSequences() []sequence {
	// atReview is task a at its reviewing step, whose agent task m works: the engine's start finds it
	// busy.
	atReview := with(busyReviewer(""), func(s *State) { s.Tasks[0].At = 4 })
	waiting := with(atReview, func(s *State) {
		s.Tasks[0].Wait = WaitAgent
		s.AgentWaiters = []AgentWaiter{reviewerWaiter(200, 1)}
		s.LastEffect = 2
	})

	engineKept := with(atReview, func(s *State) {
		s.Tasks[0].Wait = WaitAgent
		s.AgentWaiters = []AgentWaiter{{Generation: 3, Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer, ClaimAgent: cReviewer, Since: 150}}
	})

	// raced is the core's owe of the reviewer's start at an agent_available, after which the agent's
	// other task took it again before the start was made.
	raced := with(reviewerResumed(freedReviewer()), func(s *State) { s.Tasks[1].State = TaskRunning })
	racedWaiting := with(raced, func(s *State) {
		s.Tasks[0].Wait = WaitAgent
		s.Owed = nil
		s.AgentWaiters = []AgentWaiter{reviewerWaiter(320, 9)}
		s.LastEffect = 10
	})

	failedInput := FailedInput{Task: "c", Place: 1, Input: "a", Head: "a1", ReviewHead: "c1", ReviewBody: "fix a"}
	failedStart := reviewerStart()
	failedStart.Failed = failedInput
	failedAwait := awaitsReviewer(1, 200)
	failedAwait[0].Owe.Failed = failedInput

	staleClaim := reviewerStart()
	staleClaim.Claim = "LEG-7/reviewer-2"

	// attesting and verifying are atReview with task a waiting at its place for its attestation, or for
	// the verifying that holds it in place of that wait.
	attesting := with(atReview, func(s *State) { s.Tasks[0].Wait = WaitAttestation })
	verifying := with(atReview, func(s *State) { s.Tasks[0].Wait = WaitVerifying })

	return []sequence{
		{
			name:    "a busy hand-off of a start opens its one start obligation, and its task waits for the agent",
			control: "the hand-off is never taken, so no wait holds the start; or its wait opens no obligation",
			start:   atReview,
			steps:   []step{{NewAwaitAgent(200, reviewerStart()), waiting, awaitsReviewer(1, 200)}},
		},
		{
			name: "two busy hand-offs of the same start open one obligation, and the second changes nothing",
			control: "the hand-off of a start whose wait is open opens a second obligation, withdrawing the first; or it writes the " +
				"wait again",
			start: atReview,
			steps: []step{
				{NewAwaitAgent(200, reviewerStart()), waiting, awaitsReviewer(1, 200)},
				{NewAwaitAgent(260, reviewerStart()), waiting, nil},
			},
		},
		{
			name: "after an agent_available that found the agent still busy, a hand-off of the start whose wait is open keeps the one " +
				"obligation",
			control: "a hand-off while the start's obligation is open opens a second",
			start:   waitsForReviewer(busyReviewer("")),
			steps: []step{
				{NewAgentAvailable(250, 3), waitsForReviewer(busyReviewer("")), nil},
				{NewAwaitAgent(260, reviewerStart()), waitsForReviewer(busyReviewer("")), nil},
			},
		},
		{
			name: "a hand-off of the start whose wait is open, while the agent is free to the core, keeps the one obligation, and the " +
				"agent_available that finds the agent free starts it once",
			control: "a hand-off while the start's obligation is open opens a second, so the agent_available closes one and starts " +
				"another wait's start besides",
			start: freedReviewer(),
			steps: []step{
				{NewAwaitAgent(260, reviewerStart()), freedReviewer(), nil},
				{NewAgentAvailable(300, 3), reviewerResumed(freedReviewer()), resumedReviewerEffects()},
			},
		},
		{
			name: "a hand-off of the start the core owed at an agent_available, its agent busy again, withdraws that owed task and " +
				"opens one start obligation; a second hand-off changes nothing",
			control: "the owed task the busy start never delivered keeps its obligation open beside the start's; or a second " +
				"hand-off opens a second wait",
			start: raced,
			steps: []step{
				{NewAwaitAgent(320, reviewerStart()), racedWaiting, append([]Effect{mootStep(8, reviewerSubject, 6, core.EntrySuperseded)},
					awaitsReviewer(9, 320)...)},
				{NewAwaitAgent(330, reviewerStart()), racedWaiting, nil},
			},
		},
		{
			name: "a hand-off of a start the engine kept waiting under no obligation opens the core's one obligation in the waiter's " +
				"place in the queue, and the engine's waiter leaves",
			control: "the hand-off puts the start at the back of the queue, at the hand-off's time; or it keeps the engine's waiter " +
				"beside the core's",
			start: engineKept,
			steps: []step{{NewAwaitAgent(260, reviewerStart()), with(engineKept, func(s *State) {
				s.AgentWaiters = []AgentWaiter{reviewerWaiter(150, 1)}
				s.LastEffect = 2
			}), awaitsReviewer(1, 150)}},
		},
		{
			name:    "a hand-off keeps the input its start is failed for, on its wait and its await_agent",
			control: "the hand-off drops the input the start is failed for",
			start:   atReview,
			steps: []step{{NewAwaitAgent(200, failedStart), with(waiting, func(s *State) {
				s.AgentWaiters[0].Start.Failed = failedInput
			}), failedAwait}},
		},
		{
			name:    "a hand-off of a start at a place its task no longer stands at changes nothing",
			control: "a stale hand-off opens a wait the next agent_available withdraws as superseded",
			start:   busyReviewer(""),
			steps:   []step{unchangedBy(NewAwaitAgent(200, reviewerStart()), busyReviewer(""))},
		},
		{
			name:    "a hand-off of a start no longer reaches a task that waits for its attestation",
			control: "the hand-off of a start at the place where its task waits for its attestation makes it wait for its agent instead",
			start:   attesting,
			steps:   []step{unchangedBy(NewAwaitAgent(200, reviewerStart()), attesting)},
		},
		{
			name:    "a hand-off of a start no longer reaches a task that waits for a verifying",
			control: "the hand-off of a start at the place where its task waits for a verifying makes it wait for its agent, losing the verifying's hold",
			start:   verifying,
			steps:   []step{unchangedBy(NewAwaitAgent(200, reviewerStart()), verifying)},
		},
		{
			name:    "a hand-off of a start on a claim that no longer works its step changes nothing",
			control: "a stale hand-off opens a wait the next agent_available withdraws as no longer wanted",
			start:   atReview,
			steps:   []step{unchangedBy(NewAwaitAgent(200, staleClaim), atReview)},
		},
	}
}

// unchangedBy is the step of e that changes nothing of s.
func unchangedBy(e Event, s State) step {
	return step{e, s, nil}
}
