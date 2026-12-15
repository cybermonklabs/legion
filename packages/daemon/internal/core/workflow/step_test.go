package workflow

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const (
	issueKey     = "LEG-7"
	treeKey      = "LEG-1"
	owner        = "LEG-1/architect"
	cPlanner     = "LEG-7/planner"
	cImplementer = "LEG-7/implementer"
	cTester      = "LEG-7/tester"
	cReviewer    = "LEG-7/reviewer"
	cMerger      = "LEG-7/merger"
	cAuditor     = "LEG-7/auditor"

	testBody   = `{"head":"h2","verdict":"pass"}`
	failBody   = `{"head":"h2","verdict":"fail"}`
	reviewBody = `{"head":"h2"}`
	implBody   = `{"head":"h2","note":"done"}`

	staleInstruction = "End this turn without completing. The daemon has queued the task of the entry the phase is on to this claim, and it comes as your next prompt. That task is work of its own: do what it asks at the head it names and complete it with a report of its own, never this completion's report, commit or verdict"
)

// step is one event of a sequence and the whole state and effect list Step answers it with.
type step struct {
	event   Event
	state   State
	effects []Effect
}

// sequence is one table case: control names the fault planted in Step that the case fails on.
type sequence struct {
	name    string
	control string
	start   State
	steps   []step
}

func TestStep(t *testing.T) {
	t.Parallel()
	for _, c := range sequences() {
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

// The composed step ignores a close or a moot of an episode it already closed, and refuses one of an
// episode never opened, so every close and every moot this core emits must name an obligation it
// opened: one of this run of events, or, for a task the start state already owes, the open that owed
// it. This walks the effects of every case of every event-sequence table, as the core emits them,
// rather than a list written beside them.
func TestEveryCloseAndMootNamesAnEpisodeItOpened(t *testing.T) {
	t.Parallel()
	for _, c := range allSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			opened := map[string]bool{}
			for _, o := range c.start.Owed {
				opened[episodeOf(ObligationStep, subjectOf(c.start.Issue, o.Task, o.Place, o.Role, o.Entry), int64(o.Effect))] = true
			}
			for _, w := range c.start.AgentWaiters {
				if w.Episode != 0 {
					opened[episodeOf("start", fmt.Sprintf("%s/%s/%d/%s/agent-wait", c.start.Issue, w.Task, w.Place, w.Role), int64(w.Episode))] = true
				}
			}
			s := c.start
			for i, st := range c.steps {
				next, effects := Step(s, st.event)
				for _, e := range effects {
					switch e.Kind {
					case EffectOpen:
						opened[episodeOf(e.Open.Kind, e.Open.Subject, e.Open.Episode)] = true
					case EffectClose:
						if named := episodeOf(e.Close.Kind, e.Close.Subject, e.Close.Episode); !opened[named] {
							t.Errorf("event %d (%s) closed %s as %s, and no open of this sequence names it",
								i+1, st.event.Kind, named, e.Close.Outcome)
						}
					case EffectMoot:
						if named := episodeOf(e.Moot.Kind, e.Moot.Subject, e.Moot.Episode); !opened[named] {
							t.Errorf("event %d (%s) withdrew %s by %s, and no open of this sequence names it",
								i+1, st.event.Kind, named, e.Moot.By)
						}
					}
				}
				s = next
			}
		})
	}
}

// allSequences is every case of every event-sequence table of the core.
func allSequences() []sequence {
	var all []sequence
	for _, table := range [][]sequence{sequences(), heldSequences(), mergerSequences(), techreadSequences(), treeSequences(),
		reviewSequences(), attestSequences(), settleSequences(), awaitAgentSequences()} {
		all = append(all, table...)
	}
	return all
}

// The composed step ends a withdrawn obligation by the reason its Moot names, and reads only the
// shared leaf's eight withdrawals, so every moot this core emits, in every case of every table,
// names one of them.
func TestEveryMootIsWithdrawnByASharedWord(t *testing.T) {
	t.Parallel()
	shared := []core.Withdrawal{core.TaskStopped, core.EntrySuperseded, core.TaskWithdrawn, core.NoLongerWanted, core.Backlog,
		core.ProjectPause, core.RunEnd, core.NothingToTell}
	for _, c := range allSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := c.start
			for i, st := range c.steps {
				next, effects := Step(s, st.event)
				for _, e := range effects {
					if e.Kind == EffectMoot && !slices.Contains(shared, e.Moot.By) {
						t.Errorf("event %d (%s) withdrew %s by %q, which is none of the shared leaf's withdrawals", i+1, st.event.Kind,
							e.Moot.Subject, e.Moot.By)
					}
				}
				s = next
			}
		})
	}
}

func TestEveryCloseHasAValidOutcomeForItsKind(t *testing.T) {
	t.Parallel()
	for _, c := range allSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := c.start
			for i, st := range c.steps {
				next, effects := Step(s, st.event)
				for _, e := range effects {
					if e.Kind == EffectClose && !core.ValidOutcome(e.Close.Kind, e.Close.Outcome) {
						t.Errorf("event %d (%s) closed %s with invalid outcome %q for kind %q", i+1,
							st.event.Kind, e.Close.Subject, e.Close.Outcome, e.Close.Kind)
					}
				}
				s = next
			}
		})
	}
}

func TestEveryWorkflowNoticeUsesItsProducerQualifiedSubject(t *testing.T) {
	seen := 0
	for _, c := range allSequences() {
		s := c.start
		for _, st := range c.steps {
			next, effects := Step(s, st.event)
			stops := make(map[int64]string)
			for _, e := range effects {
				if e.Kind == EffectStop {
					stops[int64(e.ID)] = e.Notice.Task
				}
				if e.Kind != EffectOpen || e.Open.Kind != ObligationNotice {
					continue
				}
				seen++
				task, ok := stops[e.Open.Episode]
				if !ok {
					t.Errorf("%s: notice episode %d has no stop in the event", c.name, e.Open.Episode)
					continue
				}
				want := core.WorkflowNoticeSubject(s.Issue, task)
				if e.Open.Subject != want {
					t.Errorf("%s: workflow notice subject = %q, want %q", c.name, e.Open.Subject, want)
				}
				if e.Open.Subject == core.DeliveryNoticeSubject(s.Issue, task) {
					t.Errorf("%s: workflow and delivery notices have the same subject %q", c.name, e.Open.Subject)
				}
			}
			s = next
		}
	}
	if seen == 0 {
		t.Fatal("no workflow notice obligations were exercised")
	}
}

// episodeOf names one obligation as the composed step's table keys it.
func episodeOf(kind, subject string, episode int64) string {
	return fmt.Sprintf("%s %s episode %d", kind, subject, episode)
}

func TestRecordedIsAnAppliedKeyWithItsBody(t *testing.T) {
	t.Parallel()
	taken := afterTesterPass()
	other := testerPass()
	other.Body = failBody
	for _, c := range []struct {
		name string
		s    State
		r    Report
		want bool
	}{
		{"before the report is taken", atTesting(), testerPass(), false},
		{"the same report once taken", taken, testerPass(), true},
		{"another report under the taken key", taken, other, false},
	} {
		if got := Recorded(c.s, c.r); got != c.want {
			t.Errorf("Recorded, %s, = %v, want %v", c.name, got, c.want)
		}
	}
}

func clone(s State) State {
	data, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	var c State
	if err := json.Unmarshal(data, &c); err != nil {
		panic(err)
	}
	return c
}

func encoded(v any) string {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic(err)
	}
	return string(data)
}

func with(s State, change func(*State)) State {
	c := clone(s)
	change(&c)
	return c
}

func line() []LineStep {
	return []LineStep{
		{Phase: Planning, Role: Planner, Claim: cPlanner},
		{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		{Phase: Testing, Role: Tester, Claim: cTester},
		{Phase: Reviewing, Role: Reviewer, Claim: cReviewer},
		{Phase: Retro, Role: Implementer, Claim: cImplementer},
		{Phase: Merging, Role: Merger, Claim: cMerger},
	}
}

func run(place int64, role, claim string, entry int64) Run {
	return Run{Task: "a", Place: place, Role: role, Claim: claim, Entry: entry, Given: true}
}

func plannedRow() Row {
	return Row{Task: "a", Place: 1, Role: Planner, Claim: cPlanner, Commit: "h0", Record: "rec-plan", Version: 1,
		Report: `{"head":"h0"}`, Session: "s-planner", Completed: 50}
}

func implementedRow() Row {
	return Row{Task: "a", Place: 2, Role: Implementer, Claim: cImplementer, Commit: "h2", Record: "rec-impl", Version: 1,
		Report: implBody, Session: "s-impl", Completed: 100}
}

func testedRow(at core.Time) Row {
	return Row{Task: "a", Place: 3, Role: Tester, Claim: cTester, Commit: "h2", Verdict: VerdictPass, Summary: "tests pass",
		Record: "rec-test", Version: 1, Report: testBody, Session: "s-tester", Completed: at}
}

// atTesting is task a of LEG-7 at its testing step, the tester's first entry given.
func atTesting() State {
	return State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h2"},
		MovedAt:     100,
		Tasks:       []Task{{ID: "a", Line: line(), At: 3, State: TaskRunning}},
		Runs:        []Run{run(1, Planner, cPlanner, 1), run(2, Implementer, cImplementer, 1), run(3, Tester, cTester, 1)},
		Rows:        []Row{plannedRow(), implementedRow()},
	}
}

func testerPass() Report {
	return Report{Key: "tester-pass", Claim: cTester, Role: Tester, Task: "a", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: VerdictPass, Summary: "tests pass", Body: testBody, Write: WriteWritten,
		Record: "rec-test", Version: 1, Session: "s-tester"}
}

func testerReport(change func(*Report)) Report {
	r := testerPass()
	change(&r)
	return r
}

func testHandoff(verdict, summary, body string) Handoff {
	return Handoff{Word: "test", Version: 1, Role: Tester, Session: "s-tester", Head: "h2", Verdict: verdict, Summary: summary, Body: body}
}

// reviewerSubject is the obligation subject of the reviewer's task of its first entry.
const reviewerSubject = "LEG-7/a/4/reviewer/1"

// afterTesterPass is atTesting once the tester's pass at 200 is taken and the reviewer's task owed.
func afterTesterPass() State {
	return with(atTesting(), func(s *State) {
		s.Applied = []Applied{{Key: "tester-pass", Report: testBody}}
		s.Rows = append(s.Rows, testedRow(200))
		s.MovedAt = 200
		s.Tasks[0].At = 4
		s.Runs = append(s.Runs, run(4, Reviewer, cReviewer, 1))
		s.Owed = []Owed{{Effect: 1, Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Entry: 1}}
		s.LastEffect = 4
	})
}

func oweReviewer() Effect {
	return Effect{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cReviewer, Role: Reviewer, Task: "a", Place: 4, Phase: Reviewing,
		Entry: 1, Report: testHandoff(VerdictPass, "tests pass", testBody)}}
}

// reviewerOwed is what the tester's pass emits from effect id: the reviewer's task owed, its
// obligation opened, the architect told the tester's phase finished, and the tester's run of its
// first entry ended passed.
func reviewerOwed(id core.EffectID) []Effect {
	return []Effect{numbered(oweReviewer(), id), openStep(id+1, reviewerSubject, int64(id)),
		finished(id+2, "a", 3, Tester, Testing, "tests pass", VerdictPass), testerEnd(id+3, 1, ResultPassed, 0)}
}

// finished is the phase-finished notice to the owner of the step at place of task, run by role in
// phase, which ended with summary and verdict.
func finished(id core.EffectID, task string, place int64, role string, p Phase, summary, verdict string) Effect {
	return Effect{ID: id, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticePhaseFinished, Task: task, Place: place,
		Role: role, Phase: p, Summary: summary, Verdict: verdict}}
}

func stepEnd(id core.EffectID, rec StepRecord) Effect {
	return Effect{ID: id, Kind: EffectEndStep, Step: rec}
}

// testerEnd is the end, with result, of task a's tester run of entry at head h2, its completion's
// record rec-test, the work returning to returnedTo (0 for none).
func testerEnd(id core.EffectID, entry int64, result string, returnedTo int64) Effect {
	return stepEnd(id, StepRecord{Task: "a", Place: 3, Role: Tester, Claim: cTester, Entry: entry, Result: result,
		ReturnedTo: returnedTo, Record: "rec-test", Commit: "h2"})
}

// lostWhy is why task a's step 4 can no longer start: its role is one the deployment lost.
const lostWhy = "step 4 names the role reviewer, which the deployment no longer defines"

// lostAtReview is atTesting with the reviewer's step 4 lost to the deployment.
func lostAtReview() State {
	return with(atTesting(), func(s *State) { s.Tasks[0].Line[3].Lost = lostWhy })
}

// lostStopped is lostAtReview once the tester's report at 200 met the lost step: the task stopped
// where it stood, at step 3.
func lostStopped() State {
	return with(lostAtReview(), func(s *State) {
		s.Applied = []Applied{{Key: "tester-pass", Report: testBody}}
		s.Rows = append(s.Rows, testedRow(200))
		s.MovedAt = 200
		s.Tasks[0].State, s.Tasks[0].StoppedReason = TaskStopped, lostWhy
		s.LastEffect = 3
	})
}

// lostStop is the stop of task a at step 3 on its lost step 4, from effect id: the owner told, the
// notice's wait opened, and the tester's run ended as the move would have ended it.
func lostStop(id core.EffectID, result string, returnedTo int64) []Effect {
	return []Effect{{ID: id, Kind: EffectStop, Notice: Notice{To: owner, Kind: NoticeTaskStopped, Task: "a", Place: 3, Role: Reviewer, Phase: Testing,
		Why: "task a of LEG-7 was stopped: " + lostWhy}}, openNotice(id+1, "LEG-7", "a", int64(id)), testerEnd(id+2, 1, result, returnedTo)}
}

// busyReviewer is atTesting with task m's step, the reviewer's, under the reviewer's claim, so the
// claim of task a's step 4 is busy; waits is m's step's wait.
func busyReviewer(waits string) State {
	return with(atTesting(), func(s *State) {
		s.Tasks = append(s.Tasks, Task{ID: "m", At: 1, State: TaskRunning, Wait: waits, Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}}})
	})
}

// waitsForReviewer is start once the tester's pass at 200 moved task a to step 4, which waits for
// its busy agent.
func waitsForReviewer(start State) State {
	return with(start, func(s *State) {
		s.Applied = []Applied{{Key: "tester-pass", Report: testBody}}
		s.Rows = append(s.Rows, testedRow(200))
		s.MovedAt = 200
		s.Tasks[0].At, s.Tasks[0].Wait = 4, WaitAgent
		s.AgentWaiters = []AgentWaiter{{Generation: 3, Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer,
			ClaimAgent: cReviewer, Since: 200, Episode: 1, Start: Owe{Claim: cReviewer, Role: Reviewer, Task: "a",
				Place: 4, Phase: Reviewing, Report: testHandoff(VerdictPass, "tests pass", testBody)}}}
		s.LastEffect = 4
	})
}

func awaitReviewer() []Effect {
	return []Effect{{ID: 1, Kind: EffectAwaitAgent, Owe: Owe{Claim: cReviewer, Role: Reviewer, Task: "a", Place: 4, Phase: Reviewing,
		Report: testHandoff(VerdictPass, "tests pass", testBody)}, AgentWait: AgentWaitIdentity{Generation: 3, Since: 200, ClaimAgent: cReviewer}},
		{ID: 2, Kind: EffectOpen, Open: core.Open{Kind: "start", Subject: "LEG-7/a/4/reviewer/agent-wait", Episode: 1, Owner: owner, WorkLimit: core.StartBound}},
		finished(3, "a", 3, Tester, Testing, "tests pass", VerdictPass), testerEnd(4, 1, ResultPassed, 0)}
}

// freedReviewer is the persisted wait after the other task has stopped occupying the agent.
func freedReviewer() State {
	return with(waitsForReviewer(busyReviewer("")), func(s *State) { s.Tasks[1].State = TaskDone })
}

func reviewerResumed(start State) State {
	return with(start, func(s *State) {
		s.Tasks[0].Wait = ""
		s.AgentWaiters = nil
		s.Runs = append(s.Runs, run(4, Reviewer, cReviewer, 1))
		s.Owed = []Owed{{Effect: 6, Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Entry: 1}}
		s.LastEffect = 7
	})
}

func resumedReviewerEffects() []Effect {
	owe := oweReviewer()
	owe.ID = 6
	owe.Owe.FromAgentWait = true
	return []Effect{
		{ID: 5, Kind: EffectClose, Close: core.Close{Kind: "start", Subject: "LEG-7/a/4/reviewer/agent-wait", Episode: 1, Outcome: core.Started}},
		owe,
		openStep(7, reviewerSubject, 6),
	}
}

func olderLegacyReviewer() State {
	return with(waitsForReviewer(busyReviewer(WaitAgent)), func(s *State) {
		s.AgentWaiters = append([]AgentWaiter{{Generation: 3, Task: "m", Place: 1, Role: Reviewer,
			Claim: cReviewer, ClaimAgent: cReviewer, Since: 100}}, s.AgentWaiters...)
	})
}

// reviewerEnd is the end, with result, of task a's reviewer run of entry 1, its completion's record
// rec-review, at the head its decision names (h2), the work returning to returnedTo (0 for none).
func reviewerEnd(id core.EffectID, result string, returnedTo int64) Effect {
	return stepEnd(id, StepRecord{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer, Entry: 1, Result: result,
		ReturnedTo: returnedTo, Record: "rec-review", Commit: "h2"})
}

func openStep(id core.EffectID, subject string, episode int64) Effect {
	return Effect{ID: id, Kind: EffectOpen, Open: core.Open{Kind: ObligationStep, Subject: subject, Episode: episode, Owner: owner, WorkLimit: core.DeliverBound}}
}

func openNotice(id core.EffectID, issue, task string, episode int64) Effect {
	return Effect{ID: id, Kind: EffectOpen, Open: core.Open{Kind: ObligationNotice, Subject: core.WorkflowNoticeSubject(issue, task), Episode: episode, Owner: owner, WorkLimit: core.NoticeBound}}
}

func closeStep(id core.EffectID, subject string, episode int64, outcome core.Outcome) Effect {
	return Effect{ID: id, Kind: EffectClose, Close: core.Close{Kind: ObligationStep, Subject: subject, Episode: episode, Outcome: outcome}}
}

func mootStep(id core.EffectID, subject string, episode int64, by core.Withdrawal) Effect {
	return Effect{ID: id, Kind: EffectMoot, Moot: core.Moot{Kind: ObligationStep, Subject: subject, Episode: episode, By: by}}
}

func refuse(id core.EffectID, status int64, code, words string) Effect {
	return Effect{ID: id, Kind: EffectRefuse, Refuse: Refusal{Status: status, Code: code, Words: words}}
}

func refused(s State, id core.EffectID) State {
	return with(s, func(s *State) { s.LastEffect = id })
}

func spent(s State, id core.EffectID, r Report) State {
	return with(s, func(s *State) {
		s.Applied = append(s.Applied, Applied{Key: r.Key, Report: r.Body})
		s.LastEffect = id
	})
}

// staleTester is task a at testing on the tester's second entry, its first still served.
func staleTester() State {
	return with(atTesting(), func(s *State) {
		back := run(2, Implementer, cImplementer, 2)
		back.MovedBack = true
		s.Runs = []Run{run(1, Planner, cPlanner, 1), run(2, Implementer, cImplementer, 1), back,
			run(3, Tester, cTester, 1), run(3, Tester, cTester, 2)}
	})
}

// atReviewing is task a at its reviewing step, the reviewer's row holding decision at head.
func atReviewing(decision, head string) State {
	return with(atTesting(), func(s *State) {
		s.Tasks[0].At = 4
		s.Runs = append(s.Runs, run(4, Reviewer, cReviewer, 1))
		s.Rows = append(s.Rows, testedRow(150), Row{Task: "a", Place: 4, Role: Reviewer, Decision: ReviewDecision{State: decision, Head: head}})
		s.PullRequest.Repo, s.PullRequest.Number, s.PullRequest.MergeState = "o/r", 7, MergeStateClean
	})
}

func reviewerReport() Report {
	return Report{Key: "reviewer", Claim: cReviewer, Role: Reviewer, Task: "a", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Summary: "reviewed", Body: reviewBody, Write: WriteWritten, Record: "rec-review", Version: 1, Session: "s-reviewer"}
}

// reviewedAt is the reviewer's completion reporting commit, which its decision's head may differ from.
func reviewedAt(commit string) Report {
	r := reviewerReport()
	r.Key, r.Commit = "reviewer-"+commit, commit
	return r
}

func reviewedRow(decision, head string) Row {
	return Row{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer, Commit: "h2", Summary: "reviewed", Record: "rec-review",
		Version: 1, Report: reviewBody, Session: "s-reviewer", Completed: 200, Decision: ReviewDecision{State: decision, Head: head}}
}

func reviewHandoff() Handoff {
	return Handoff{Word: "review", Version: 1, Role: Reviewer, Session: "s-reviewer", Head: "h2", Summary: "reviewed", Body: reviewBody}
}

// atImplementing is task a at its implementing step, the implementer's first entry given.
func atImplementing(pr PullRequest) State {
	return with(atTesting(), func(s *State) {
		s.PullRequest = pr
		s.Tasks[0].At = 2
		s.Runs = s.Runs[:2]
		s.Rows = []Row{plannedRow()}
	})
}

func implementerReport() Report {
	return Report{Key: "implementer", Claim: cImplementer, Role: Implementer, Task: "a", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Summary: "implemented", Body: implBody, Write: WriteWritten, Record: "rec-impl", Version: 1, Session: "s-impl"}
}

func implementerRow(at core.Time) Row {
	return Row{Task: "a", Place: 2, Role: Implementer, Claim: cImplementer, Commit: "h2", Summary: "implemented",
		Record: "rec-impl", Version: 1, Report: implBody, Session: "s-impl", Completed: at}
}

// auditing is task b of LEG-7, whose first step runs as step by a role the deployment defines, with
// no step of the type implementation before it.
func auditing() State {
	return with(atTesting(), func(s *State) {
		s.Tasks = []Task{{ID: "b", At: 1, State: TaskRunning, Line: []LineStep{
			{Phase: StepPhase, Role: "auditor", Claim: cAuditor},
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		}}}
		s.Runs = []Run{{Task: "b", Place: 1, Role: "auditor", Claim: cAuditor, Entry: 1, Given: true}}
		s.Rows = nil
	})
}

func auditorReport(verdict string) Report {
	return Report{Key: "auditor-" + verdict, Claim: cAuditor, Role: "auditor", Task: "b", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: verdict, Summary: "audited"}
}

// atRetro is task a at its retro, the implementer's second entry given there.
func atRetro() State {
	return with(atReviewing(DecisionApproved, "h2"), func(s *State) {
		s.Tasks[0].At = 5
		s.Runs = append(s.Runs, run(5, Implementer, cImplementer, 2))
		s.Rows[len(s.Rows)-1] = reviewedRow(DecisionApproved, "h2")
	})
}

func retroReport(rating int64, reason string) Report {
	return Report{Key: "retro", Claim: cImplementer, Role: Implementer, Task: "a", Generation: 3, Serving: 3, Entry: 2,
		Commit: "h2", Summary: "retro", Rating: rating, Reason: reason, MustRate: true}
}

// mergedAtRetro is atRetro with the task's pull request, acme/widgets#12, already merged as the
// issue's own.
func mergedAtRetro() State {
	return with(atRetro(), func(s *State) {
		s.PullRequest.State, s.PullRequest.Repo, s.PullRequest.Number = PullRequestMerged, "acme/widgets", 12
	})
}

// retroOwesMerger is start once the rated retro's completion at 300 moved the task into merging and
// owed the merger its task.
func retroOwesMerger(start State) State {
	return with(start, func(s *State) {
		s.Applied = []Applied{{Key: "retro"}}
		s.Rows = append(s.Rows, Row{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Commit: "h2", Summary: "retro",
			Completed: 300, Rating: 4, Reason: "fit"})
		s.MovedAt = 300
		s.Tasks[0].At = 6
		s.Runs = append(s.Runs, run(6, Merger, cMerger, 1))
		s.Owed = []Owed{{Effect: 1, Claim: cMerger, Task: "a", Place: 6, Role: Merger, Entry: 1}}
		s.LastEffect = 6
	})
}

func retroOwesMergerEffects() []Effect {
	return []Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cMerger, Role: Merger, Task: "a", Place: 6, Phase: Merging, Entry: 1,
		Report: Handoff{Role: Implementer, Head: "h2", Summary: "retro"}}}, openStep(2, "LEG-7/a/6/merger/1", 1),
		finished(3, "a", 5, Implementer, Retro, "retro", ""),
		{ID: 4, Kind: EffectTellCloseHolds, Merge: PullRequestKey{Repo: "acme/widgets", Number: 12}},
		stepEnd(5, StepRecord{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Entry: 2, Result: ResultPassed, Commit: "h2"}),
		{ID: 6, Kind: EffectRateRetro, Step: StepRecord{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Entry: 2,
			Rating: 4, Reason: "fit"}}}
}

// verifying is task a merged, its issue waiting in verifying for the merger's completion.
func verifying() State {
	return with(atRetro(), func(s *State) {
		s.Tasks[0].At = 6
		s.Tasks[0].State = TaskVerifying
		s.MergerOwed = true
		s.PullRequest.State = PullRequestMerged
		s.Runs = append(s.Runs, run(6, Merger, cMerger, 1))
	})
}

func mergerReport() Report {
	return Report{Key: "merger", Claim: cMerger, Role: Merger, Task: "a", Generation: 3, Serving: 3, Entry: 1, Commit: "m1", Summary: "merged"}
}

func sequences() []sequence {
	// offLine is task a of LEG-7 at its implementing step under a plan whose later version took the
	// tester's step 3 off the line, the tester's run of step 3 under the earlier version given and
	// unreported; offLineFail is that run's fail, naming returnTo.
	offLine := State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h2"},
		MovedAt:     100,
		Tasks: []Task{{ID: "a", At: 1, State: TaskRunning, Line: []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
			{Phase: Reviewing, Role: Reviewer, Claim: cReviewer},
		}}},
		Runs: []Run{run(1, Implementer, cImplementer, 1), {Task: "a", Place: 3, Role: Tester, Claim: cTester, Entry: 1, Given: true, Phase: Testing}},
	}
	offLineFail := func(returnTo int64) Report {
		return testerReport(func(r *Report) {
			r.Key = fmt.Sprintf("tester-off-line-%d", returnTo)
			r.Verdict, r.Summary, r.Body, r.ReturnTo = VerdictFail, "tests fail", failBody, returnTo
		})
	}
	stale := testerReport(func(r *Report) { r.Commit = "h1" })
	staleWords := "LEG-7 handed the tester phase testing again: this completion is of entry 1, which is 1 behind the entry 2 the phase is on, and this completion is at commit h1 while the pull request the record holds is at head h2; nothing was recorded. " + staleInstruction
	const staleSubject = "LEG-7/a/3/tester/2"
	oweStale := func(id core.EffectID) Effect {
		return Effect{ID: id, Kind: EffectOweEntry, Owe: Owe{Claim: cTester, Role: Tester, Task: "a", Place: 3, Phase: Testing, Entry: 2}}
	}
	changed := testerReport(func(r *Report) { r.Body = `{"head":"h2","verdict":"pass","note":"again"}` })
	reused := testerReport(func(r *Report) { r.Key = "tester-pass-reused"; r.Write = WriteKeyReused })
	retryWords := "the same completion of LEG-7 was sent again with another report: the daemon holds the first call's report under this completion's key, and a retry sends that report again; nothing was recorded"
	oldRun := testerReport(func(r *Report) { r.Key = "tester-old-run"; r.Serving = 2 })
	other := testerReport(func(r *Report) { r.Key = "tester-2"; r.Claim = "LEG-7/tester-2" })
	stoppedReason := "task a of LEG-7 was stopped by LEG-1/architect: the plan changed"
	stopped := with(atTesting(), func(s *State) { s.Tasks[0].State = TaskStopped; s.Tasks[0].StoppedReason = stoppedReason })
	fail := testerReport(func(r *Report) {
		r.Key = "tester-fail"
		r.Verdict = VerdictFail
		r.Summary = "tests fail"
		r.Body = failBody
	})
	failedRow := func(at core.Time) Row {
		row := testedRow(at)
		row.Verdict, row.Summary, row.Report = VerdictFail, "tests fail", failBody
		return row
	}
	sentBack := func(s *State, at core.Time) {
		s.Applied = []Applied{{Key: "tester-fail", Report: failBody}}
		s.MovedAt = at
		s.Tasks[0].At = 2
		s.Tasks[0].Pass = 1
		back := run(2, Implementer, cImplementer, 2)
		back.MovedBack = true
		s.Runs = []Run{run(1, Planner, cPlanner, 1), run(2, Implementer, cImplementer, 1), back, run(3, Tester, cTester, 1)}
		s.Rows = []Row{plannedRow(), {Task: "a", Place: 2, Role: Implementer, Claim: cImplementer}, failedRow(at)}
		s.Owed = []Owed{{Effect: 1, Claim: cImplementer, Task: "a", Place: 2, Role: Implementer, Entry: 2}}
		s.LastEffect = 4
	}
	// leftOwed is atTesting with the implementer's task of its first entry still owed, its delivery
	// never applied.
	leftOwed := with(atTesting(), func(s *State) {
		s.Owed = []Owed{{Effect: 1, Claim: cImplementer, Task: "a", Place: 2, Role: Implementer, Entry: 1}}
		s.LastEffect = 1
	})
	const stoppedBWords = "task b of LEG-7 was stopped: step 1 (auditor) failed and no earlier step of the type implementation can take the work"
	stoppedB := func(start State, last core.EffectID) State {
		return with(start, func(s *State) {
			s.Applied = []Applied{{Key: "auditor-fail"}}
			s.MovedAt = 200
			s.Tasks[0].State = TaskStopped
			s.Tasks[0].StoppedReason = "step 1 (auditor) failed and no earlier step of the type implementation can take the work"
			s.Rows = []Row{{Task: "b", Place: 1, Role: "auditor", Claim: cAuditor, Commit: "h2", Verdict: VerdictFail, Summary: "audited", Completed: 200}}
			s.LastEffect = last
		})
	}
	// auditingOwed is auditing with task b's implementer task still owed, its delivery never applied.
	auditingOwed := with(auditing(), func(s *State) {
		s.Owed = []Owed{{Effect: 1, Claim: cImplementer, Task: "b", Place: 2, Role: Implementer, Entry: 1}}
		s.LastEffect = 1
	})
	// reviewingOwed is task a at reviewing after an approval of the head, the reviewer's task still
	// owed: its delivery is applied after the reviewer's report.
	reviewingOwed := with(atReviewing(DecisionApproved, "h2"), func(s *State) {
		s.Owed = []Owed{{Effect: 1, Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Entry: 1}}
		s.LastEffect = 1
	})
	returnAt := func(n int64) Report {
		return testerReport(func(r *Report) {
			r.Key = "tester-fail-to"
			r.Verdict, r.Summary, r.Body, r.ReturnTo = VerdictFail, "tests fail", failBody, n
		})
	}
	noBody := testerReport(func(r *Report) {
		r.Key = "tester-no-report"
		r.Body = ""
		r.Write = WriteNone
		r.Record = ""
		r.Version = 0
	})
	mergerWithBody := mergerReport()
	mergerWithBody.Key, mergerWithBody.Body = "merger-body", "{}"
	mergingTask := with(verifying(), func(s *State) {
		s.Tasks[0].State = TaskRunning
		s.MergerOwed = false
		s.PullRequest.State = PullRequestOpen
	})
	leftReviewer := with(atReviewing("", ""), func(s *State) {
		s.Tasks[0].At = 2
		back := run(2, Implementer, cImplementer, 2)
		back.MovedBack = true
		s.Runs = []Run{run(1, Planner, cPlanner, 1), run(2, Implementer, cImplementer, 1), back, run(3, Tester, cTester, 1), run(4, Reviewer, cReviewer, 1)}
		s.Rows = s.Rows[:3]
	})
	architectReport := Report{Key: "architect", Claim: owner, Role: Architect, Task: "a", Generation: 3, Serving: 3}
	atHead := testerReport(func(r *Report) { r.Key = "tester-behind-at-head" })
	unraised := testerReport(func(r *Report) { r.Key = "tester-unraised"; r.Entry = 3 })
	noTask := testerReport(func(r *Report) { r.Key = "tester-no-task"; r.Task = "z" })
	notTaken := testerReport(func(r *Report) { r.Write = WriteFailed })
	failedInputs := testerReport(func(r *Report) { r.Key = "tester-failed-inputs"; r.FailedTasks = []string{"b"} })
	lastStep := with(atTesting(), func(s *State) {
		s.Tasks = []Task{{ID: "c", At: 2, State: TaskRunning, Line: []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
			{Phase: Testing, Role: Tester, Claim: cTester},
		}}}
		s.Runs = []Run{{Task: "c", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1, Given: true},
			{Task: "c", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Given: true}}
		s.Rows = nil
	})
	lastPass := testerReport(func(r *Report) { r.Key = "tester-last"; r.Task = "c" })
	// toAccept is task d of LEG-7 at its testing step, its owner's acceptance after it.
	toAccept := with(atTesting(), func(s *State) {
		s.Tasks = []Task{{ID: "d", At: 1, State: TaskRunning, Line: []LineStep{
			{Phase: Testing, Role: Tester, Claim: cTester},
			{Phase: Accepting, Role: Architect, Claim: owner},
		}}}
		s.Runs = []Run{{Task: "d", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Given: true}}
		s.Rows = nil
	})
	acceptPass := testerReport(func(r *Report) { r.Key = "tester-accept"; r.Task = "d" })
	// twoTasks is atTesting with task b done, the tester's run of entry 1 on b before its run of entry
	// 2 on task a.
	bTester := Run{Task: "b", Place: 3, Role: Tester, Claim: cTester, Entry: 1, Given: true}
	twoTasks := with(atTesting(), func(s *State) {
		s.Tasks = append(s.Tasks, Task{ID: "b", Line: line(), At: 6, State: TaskDone})
		s.Runs = []Run{run(1, Planner, cPlanner, 1), run(2, Implementer, cImplementer, 1), run(3, Tester, cTester, 2), bTester}
	})
	unnamedLatest := testerReport(func(r *Report) { r.Key = "tester-unnamed-latest"; r.Task = ""; r.Entry = 2 })

	return []sequence{
		{
			name:    "a taken report owes the next step's task carrying the report, and its delivery closes the wait",
			control: "owe_task carries no report body (enter leaves Owe.Report.Body empty); and Delivered closes no obligation",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, testerPass()), afterTesterPass(), reviewerOwed(1)},
				{NewDelivered(250, 1), with(afterTesterPass(), func(s *State) { s.Owed = nil; s.LastEffect = 5 }),
					[]Effect{closeStep(5, reviewerSubject, 1, core.Delivered)}},
			},
		},
		{
			name:    "after a generation clear a role's new entry rises above the highest entry the record holds for it",
			control: "a new entry rises above the role's runs of the generation alone",
			start:   with(atTesting(), func(s *State) { s.Entries = []RoleEntry{{Role: Reviewer, Entry: 3}} }),
			steps: []step{
				{NewReport(200, testerPass()), with(afterTesterPass(), func(s *State) {
					s.Entries = []RoleEntry{{Role: Reviewer, Entry: 3}}
					s.Runs[3].Entry = 4
					s.Owed[0].Entry = 4
				}), func() []Effect {
					owed := reviewerOwed(1)
					owed[0].Owe.Entry = 4
					owed[1].Open.Subject = "LEG-7/a/4/reviewer/4"
					return owed
				}()},
			},
		},
		{
			name:    "the same report sent again is already recorded",
			control: "rule 1 removed: an applied key is judged again",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, testerPass()), afterTesterPass(), reviewerOwed(1)},
				{NewReport(300, testerPass()), afterTesterPass(), nil},
			},
		},
		{
			name:    "a changed retry is refused and owes nothing",
			control: "rule 1 compares the key alone, so a changed body is answered as already recorded",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, testerPass()), afterTesterPass(), reviewerOwed(1)},
				{NewReport(300, changed), refused(afterTesterPass(), 5), []Effect{refuse(5, 409, "HANDOFF_RETRY_CHANGED", retryWords)}},
				{NewReport(400, reused), refused(afterTesterPass(), 6), []Effect{refuse(6, 409, "HANDOFF_RETRY_CHANGED", retryWords)}},
			},
		},
		{
			name: "a stale entry owes the current entry's task at every refusal, as the engine re-sends it, marked as a re-send while its wait stands, and opens its wait once",
			control: "the stale-entry branch emits the refusal alone; or, at the second event, owe_entry is not sent again " +
				"while Owed still holds that claim's task of the entry; or it opens a second wait; or the re-send is not marked",
			start: staleTester(),
			steps: []step{
				{NewReport(200, stale), with(staleTester(), func(s *State) {
					s.Owed = []Owed{{Effect: 1, Claim: cTester, Task: "a", Place: 3, Role: Tester, Entry: 2}}
					s.LastEffect = 3
				}), []Effect{oweStale(1), openStep(2, staleSubject, 1), refuse(3, 409, "HANDOFF_STALE_ENTRY", staleWords)}},
				{NewReport(300, stale), with(staleTester(), func(s *State) {
					s.Owed = []Owed{{Effect: 1, Claim: cTester, Task: "a", Place: 3, Role: Tester, Entry: 2}}
					s.LastEffect = 5
				}), []Effect{func() Effect { e := oweStale(4); e.Owe.Resent = true; return e }(), refuse(5, 409, "HANDOFF_STALE_ENTRY", staleWords)}},
				{NewDelivered(350, 1), refused(staleTester(), 6), []Effect{closeStep(6, staleSubject, 1, core.Delivered)}},
				{NewReport(400, stale), with(staleTester(), func(s *State) {
					s.Owed = []Owed{{Effect: 7, Claim: cTester, Task: "a", Place: 3, Role: Tester, Entry: 2}}
					s.LastEffect = 9
				}), []Effect{oweStale(7), openStep(8, staleSubject, 7), refuse(9, 409, "HANDOFF_STALE_ENTRY", staleWords)}},
			},
		},
		{
			name:    "a behind entry at the head the record holds is taken",
			control: "rule 8c refuses every behind entry, the one at the record's head too",
			start:   staleTester(),
			steps: []step{
				{NewReport(200, atHead), with(staleTester(), func(s *State) {
					s.Applied = []Applied{{Key: atHead.Key, Report: testBody}}
					s.Rows = append(s.Rows, testedRow(200))
					s.MovedAt = 200
					s.Tasks[0].At = 4
					s.Runs = append(s.Runs, run(4, Reviewer, cReviewer, 1))
					s.Owed = []Owed{{Effect: 1, Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Entry: 1}}
					s.LastEffect = 4
				}), []Effect{numbered(oweReviewer(), 1), openStep(2, reviewerSubject, 1),
					finished(3, "a", 3, Tester, Testing, "tests pass", VerdictPass), testerEnd(4, 2, ResultPassed, 0)}},
			},
		},
		{
			name:    "an entry no task carried is refused unspent",
			control: "rule 8b removed, so the entry above the run's is judged as a behind one and taken at the record's head",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, unraised), refused(atTesting(), 1), []Effect{refuse(1, 409, "HANDOFF_STALE_ENTRY",
					"this completion is of entry 3 of phase testing of LEG-7, and the tester's phases row is on entry 1: the daemon raises that entry in the transaction that composes the entry's task, so no task it hands out carries an entry above it. Nothing was recorded; end this turn without completing and tell the architect")}},
			},
		},
		{
			name:    "a report of a stale generation is refused and spent",
			control: "rule 3 compares Generation alone, so a report of an earlier run that the route read now is taken",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, oldRun), spent(atTesting(), 1, oldRun), []Effect{refuse(1, 409, "HANDOFF_STALE_GENERATION",
					"LEG-7 is on generation 3 and this completion is generation 2's; the run it reports is over")}},
				{NewReport(300, oldRun), spent(atTesting(), 1, oldRun), nil},
			},
		},
		{
			name:    "another claim's report on the step is refused unspent",
			control: "rule 7 removed: any claim of the role reports the step",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, other), refused(atTesting(), 1), []Effect{refuse(1, 409, "HANDOFF_NOT_THE_STEPS_WORKER",
					"LEG-7/tester-2 is a claim of the tester of LEG-7, and LEG-7/tester works its step: only that claim's completion reports the step; this completion changed nothing")}},
				{NewReport(300, testerPass()), with(afterTesterPass(), func(s *State) {
					s.Rows[2].Completed = 300
					s.MovedAt = 300
					s.Owed[0].Effect = 2
					s.LastEffect = 5
				}), reviewerOwed(2)},
			},
		},
		{
			name:    "on an issue with no plan rows no claim is held to a step's worker, as the engine reads the role's row of no step",
			control: "rule 7 also holds the task of an issue with no plan rows to its step's worker",
			start:   noPlan(atTesting()),
			steps: []step{
				{NewReport(200, keyed(withTask(other, ""), "tester-2-no-plan")), noPlan(with(afterTesterPass(), func(s *State) {
					s.Applied = []Applied{{Key: "tester-2-no-plan", Report: testBody}}
					s.Rows[2].Claim = "LEG-7/tester-2"
				})), []Effect{
					{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cReviewer, Role: Reviewer, Place: 4, Phase: Reviewing, Entry: 1,
						Report: testHandoff(VerdictPass, "tests pass", testBody)}},
					openStep(2, "LEG-7//4/reviewer/1", 1),
					finished(3, "", 3, Tester, Testing, "tests pass", VerdictPass),
					stepEnd(4, StepRecord{Place: 3, Role: Tester, Claim: "LEG-7/tester-2", Entry: 1, Result: ResultPassed, Record: "rec-test", Commit: "h2"}),
				}},
			},
		},
		{
			name:    "a report that names no task of a plan is read on the task of its claim's run",
			control: "rule 5 reads only the task the report names",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, keyed(withTask(testerPass(), ""), "tester-unnamed")), with(afterTesterPass(), func(s *State) {
					s.Applied = []Applied{{Key: "tester-unnamed", Report: testBody}}
				}), reviewerOwed(1)},
			},
		},
		{
			name:    "a report that names no task is read on the task of its claim's run of the highest entry",
			control: "the scope reads a claim's run of the lowest entry",
			start:   twoTasks,
			steps: []step{
				{NewReport(200, unnamedLatest), with(twoTasks, func(s *State) {
					s.Applied = []Applied{{Key: "tester-unnamed-latest", Report: testBody}}
					s.Rows = append(s.Rows, testedRow(200))
					s.MovedAt = 200
					s.Tasks[0].At = 4
					s.Runs = []Run{run(1, Planner, cPlanner, 1), run(2, Implementer, cImplementer, 1), run(3, Tester, cTester, 2),
						run(4, Reviewer, cReviewer, 1), bTester}
					s.Owed = []Owed{{Effect: 1, Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Entry: 1}}
					s.LastEffect = 4
				}), []Effect{numbered(oweReviewer(), 1), openStep(2, reviewerSubject, 1),
					finished(3, "a", 3, Tester, Testing, "tests pass", VerdictPass), testerEnd(4, 2, ResultPassed, 0)}},
			},
		},
		{
			name:    "on an issue with no plan rows a report is read on the issue's one task, whatever task it names",
			control: "rule 5 refuses a task an issue with no plan rows does not hold",
			start:   noPlan(atTesting()),
			steps: []step{
				{NewReport(200, testerPass()), noPlan(afterTesterPass()), []Effect{
					{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cReviewer, Role: Reviewer, Place: 4, Phase: Reviewing, Entry: 1,
						Report: testHandoff(VerdictPass, "tests pass", testBody)}},
					openStep(2, "LEG-7//4/reviewer/1", 1),
					finished(3, "", 3, Tester, Testing, "tests pass", VerdictPass),
					stepEnd(4, StepRecord{Place: 3, Role: Tester, Claim: cTester, Entry: 1, Result: ResultPassed, Record: "rec-test", Commit: "h2"}),
				}},
			},
		},
		{
			name:    "a report naming no task from a claim that runs none is read, for the role's own claim, on the task that merges",
			control: "the scope reads no task that merges for the role's own claim",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, runsNone("tester-3", false)), spent(atTesting(), 1, runsNone("tester-3", false)), []Effect{refuse(1, 409, "HANDOFF_NOT_CURRENT_PHASE",
					"the tester's agent runs no step of any task of the plan of LEG-7, so the completion completes no phase; this completion changed nothing")}},
				{NewReport(300, runsNone("tester-3-own", true)), spent(atTesting(), 2, runsNone("tester-3", false)), []Effect{refuse(2, 409, "HANDOFF_NOT_THE_STEPS_WORKER",
					"LEG-7/tester-3 is a claim of the tester of LEG-7, and LEG-7/tester works its step: only that claim's completion reports the step; this completion changed nothing")}},
			},
		},
		{
			name:    "a report naming no task from a claim that runs none is read on the stopped task whose step is its role's",
			control: "the scope reads no stopped task",
			start:   stopped,
			steps: []step{
				{NewReport(200, runsNone("tester-3", false)), refused(stopped, 1), []Effect{refuse(1, 409, "HANDOFF_NOT_THE_STEPS_WORKER",
					"LEG-7/tester-3 is a claim of the tester of LEG-7, and LEG-7/tester works its step: only that claim's completion reports the step; this completion changed nothing")}},
			},
		},
		{
			name:    "a report of a step its stop ended is refused and tells no one",
			control: "the late branch tells the owner",
			start:   stopped,
			steps: []step{
				{NewReport(200, testerPass()), spent(stopped, 1, testerPass()), []Effect{
					refuse(1, 409, "TASK_STOPPED", "task a of LEG-7 was stopped by LEG-1/architect: the plan changed. Step 3 (tester) has ended. This report moved nothing. dispatch steps --issue LEG-7 shows how that run ended."),
				}},
			},
		},
		{
			name:    "a report of a step held for another cause than its stop stands at no phase: it is refused as of no current phase and moves nothing",
			control: "a held task reads as a stopped one; or a held task stands at no phase the words name",
			start:   with(atTesting(), func(s *State) { s.Tasks[0].State = TaskHeld }),
			steps: []step{
				{NewReport(200, testerPass()), spent(with(atTesting(), func(s *State) { s.Tasks[0].State = TaskHeld }), 1, testerPass()), []Effect{
					refuse(1, 409, "HANDOFF_NOT_CURRENT_PHASE", "the tester does not run phase held of LEG-7; this completion changed nothing"),
				}},
			},
		},
		{
			name:    "a report naming no task from a claim that runs none is read on the held task whose step is its role's",
			control: "the scope reads no held task",
			start:   with(atTesting(), func(s *State) { s.Tasks[0].State = TaskHeld }),
			steps: []step{
				{NewReport(200, runsNone("tester-3", false)), refused(with(atTesting(), func(s *State) { s.Tasks[0].State = TaskHeld }), 1), []Effect{refuse(1, 409, "HANDOFF_NOT_THE_STEPS_WORKER",
					"LEG-7/tester-3 is a claim of the tester of LEG-7, and LEG-7/tester works its step: only that claim's completion reports the step; this completion changed nothing")}},
			},
		},
		{
			name:    "a move into a step whose role the deployment lost stops the task where it stands, telling the owner, and ends the step it left as the move would",
			control: "a move into a lost step owes its role; or the lost stop moves the task to the lost step; or it names no lost role",
			start:   lostAtReview(),
			steps:   []step{{NewReport(200, testerPass()), lostStopped(), lostStop(1, ResultPassed, 0)}},
		},
		{
			name:    "a return into a step whose role the deployment lost stops the task where it stands",
			control: "a return into a lost step owes its role",
			start: with(atTesting(), func(s *State) {
				s.Tasks[0].Line[1].Lost = "step 2 names the role implementer, which the deployment no longer defines"
			}),
			steps: []step{{NewReport(200, returnAt(2)), with(atTesting(), func(s *State) {
				why := "step 2 names the role implementer, which the deployment no longer defines"
				s.Tasks[0].Line[1].Lost = why
				s.Applied = []Applied{{Key: "tester-fail-to", Report: failBody}}
				s.Rows = append(s.Rows, failedRow(200))
				s.MovedAt = 200
				s.Tasks[0].State, s.Tasks[0].StoppedReason = TaskStopped, why
				s.LastEffect = 3
			}), []Effect{{ID: 1, Kind: EffectStop, Notice: Notice{To: owner, Kind: NoticeTaskStopped, Task: "a", Place: 3, Role: Implementer, Phase: Testing,
				Why: "task a of LEG-7 was stopped: step 2 names the role implementer, which the deployment no longer defines"}},
				openNotice(2, "LEG-7", "a", 1), testerEnd(3, 1, ResultFailed, 2)}}},
		},
		{
			name:    "a move into a step whose agent works another task's step waits for the agent: no entry, no run, no task owed",
			control: "a step whose agent is busy is owed its task",
			start:   busyReviewer(""),
			steps:   []step{{NewReport(200, testerPass()), waitsForReviewer(busyReviewer("")), awaitReviewer()}},
		},
		{
			name:    "a move into a step whose agent another task already waits for waits behind it",
			control: "a task that waits for the agent does not hold it",
			start:   busyReviewer(WaitAgent),
			steps:   []step{{NewReport(200, testerPass()), waitsForReviewer(busyReviewer(WaitAgent)), awaitReviewer()}},
		},
		{
			name:    "a busy agent that never becomes available leaves the bounded start obligation open at its work point",
			control: "the busy wait has no bounded start open, or its work point ends it",
			start:   busyReviewer(""),
			steps: []step{
				{NewReport(200, testerPass()), waitsForReviewer(busyReviewer("")), awaitReviewer()},
				{NewWorkPoint(300, "start", "LEG-7/a/4/reviewer/agent-wait", 1), waitsForReviewer(busyReviewer("")), nil},
				{NewAgentAvailable(400, 3), waitsForReviewer(busyReviewer("")), nil},
			},
		},
		{
			name:    "an agent becoming available starts its oldest core-owned waiter once and closes that waiting start",
			control: "a freed agent starts no waiting task, closes no waiting start, or starts it twice",
			start:   freedReviewer(),
			steps: []step{
				{NewAgentAvailable(500, 3), reviewerResumed(freedReviewer()), resumedReviewerEffects()},
				{NewAgentAvailable(600, 3), reviewerResumed(freedReviewer()), nil},
			},
		},
		{
			name:    "a work point starts its freed agent waiter when the run-end event was missed",
			control: "the free start stays waiting at its work point, or starts without closing its original obligation",
			start:   freedReviewer(),
			steps: []step{
				{NewWorkPoint(500, "start", "LEG-7/a/4/reviewer/agent-wait", 1), reviewerResumed(freedReviewer()), resumedReviewerEffects()},
				{NewAgentAvailable(600, 3), reviewerResumed(freedReviewer()), nil},
			},
		},
		{
			name:    "a stopped task whose record cleared its agent wait withdraws the retained start once",
			control: "clearing the record's wait or stopping the task leaves its core-owned obligation open or restarts it",
			start:   with(freedReviewer(), func(s *State) { s.Tasks[0].State, s.Tasks[0].Wait = TaskStopped, "" }),
			steps: []step{
				{NewAgentAvailable(500, 3), with(freedReviewer(), func(s *State) {
					s.Tasks[0].State, s.Tasks[0].Wait = TaskStopped, ""
					s.AgentWaiters = nil
					s.LastEffect = 5
				}), []Effect{{ID: 5, Kind: EffectMoot, Moot: core.Moot{Kind: "start",
					Subject: "LEG-7/a/4/reviewer/agent-wait", Episode: 1, By: core.TaskStopped}}}},
				{NewAgentAvailable(600, 3), with(freedReviewer(), func(s *State) {
					s.Tasks[0].State, s.Tasks[0].Wait = TaskStopped, ""
					s.AgentWaiters = nil
					s.LastEffect = 5
				}), nil},
			},
		},
		{
			name:    "a children-held task moved away from its agent wait withdraws the superseded start",
			control: "the children hold hides the task's replacement and leaves the old start open",
			start: with(freedReviewer(), func(s *State) {
				s.Tasks[0].At, s.Tasks[0].Wait, s.Tasks[0].AgentHeldByChildren = 3, "", true
				s.AgentWaiters[0].ChildrenHeld = true
			}),
			steps: []step{{NewAgentAvailable(500, 3), with(freedReviewer(), func(s *State) {
				s.Tasks[0].At, s.Tasks[0].Wait, s.Tasks[0].AgentHeldByChildren = 3, "", true
				s.AgentWaiters = nil
				s.LastEffect = 5
			}), []Effect{{ID: 5, Kind: EffectMoot, Moot: core.Moot{Kind: "start",
				Subject: "LEG-7/a/4/reviewer/agent-wait", Episode: 1, By: core.EntrySuperseded}}}}},
		},
		{
			name:    "a changed waiting claim withdraws the start rather than starting under the old claim",
			control: "the hand-on starts an agent wait whose claim has changed",
			start:   with(freedReviewer(), func(s *State) { s.Tasks[0].Line[3].Claim = "LEG-7/new-reviewer" }),
			steps: []step{{NewAgentAvailable(500, 3), with(freedReviewer(), func(s *State) {
				s.Tasks[0].Line[3].Claim = "LEG-7/new-reviewer"
				s.AgentWaiters = nil
				s.LastEffect = 5
			}), []Effect{{ID: 5, Kind: EffectMoot, Moot: core.Moot{Kind: "start",
				Subject: "LEG-7/a/4/reviewer/agent-wait", Episode: 1, By: core.NoLongerWanted}}}}},
		},
		{
			name:    "an older legacy waiter prevents a core-owned waiter overtaking it",
			control: "the hand-on ignores an earlier legacy waiter",
			start:   olderLegacyReviewer(),
			steps:   []step{{NewAgentAvailable(500, 3), olderLegacyReviewer(), nil}},
		},
		{
			name:    "an older legacy waiter on the same planned agent blocks a different claim",
			control: "the hand-on matches only the claim and ignores the shared planned agent",
			start: with(olderLegacyReviewer(), func(s *State) {
				s.AgentWaiters[0].Claim, s.AgentWaiters[0].ClaimAgent = "LEG-7/other", "other"
				s.AgentWaiters[0].Agent, s.AgentWaiters[1].Agent = "shared", "shared"
				s.AgentWaiters[1].ClaimAgent = "reviewer"
				s.Tasks[0].Line[3].Agent, s.Tasks[0].Line[3].ClaimAgent = "shared", "reviewer"
				s.Tasks[1].Line[0].Agent, s.Tasks[1].Line[0].ClaimAgent, s.Tasks[1].Line[0].Claim = "shared", "other", "LEG-7/other"
			}),
			steps: []step{{NewAgentAvailable(500, 3), with(olderLegacyReviewer(), func(s *State) {
				s.AgentWaiters[0].Claim, s.AgentWaiters[0].ClaimAgent = "LEG-7/other", "other"
				s.AgentWaiters[0].Agent, s.AgentWaiters[1].Agent = "shared", "shared"
				s.AgentWaiters[1].ClaimAgent = "reviewer"
				s.Tasks[0].Line[3].Agent, s.Tasks[0].Line[3].ClaimAgent = "shared", "reviewer"
				s.Tasks[1].Line[0].Agent, s.Tasks[1].Line[0].ClaimAgent, s.Tasks[1].Line[0].Claim = "shared", "other", "LEG-7/other"
			}), nil}},
		},
		{
			name:    "the authoritative running-step snapshot can hold an agent whose task is not otherwise running",
			control: "the hand-on ignores a held running step in the record's snapshot",
			start: with(freedReviewer(), func(s *State) {
				s.RunningAgentsKnown = true
				s.RunningAgents = []AgentOccupant{{Task: "m", ClaimAgent: cReviewer}}
			}),
			steps: []step{{NewAgentAvailable(500, 3), with(freedReviewer(), func(s *State) {
				s.RunningAgentsKnown = true
				s.RunningAgents = []AgentOccupant{{Task: "m", ClaimAgent: cReviewer}}
			}), nil}},
		},
		{
			name:    "an empty authoritative running-step snapshot frees the agent even if a task's stale standing looks running",
			control: "the hand-on treats task standing as a running step after the record says none",
			start: with(freedReviewer(), func(s *State) {
				s.RunningAgentsKnown = true
				s.Tasks[1].State = TaskRunning
			}),
			steps: []step{{NewAgentAvailable(500, 3), with(reviewerResumed(freedReviewer()), func(s *State) {
				s.RunningAgentsKnown = true
				s.Tasks[1].State = TaskRunning
				s.RunningAgents = []AgentOccupant{{Task: "a", ClaimAgent: cReviewer}}
			}), resumedReviewerEffects()}},
		},
		{
			name:    "a parent held before a retro beside its merge still reserves its implementation agent",
			control: "the fallback running-step read ignores the held retro beside the merge",
			start: with(freedReviewer(), func(s *State) {
				s.Tasks[0].Line[3].Agent = "shared"
				s.AgentWaiters[0].Agent = "shared"
				s.Tasks[1] = Task{ID: "m", At: 2, State: TaskHeldForChildren, Line: []LineStep{
					{Phase: Implementing, Role: Implementer, Claim: "LEG-7/other", Agent: "shared", Implements: true},
					{Phase: Merging, Role: Merger, Claim: cMerger},
				}}
			}),
			steps: []step{{NewAgentAvailable(500, 3), with(freedReviewer(), func(s *State) {
				s.Tasks[0].Line[3].Agent = "shared"
				s.AgentWaiters[0].Agent = "shared"
				s.Tasks[1] = Task{ID: "m", At: 2, State: TaskHeldForChildren, Line: []LineStep{
					{Phase: Implementing, Role: Implementer, Claim: "LEG-7/other", Agent: "shared", Implements: true},
					{Phase: Merging, Role: Merger, Claim: cMerger},
				}}
			}), nil}},
		},
		{
			name:    "the oldest core-owned waiter starts first and holds the shared agent against the next waiter",
			control: "a hand-on starts both waiters for one agent, or starts the later waiter first",
			start: with(freedReviewer(), func(s *State) {
				s.Tasks = append(s.Tasks, Task{ID: "n", At: 1, State: TaskRunning, Wait: WaitAgent,
					Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}}})
				s.AgentWaiters = append(s.AgentWaiters, AgentWaiter{Generation: 3, Task: "n", Place: 1, Role: Reviewer,
					Claim: cReviewer, ClaimAgent: cReviewer, Since: 250, Episode: 5,
					Start: Owe{Claim: cReviewer, Task: "n", Place: 1, Role: Reviewer, Phase: Reviewing}})
				s.LastEffect = 6
			}),
			steps: []step{{NewAgentAvailable(500, 3), with(freedReviewer(), func(s *State) {
				s.Tasks[0].Wait = ""
				s.Tasks = append(s.Tasks, Task{ID: "n", At: 1, State: TaskRunning, Wait: WaitAgent,
					Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}}})
				s.AgentWaiters = []AgentWaiter{{Generation: 3, Task: "n", Place: 1, Role: Reviewer,
					Claim: cReviewer, ClaimAgent: cReviewer, Since: 250, Episode: 5,
					Start: Owe{Claim: cReviewer, Task: "n", Place: 1, Role: Reviewer, Phase: Reviewing}}}
				s.Runs = append(s.Runs, run(4, Reviewer, cReviewer, 1))
				s.Owed = []Owed{{Effect: 8, Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Entry: 1}}
				s.LastEffect = 9
			}), []Effect{
				{ID: 7, Kind: EffectClose, Close: core.Close{Kind: "start", Subject: "LEG-7/a/4/reviewer/agent-wait", Episode: 1, Outcome: core.Started}},
				{ID: 8, Kind: EffectOweTask, Owe: Owe{Claim: cReviewer, Role: Reviewer, Task: "a", Place: 4, Phase: Reviewing,
					Entry: 1, Report: testHandoff(VerdictPass, "tests pass", testBody), FromAgentWait: true}},
				openStep(9, reviewerSubject, 8),
			}}},
		},
		{
			name:    "a work point for another start cannot release this agent wait",
			control: "the core ignores the work point's complete obligation identity",
			start:   freedReviewer(),
			steps:   []step{{NewWorkPoint(500, "start", "LEG-7/other/4/reviewer/agent-wait", 1), freedReviewer(), nil}},
		},
		{
			name:    "a legacy waiter held by children does not block a later core-owned waiter",
			control: "the hand-on treats a children-held waiter as occupying the agent",
			start: with(olderLegacyReviewer(), func(s *State) {
				s.Tasks[1].AgentHeldByChildren = true
				s.AgentWaiters[0].ChildrenHeld = true
			}),
			steps: []step{{NewAgentAvailable(500, 3), with(olderLegacyReviewer(), func(s *State) {
				s.Tasks[1].AgentHeldByChildren = true
				s.AgentWaiters = []AgentWaiter{{Generation: 3, Task: "m", Place: 1, Role: Reviewer,
					Claim: cReviewer, ClaimAgent: cReviewer, Since: 100, ChildrenHeld: true}}
				s.Tasks[0].Wait = ""
				s.Runs = append(s.Runs, run(4, Reviewer, cReviewer, 1))
				s.Owed = []Owed{{Effect: 6, Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Entry: 1}}
				s.LastEffect = 7
			}), resumedReviewerEffects()}},
		},
		{
			name:    "a project pause withdraws the retained start of an agent wait without starting it",
			control: "a project pause leaves the waiting start open",
			start:   freedReviewer(),
			steps: []step{{NewAgentWaitsWithdrawn(500, 3, core.ProjectPause), with(freedReviewer(), func(s *State) {
				s.AgentWaiters = nil
				s.LastEffect = 5
			}), []Effect{{ID: 5, Kind: EffectMoot, Moot: core.Moot{Kind: "start",
				Subject: "LEG-7/a/4/reviewer/agent-wait", Episode: 1, By: core.ProjectPause}}}}},
		},
		{
			name:    "a wait left by an earlier generation is withdrawn and never started in the new generation",
			control: "the reconciliation starts an old generation's wait or forgets its withdrawal",
			start:   with(freedReviewer(), func(s *State) { s.Generation = 4 }),
			steps: []step{
				{NewAgentAvailable(500, 4), with(freedReviewer(), func(s *State) {
					s.Generation = 4
					s.AgentWaiters = nil
					s.LastEffect = 5
				}), []Effect{{ID: 5, Kind: EffectMoot, Moot: core.Moot{Kind: "start",
					Subject: "LEG-7/a/4/reviewer/agent-wait", Episode: 1, By: core.RunEnd}}}},
				{NewAgentAvailable(600, 4), with(freedReviewer(), func(s *State) {
					s.Generation = 4
					s.AgentWaiters = nil
					s.LastEffect = 5
				}), nil},
			},
		},
		{
			name:    "a stale generation's run-end event cannot start the current generation's waiter",
			control: "the hand-on ignores the event's generation",
			start:   freedReviewer(),
			steps:   []step{{NewAgentAvailable(500, 2), freedReviewer(), nil}},
		},
		{
			name:    "a person's review decision made while its agent was busy survives the eventual start",
			control: "starting a waited reviewer clears a person's decision",
			start: with(freedReviewer(), func(s *State) {
				s.Rows = append(s.Rows, Row{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer,
					Decision: ReviewDecision{State: DecisionApproved, Head: "h2", Person: true}})
			}),
			steps: []step{{NewAgentAvailable(500, 3), with(reviewerResumed(freedReviewer()), func(s *State) {
				s.Rows = append(s.Rows, Row{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer,
					Decision: ReviewDecision{State: DecisionApproved, Head: "h2", Person: true}})
			}), resumedReviewerEffects()}},
		},
		{
			name:    "a review App decision made while its agent was busy is not a decision of the start",
			control: "starting a waited reviewer keeps a review App decision",
			start: with(freedReviewer(), func(s *State) {
				s.Rows = append(s.Rows, Row{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer,
					Decision: ReviewDecision{State: DecisionApproved, Head: "h2"}})
			}),
			steps: []step{{NewAgentAvailable(500, 3), with(reviewerResumed(freedReviewer()), func(s *State) {
				s.Rows = append(s.Rows, Row{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer})
			}), resumedReviewerEffects()}},
		},
		{
			name:    "a restart between events keeps every record and owed task",
			control: "Restart drops Owed",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, testerPass()), afterTesterPass(), reviewerOwed(1)},
				{NewRestart(250), afterTesterPass(), nil},
				{NewReport(300, testerPass()), afterTesterPass(), nil},
				{NewDelivered(350, 1), with(afterTesterPass(), func(s *State) { s.Owed = nil; s.LastEffect = 5 }),
					[]Effect{closeStep(5, reviewerSubject, 1, core.Delivered)}},
			},
		},
		{
			name: "an owed task's work point changes nothing: its wait stays open until its delivery closes it",
			control: "a work point closes the owed task's wait; and, separately, a work point sends the owed task again " +
				"under a new effect",
			start: atTesting(),
			steps: []step{
				{NewReport(200, testerPass()), afterTesterPass(), reviewerOwed(1)},
				{NewWorkPoint(300, ObligationStep, reviewerSubject, 1), afterTesterPass(), nil},
				{NewDelivered(350, 1), with(afterTesterPass(), func(s *State) { s.Owed = nil; s.LastEffect = 5 }),
					[]Effect{closeStep(5, reviewerSubject, 1, core.Delivered)}},
			},
		},
		{
			name:    "a work point of a wait no longer open, or of a stop's notice, changes nothing",
			control: "the core tells the owner at a work point (a notice to Owner)",
			start:   afterTesterPass(),
			steps: []step{
				{NewDelivered(250, 1), with(afterTesterPass(), func(s *State) { s.Owed = nil; s.LastEffect = 5 }),
					[]Effect{closeStep(5, reviewerSubject, 1, core.Delivered)}},
				{NewWorkPoint(300, ObligationStep, reviewerSubject, 1), with(afterTesterPass(), func(s *State) { s.Owed = nil; s.LastEffect = 5 }), nil},
				{NewWorkPoint(400, ObligationNotice, core.WorkflowNoticeSubject("LEG-7", "b"), 9), with(afterTesterPass(), func(s *State) { s.Owed = nil; s.LastEffect = 5 }), nil},
			},
		},
		{
			name:    "a tester's fail returns the work to the implementer, moved back, carrying the report",
			control: "a return enters its place with MovedBack false",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, fail), with(atTesting(), func(s *State) { sentBack(s, 200) }), []Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{
					Claim: cImplementer, Role: Implementer, Task: "a", Place: 2, Phase: Implementing, Entry: 2, MovedBack: true,
					Report: testHandoff(VerdictFail, "tests fail", failBody)}}, openStep(2, "LEG-7/a/2/implementer/2", 1),
					finished(3, "a", 3, Tester, Testing, "tests fail", VerdictFail), testerEnd(4, 1, ResultFailed, 2)}},
			},
		},
		{
			name:    "a place entered again withdraws its older entry's task still owed, as superseded",
			control: "enter keeps the older entry's owed task (no moot)",
			start:   leftOwed,
			steps: []step{
				{NewReport(200, fail), with(leftOwed, func(s *State) {
					sentBack(s, 200)
					s.Owed = []Owed{{Effect: 3, Claim: cImplementer, Task: "a", Place: 2, Role: Implementer, Entry: 2}}
					s.LastEffect = 6
				}), []Effect{
					mootStep(2, "LEG-7/a/2/implementer/1", 1, core.EntrySuperseded),
					{ID: 3, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 2, Phase: Implementing,
						Entry: 2, MovedBack: true, Report: testHandoff(VerdictFail, "tests fail", failBody)}},
					openStep(4, "LEG-7/a/2/implementer/2", 3),
					finished(5, "a", 3, Tester, Testing, "tests fail", VerdictFail),
					testerEnd(6, 1, ResultFailed, 2),
				}},
			},
		},
		{
			name:    "a fail naming a returnTo below 0 is refused unspent and changes nothing",
			control: "the returnTo guard removed (Step panics on the line index, or returns the work nowhere)",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, testerReport(func(r *Report) {
					r.Key, r.Verdict, r.Summary, r.Body, r.ReturnTo = "tester-back", VerdictFail, "tests fail", failBody, -1
				})), refused(atTesting(), 1), []Effect{refuse(1, 400, "INVALID_RETURN_TO",
					"returnTo is -1, and it names a step of the task by its place, 1 for its first; nothing was recorded")}},
			},
		},
		{
			name:    "a fail naming returnTo 0 names no step and returns to the first earlier step that implements",
			control: "the returnTo guard refuses 0, or 0 is read as a place to return to",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, func() Report { r := fail; r.ReturnTo = 0; return r }()), with(atTesting(), func(s *State) { sentBack(s, 200) }),
					[]Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 2, Phase: Implementing,
						Entry: 2, MovedBack: true, Report: testHandoff(VerdictFail, "tests fail", failBody)}}, openStep(2, "LEG-7/a/2/implementer/2", 1),
						finished(3, "a", 3, Tester, Testing, "tests fail", VerdictFail), testerEnd(4, 1, ResultFailed, 2)}},
			},
		},
		{
			name:    "a fail that names an earlier step returns there, and one that names no earlier step is refused and spent",
			control: "rule 13 takes a returnTo equal to the step that failed",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, returnAt(3)), spent(atTesting(), 1, returnAt(3)), []Effect{refuse(1, 409, "RETURN_REFUSED",
					"returnTo is 3, and step 3 (tester) of task a of LEG-7 is not before step 3 (tester), the step that failed; send the fail again naming an earlier step, or without returnTo; this report moved nothing")}},
			},
		},
		{
			name: "a fail of a run whose step a later plan took off its task's line is read at the phase its start recorded: " +
				"a returnTo names no step to return from, and the fail without one is recorded on the role's row of the step it ran and moves nothing",
			control: "rule 9 reads a run off its task's line at the phase the task stands in; or a role its task gives no place reads no entry; " +
				"or the step record of a report of an ended run names the place of the role's row",
			start: offLine,
			steps: []step{
				{NewReport(200, offLineFail(1)), spent(offLine, 1, offLineFail(1)), []Effect{refuse(1, 409, "RETURN_REFUSED",
					"returnTo is 1, and task a of LEG-7 has no step that runs as testing now (its steps are implementer reviewer), so this fail names no step of the task to return to; send the fail again without returnTo; this report moved nothing")}},
				{NewReport(300, offLineFail(0)), with(spent(offLine, 1, offLineFail(1)), func(s *State) {
					s.Applied = []Applied{{Key: "tester-off-line-0", Report: failBody}, {Key: "tester-off-line-1", Report: failBody}}
					s.Rows = []Row{{Task: "a", Place: 3, Role: Tester, Claim: cTester, Commit: "h2", Verdict: VerdictFail, Summary: "tests fail",
						Record: "rec-test", Version: 1, Report: failBody, Session: "s-tester", Completed: 300}}
					s.MovedAt = 300
					s.LastEffect = 2
				}), []Effect{{ID: 2, Kind: EffectReportStep, Step: StepRecord{Task: "a", Place: 3, Role: Tester, Claim: cTester, Entry: 1, Record: "rec-test"}}}},
			},
		},
		{
			name:    "a fail of a run whose place a later plan gave another role is read at the phase its start recorded, not at the place's new phase",
			control: "rule 9 reads the phase of the run's place on the line before the phase its start recorded",
			start:   with(offLine, func(s *State) { s.Runs[1].Place = 2 }),
			steps: []step{
				{NewReport(200, offLineFail(1)), spent(with(offLine, func(s *State) { s.Runs[1].Place = 2 }), 1, offLineFail(1)), []Effect{refuse(1, 409, "RETURN_REFUSED",
					"returnTo is 1, and task a of LEG-7 has no step that runs as testing now (its steps are implementer reviewer), so this fail names no step of the task to return to; send the fail again without returnTo; this report moved nothing")}},
			},
		},
		{
			name:    "a fail that names a step past the task's last is refused, and one naming the first step returns there",
			control: "rule 13 counts the retro and the merge among the task's steps, so returnTo 5 names the retro and is judged not before",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, keyed(returnAt(5), "tester-fail-past")), spent(atTesting(), 1, keyed(returnAt(5), "tester-fail-past")), []Effect{refuse(1, 409, "RETURN_REFUSED",
					"returnTo is 5, and task a of LEG-7 has steps 1 to 4, so it names no step of the task whose step 3 (tester) failed; send the fail again naming an earlier step of that task, or without returnTo; this report moved nothing")}},
				{NewReport(300, returnAt(1)), with(spent(atTesting(), 1, keyed(returnAt(5), "tester-fail-past")), func(s *State) {
					s.Applied = append(s.Applied, Applied{Key: "tester-fail-to", Report: failBody})
					s.MovedAt = 300
					s.Tasks[0].At = 1
					s.Tasks[0].Pass = 1
					back := run(1, Planner, cPlanner, 2)
					back.MovedBack = true
					s.Runs = []Run{run(1, Planner, cPlanner, 1), back, run(2, Implementer, cImplementer, 1), run(3, Tester, cTester, 1)}
					s.Rows = []Row{{Task: "a", Place: 1, Role: Planner, Claim: cPlanner}, implementedRow(), failedRow(300)}
					s.Owed = []Owed{{Effect: 2, Claim: cPlanner, Task: "a", Place: 1, Role: Planner, Entry: 2}}
					s.LastEffect = 5
				}), []Effect{{ID: 2, Kind: EffectOweTask, Owe: Owe{Claim: cPlanner, Role: Planner, Task: "a", Place: 1, Phase: Planning,
					Entry: 2, MovedBack: true, Report: testHandoff(VerdictFail, "tests fail", failBody)}}, openStep(3, "LEG-7/a/1/planner/2", 2),
					finished(4, "a", 3, Tester, Testing, "tests fail", VerdictFail), testerEnd(5, 1, ResultFailed, 1)}},
			},
		},
		{
			name:    "a fail naming a returnTo on an issue with no plan rows is refused: it has no step to name",
			control: "rule 13 reads the steps of the default line of an issue with no plan rows",
			start:   noPlan(atTesting()),
			steps: []step{
				{NewReport(200, withTask(returnAt(1), "")), spent(noPlan(atTesting()), 1, withTask(returnAt(1), "")), []Effect{refuse(1, 409, "RETURN_REFUSED",
					"returnTo is 1, and LEG-7 has no plan of tasks in Legion's record, so it has no step to name; send the fail again without returnTo; this report moved nothing")}},
			},
		},
		{
			name:    "a fail with no step of the type implementation before it stops the task and tells the owner",
			control: "the return's search for a step that implements reads the places after the failed step too",
			start:   auditing(),
			steps: []step{
				{NewReport(200, auditorReport(VerdictFail)), stoppedB(auditing(), 3), []Effect{
					{ID: 1, Kind: EffectStop, Notice: Notice{To: owner, Kind: NoticeTaskStopped, Task: "b", Place: 1, Why: stoppedBWords}},
					openNotice(2, "LEG-7", "b", 1),
					stepEnd(3, StepRecord{Task: "b", Place: 1, Role: "auditor", Claim: cAuditor, Entry: 1, Result: ResultFailed, Commit: "h2"}),
				}},
			},
		},
		{
			name:    "a fail that stops its task withdraws what the task is still owed, as stopped",
			control: "a stop keeps the task's owed tasks (no moot)",
			start:   auditingOwed,
			steps: []step{
				{NewReport(200, auditorReport(VerdictFail)), with(stoppedB(auditingOwed, 5), func(s *State) { s.Owed = nil }), []Effect{
					mootStep(2, "LEG-7/b/2/implementer/1", 1, core.TaskStopped),
					{ID: 3, Kind: EffectStop, Notice: Notice{To: owner, Kind: NoticeTaskStopped, Task: "b", Place: 1, Why: stoppedBWords}},
					openNotice(4, "LEG-7", "b", 3),
					stepEnd(5, StepRecord{Task: "b", Place: 1, Role: "auditor", Claim: cAuditor, Entry: 1, Result: ResultFailed, Commit: "h2"}),
				}},
			},
		},
		{
			name:    "a completion its phase needs a report for and carries none is refused unspent",
			control: "rule 15 removed: a phase that ends with a handoff record takes a completion with no report",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, noBody), refused(atTesting(), 1), []Effect{refuse(1, 400, "HANDOFF_REPORT_REQUIRED",
					"the tester's completion of phase testing of LEG-7 carries no report, and the completion of that phase carries its test handoff report as one JSON object in report; nothing was recorded")}},
			},
		},
		{
			name:    "a report on a phase that ends with no handoff record is refused unspent",
			control: "rule 15 refuses an unexpected report only on a phase that ends with a handoff record, so the merger's report is taken",
			start:   mergingTask,
			steps: []step{
				{NewReport(200, mergerWithBody), refused(mergingTask, 1), []Effect{refuse(1, 400, "HANDOFF_REPORT_UNEXPECTED",
					"the merger's completion of phase merging of LEG-7 carries a report, and only the completion of a phase that ends with a handoff record, by the role that writes it, carries one; send it again without report; nothing was recorded")}},
			},
		},
		{
			name:    "the reviewer's completion after an approval of the pull request's head moves on to the retro",
			control: "reviewing's two branches swapped: an approval returns the work and a request for changes moves on",
			start:   atReviewing(DecisionApproved, "h2"),
			steps: []step{
				{NewReport(200, reviewerReport()), with(atReviewing(DecisionApproved, "h2"), func(s *State) {
					s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
					s.Rows[3] = reviewedRow(DecisionApproved, "h2")
					s.MovedAt = 200
					s.Tasks[0].At = 5
					s.Runs = append(s.Runs, run(5, Implementer, cImplementer, 2))
					s.Owed = []Owed{{Effect: 1, Claim: cImplementer, Task: "a", Place: 5, Role: Implementer, Entry: 2}}
					s.LastEffect = 4
				}), []Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 5, Phase: Retro,
					Entry: 2, Report: reviewHandoff()}}, openStep(2, "LEG-7/a/5/implementer/2", 1),
					finished(3, "a", 4, Reviewer, Reviewing, "reviewed", ""), reviewerEnd(4, ResultPassed, 0)}},
			},
		},
		{
			name:    "a report taken before its task's delivery is applied closes that wait as advanced, and the late delivery changes nothing",
			control: "a taken report leaves its own run's owed task open (no close)",
			start:   reviewingOwed,
			steps: []step{
				{NewReport(200, reviewerReport()), with(reviewingOwed, func(s *State) {
					s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
					s.Rows[3] = reviewedRow(DecisionApproved, "h2")
					s.MovedAt = 200
					s.Tasks[0].At = 5
					s.Runs = append(s.Runs, run(5, Implementer, cImplementer, 2))
					s.Owed = []Owed{{Effect: 3, Claim: cImplementer, Task: "a", Place: 5, Role: Implementer, Entry: 2}}
					s.LastEffect = 6
				}), []Effect{
					closeStep(2, reviewerSubject, 1, core.Advanced),
					{ID: 3, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 5, Phase: Retro,
						Entry: 2, Report: reviewHandoff()}},
					openStep(4, "LEG-7/a/5/implementer/2", 3),
					finished(5, "a", 4, Reviewer, Reviewing, "reviewed", ""),
					reviewerEnd(6, ResultPassed, 0),
				}},
				{NewDelivered(250, 1), with(reviewingOwed, func(s *State) {
					s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
					s.Rows[3] = reviewedRow(DecisionApproved, "h2")
					s.MovedAt = 200
					s.Tasks[0].At = 5
					s.Runs = append(s.Runs, run(5, Implementer, cImplementer, 2))
					s.Owed = []Owed{{Effect: 3, Claim: cImplementer, Task: "a", Place: 5, Role: Implementer, Entry: 2}}
					s.LastEffect = 6
				}), nil},
			},
		},
		{
			name:    "a review's approval ends its step at the head the decision names, not the commit the completion reported",
			control: "a reviewing move ends its run at the completion's commit, not the decision's head",
			start:   atReviewing(DecisionApproved, "h2"),
			steps: []step{
				{NewReport(200, reviewedAt("h1")), with(atReviewing(DecisionApproved, "h2"), func(s *State) {
					s.Applied = []Applied{{Key: "reviewer-h1", Report: reviewBody}}
					row := reviewedRow(DecisionApproved, "h2")
					row.Commit = "h1"
					s.Rows[3] = row
					s.MovedAt = 200
					s.Tasks[0].At = 5
					s.Runs = append(s.Runs, run(5, Implementer, cImplementer, 2))
					s.Owed = []Owed{{Effect: 1, Claim: cImplementer, Task: "a", Place: 5, Role: Implementer, Entry: 2}}
					s.LastEffect = 4
				}), []Effect{
					{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 5, Phase: Retro,
						Entry: 2, Report: Handoff{Word: "review", Version: 1, Role: Reviewer, Session: "s-reviewer", Head: "h1",
							Summary: "reviewed", Body: reviewBody}}},
					openStep(2, "LEG-7/a/5/implementer/2", 1),
					finished(3, "a", 4, Reviewer, Reviewing, "reviewed", ""),
					reviewerEnd(4, ResultPassed, 0),
				}},
			},
		},
		{
			name:    "the reviewer's completion after an approval of another head tells the owner the round is stuck",
			control: "an approval stands whatever head it was given at (approvalStands reads no head)",
			start:   atReviewing(DecisionApproved, "h1"),
			steps: []step{
				{NewReport(200, reviewerReport()), with(atReviewing(DecisionApproved, "h1"), func(s *State) {
					s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
					s.Rows[3] = reviewedRow(DecisionApproved, "h1")
					s.MovedAt = 200
					s.LastEffect = 1
				}), []Effect{{ID: 1, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeReviewStuck, Task: "a", Place: 4,
					Why:     "the reviewer approved h1 on pull request o/r#7, which does not approve head h2: a push since may have changed code, so only an APPROVE of h2 or a REQUEST_CHANGES ends the round",
					Summary: byCompletion, Topic: "notifications.role." + cReviewer}}}},
			},
		},
		{
			name:    "the reviewer's completion with no decision tells the owner the round is stuck",
			control: "a completed round with no decision is open, as one not yet completed is",
			start:   atReviewing("", ""),
			steps: []step{
				{NewReport(200, reviewerReport()), with(atReviewing("", ""), func(s *State) {
					s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
					s.Rows[3] = reviewedRow("", "")
					s.MovedAt = 200
					s.LastEffect = 1
				}), []Effect{{ID: 1, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeReviewStuck, Task: "a", Place: 4,
					Why:     undecidedPrefix + "h2" + undecidedSuffix,
					Summary: byCompletion, Topic: "notifications.role." + cReviewer}}}},
			},
		},
		{
			name:    "the reviewer's completion after a request for changes returns the work to the implementer",
			control: "a request for changes moves on as an approval does",
			start:   atReviewing(DecisionChangesRequested, "h2"),
			steps: []step{
				{NewReport(200, reviewerReport()), with(atReviewing(DecisionChangesRequested, "h2"), func(s *State) {
					s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
					s.MovedAt = 200
					s.Tasks[0].At = 2
					s.Tasks[0].Pass, s.Tasks[0].Rounds = 1, 1
					back := run(2, Implementer, cImplementer, 2)
					back.MovedBack = true
					s.Runs = []Run{run(1, Planner, cPlanner, 1), run(2, Implementer, cImplementer, 1), back, run(3, Tester, cTester, 1), run(4, Reviewer, cReviewer, 1)}
					s.Rows = []Row{plannedRow(), {Task: "a", Place: 2, Role: Implementer, Claim: cImplementer}, testedRow(150), reviewedRow(DecisionChangesRequested, "h2")}
					s.Owed = []Owed{{Effect: 1, Claim: cImplementer, Task: "a", Place: 2, Role: Implementer, Entry: 2}}
					s.LastEffect = 4
				}), []Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 2, Phase: Implementing,
					Entry: 2, MovedBack: true, Report: reviewHandoff()}}, openStep(2, "LEG-7/a/2/implementer/2", 1),
					finished(3, "a", 4, Reviewer, Reviewing, "reviewed", ""), reviewerEnd(4, ResultFailed, 2)}},
			},
		},
		{
			name:    "the implementer's completion on an open pull request moves on to testing",
			control: "the implementer's completion moves nothing on an open pull request (the guard reads merged alone)",
			start:   atImplementing(PullRequest{State: PullRequestOpen, Head: "h2"}),
			steps: []step{
				{NewReport(200, implementerReport()), with(atImplementing(PullRequest{State: PullRequestOpen, Head: "h2"}), func(s *State) {
					s.Applied = []Applied{{Key: "implementer", Report: implBody}}
					s.Rows = append(s.Rows, implementerRow(200))
					s.MovedAt = 200
					s.Tasks[0].At = 3
					s.Runs = append(s.Runs, run(3, Tester, cTester, 1))
					s.Owed = []Owed{{Effect: 1, Claim: cTester, Task: "a", Place: 3, Role: Tester, Entry: 1}}
					s.LastEffect = 4
				}), []Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cTester, Role: Tester, Task: "a", Place: 3, Phase: Testing, Entry: 1,
					Report: Handoff{Word: "implement", Version: 1, Role: Implementer, Session: "s-impl", Head: "h2", Summary: "implemented", Body: implBody}}},
					openStep(2, "LEG-7/a/3/tester/1", 1), finished(3, "a", 2, Implementer, Implementing, "implemented", ""),
					stepEnd(4, StepRecord{Task: "a", Place: 2, Role: Implementer, Claim: cImplementer, Entry: 1, Result: ResultPassed,
						Record: "rec-impl", Commit: "h2"})}},
			},
		},
		{
			name:    "the implementer's completion with no pull request recorded moves nothing",
			control: "the implementer's completion moves on with no pull request recorded",
			start:   atImplementing(PullRequest{}),
			steps: []step{
				{NewReport(200, implementerReport()), with(atImplementing(PullRequest{}), func(s *State) {
					s.Applied = []Applied{{Key: "implementer", Report: implBody}}
					s.Rows = append(s.Rows, implementerRow(200))
					s.MovedAt = 200
				}), nil},
			},
		},
		{
			name:    "a report of a phase the daemon moved the task on from is recorded and moves nothing",
			control: "rule 10 refuses every report that is not current (the left phase never read)",
			start:   leftReviewer,
			steps: []step{
				{NewReport(200, reviewerReport()), with(leftReviewer, func(s *State) {
					s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
					s.Rows = append(s.Rows, reviewedRow("", ""))
					s.MovedAt = 200
					s.LastEffect = 1
				}), []Effect{{ID: 1, Kind: EffectReportStep, Step: StepRecord{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer,
					Entry: 1, Record: "rec-review"}}}},
			},
		},
		{
			name:    "a report of a phase the task left, from a role that already completed it, is refused and spent",
			control: "the left phase's test of an unreported run ignores the row's completion",
			start:   afterTesterPass(),
			steps: []step{
				{NewReport(300, testerReport(func(r *Report) { r.Key = "tester-again" })),
					with(afterTesterPass(), func(s *State) {
						s.Applied = []Applied{{Key: "tester-again", Report: testBody}, {Key: "tester-pass", Report: testBody}}
						s.LastEffect = 5
					}),
					[]Effect{refuse(5, 409, "HANDOFF_NOT_CURRENT_PHASE", "the tester does not run phase reviewing of LEG-7; this completion changed nothing")}},
			},
		},
		{
			name:    "the merger's completion at verifying is recorded and ends the wait for it",
			control: "a recorded report of a left phase keeps MergerOwed",
			start:   verifying(),
			steps: []step{
				{NewReport(200, mergerReport()), mergedOnce(), []Effect{judgeClose(1)}},
			},
		},
		{
			name:    "the retro's completion with no rating from a caller that must rate is refused unspent, and its rated completion moves on",
			control: "rule 16 does not read MustRate, so the unrated completion is taken",
			start:   atRetro(),
			steps: []step{
				{NewReport(200, retroReport(0, "")), refused(atRetro(), 1), []Effect{refuse(1, 400, "PLAN_RATING_REQUIRED",
					"this completion of phase retro of LEG-7 carries no rating of the plan, and the completion that ends the retro rates it: rate the plan the issue ran from 1 (the plan cost the work) to 5 (the plan fit the work) in planRating, say why in planReason, and send it again; nothing was recorded")}},
				{NewReport(300, retroReport(4, "fit")), with(atRetro(), func(s *State) {
					s.Applied = []Applied{{Key: "retro"}}
					s.Rows = append(s.Rows, Row{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Commit: "h2", Summary: "retro",
						Completed: 300, Rating: 4, Reason: "fit"})
					s.MovedAt = 300
					s.Tasks[0].At = 6
					s.Runs = append(s.Runs, run(6, Merger, cMerger, 1))
					s.Owed = []Owed{{Effect: 2, Claim: cMerger, Task: "a", Place: 6, Role: Merger, Entry: 1}}
					s.LastEffect = 6
				}), []Effect{{ID: 2, Kind: EffectOweTask, Owe: Owe{Claim: cMerger, Role: Merger, Task: "a", Place: 6, Phase: Merging, Entry: 1,
					Report: Handoff{Role: Implementer, Head: "h2", Summary: "retro"}}}, openStep(3, "LEG-7/a/6/merger/1", 2),
					finished(4, "a", 5, Implementer, Retro, "retro", ""),
					stepEnd(5, StepRecord{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Entry: 2, Result: ResultPassed, Commit: "h2"}),
					{ID: 6, Kind: EffectRateRetro, Step: StepRecord{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Entry: 2,
						Rating: 4, Reason: "fit"}}}},
			},
		},
		{
			name:    "the retro's completion moves into merging over a pull request already merged as the issue's own, and the issue enters verifying with no merger owed",
			control: "a move into merging owes the merger over a merge already made",
			start:   mergedAtRetro(),
			steps: []step{
				{NewReport(300, retroReport(4, "fit")), with(mergedAtRetro(), func(s *State) {
					s.Applied = []Applied{{Key: "retro"}}
					s.Rows = append(s.Rows, Row{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Commit: "h2", Summary: "retro",
						Completed: 300, Rating: 4, Reason: "fit"})
					s.MovedAt = 300
					s.Tasks[0].At, s.Tasks[0].State = 6, TaskVerifying
					s.LastEffect = 4
				}), []Effect{finished(1, "a", 5, Implementer, Retro, "retro", ""),
					{ID: 2, Kind: EffectTakeMerge, Step: StepRecord{Task: "a", Place: 6, Role: Merger, Claim: cMerger}, Merge: PullRequestKey{Repo: "acme/widgets", Number: 12}},
					stepEnd(3, StepRecord{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Entry: 2, Result: ResultPassed, Commit: "h2"}),
					{ID: 4, Kind: EffectRateRetro, Step: StepRecord{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Entry: 2,
						Rating: 4, Reason: "fit"}}}},
			},
		},
		{
			name:    "a merge already made taken at the move into merging owes the merger's completion where a merger's run given its task stands at the merge",
			control: "the take of a merge already made never owes the merger's completion",
			start:   with(mergedAtRetro(), func(s *State) { s.Runs = append(s.Runs, run(6, Merger, cMerger, 1)) }),
			steps: []step{
				{NewReport(300, retroReport(4, "fit")), with(mergedAtRetro(), func(s *State) {
					s.Runs = append(s.Runs, run(6, Merger, cMerger, 1))
					s.Applied = []Applied{{Key: "retro"}}
					s.Rows = append(s.Rows, Row{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Commit: "h2", Summary: "retro",
						Completed: 300, Rating: 4, Reason: "fit"})
					s.MovedAt = 300
					s.Tasks[0].At, s.Tasks[0].State = 6, TaskVerifying
					s.MergerOwed = true
					s.LastEffect = 4
				}), []Effect{finished(1, "a", 5, Implementer, Retro, "retro", ""),
					{ID: 2, Kind: EffectTakeMerge, Step: StepRecord{Task: "a", Place: 6, Role: Merger, Claim: cMerger}, Merge: PullRequestKey{Repo: "acme/widgets", Number: 12}},
					stepEnd(3, StepRecord{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Entry: 2, Result: ResultPassed, Commit: "h2"}),
					{ID: 4, Kind: EffectRateRetro, Step: StepRecord{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Entry: 2,
						Rating: 4, Reason: "fit"}}}},
			},
		},
		{
			name:    "a move into merging over a merge already made owes the merger where the issue's set holds the close, and has the owner told what holds it",
			control: "the take of a merge already made reads no hold of the issue's set; or the move that owes the merger tells no hold of the close",
			start:   with(mergedAtRetro(), func(s *State) { s.CloseHeld = true }),
			steps: []step{
				{NewReport(300, retroReport(4, "fit")), retroOwesMerger(with(mergedAtRetro(), func(s *State) { s.CloseHeld = true })), retroOwesMergerEffects()},
			},
		},
		{
			name:    "a move into merging over a merge into another issue's branch starts no merger and takes nothing: the task stands at its merge",
			control: "a merge into another issue's branch is taken as the issue's own; or a move into merging over a merge into another issue's branch owes the merger",
			start:   with(mergedAtRetro(), func(s *State) { s.PullRequest.MergedIntoIssueBase = true }),
			steps: []step{
				{NewReport(300, retroReport(4, "fit")), with(mergedAtRetro(), func(s *State) {
					s.PullRequest.MergedIntoIssueBase = true
					s.Applied = []Applied{{Key: "retro"}}
					s.Rows = append(s.Rows, Row{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Commit: "h2", Summary: "retro",
						Completed: 300, Rating: 4, Reason: "fit"})
					s.MovedAt = 300
					s.Tasks[0].At = 6
					s.LastEffect = 3
				}), []Effect{finished(1, "a", 5, Implementer, Retro, "retro", ""),
					stepEnd(2, StepRecord{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Entry: 2, Result: ResultPassed, Commit: "h2"}),
					{ID: 3, Kind: EffectRateRetro, Step: StepRecord{Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Entry: 2,
						Rating: 4, Reason: "fit"}}}},
			},
		},
		{
			name:    "a rating on a completion that does not end the retro is refused unspent",
			control: "rule 16's refusal of a rating on a completion that does not end the retro removed",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, testerReport(func(r *Report) { r.Rating, r.Reason = 4, "fit" })), refused(atTesting(), 1), []Effect{refuse(1, 400, "PLAN_RATING_UNEXPECTED",
					"this completion of phase testing of LEG-7 names planRating or planReason, and only the completion that ends the retro rates the plan; send it again without both, and nothing was recorded")}},
			},
		},
		{
			name:    "a lingering tree's report is refused and spent",
			control: "rule 11 removed",
			start:   with(atTesting(), func(s *State) { s.Lingers = true }),
			steps: []step{
				{NewReport(200, testerPass()), spent(with(atTesting(), func(s *State) { s.Lingers = true }), 1, testerPass()), []Effect{refuse(1, 409, "TREE_LINGERING",
					"the tree LEG-1 is lingering after it left the workflow, so the tester's completion of phase testing of LEG-7 changed nothing")}},
			},
		},
		{
			name:    "the architect's completion is refused and spent",
			control: "rule 4 removed",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, architectReport), spent(atTesting(), 1, architectReport), []Effect{refuse(1, 409, "ACCEPTANCE_IS_SIGN_OFF",
					"the architect accepts LEG-7 with sign_off, not handoff_complete; this completion changed nothing")}},
			},
		},
		{
			name:    "a report of a task that passed its own steps is refused and spent",
			control: "rule 6 removed",
			start:   with(atTesting(), func(s *State) { s.Tasks[0].State = TaskPassed }),
			steps: []step{
				{NewReport(200, testerPass()), spent(with(atTesting(), func(s *State) { s.Tasks[0].State = TaskPassed }), 1, testerPass()), []Effect{refuse(1, 409, "HANDOFF_NOT_CURRENT_PHASE",
					"Task a of LEG-7 passed its own steps and waits for attestation. This completion changed nothing.")}},
			},
		},
		{
			name:    "a report of no task of the plan is refused and spent",
			control: "rule 5 answers with the words of a task that passed its steps",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, noTask), spent(atTesting(), 1, noTask), []Effect{refuse(1, 409, "HANDOFF_NOT_CURRENT_PHASE",
					"the tester's agent runs no step of any task of the plan of LEG-7, so the completion completes no phase; this completion changed nothing")}},
			},
		},
		{
			name:    "a report whose record Dispatch did not take is refused unspent, and the same completion applies once it is",
			control: "rule 2 spends the refusal, so the completion sent again is already recorded",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, notTaken), refused(atTesting(), 1), []Effect{refuse(1, 502, "DISPATCH_WRITE_FAILED",
					"Dispatch did not take the handoff record of this completion of LEG-7; send the same completion again; nothing was recorded")}},
				{NewReport(300, testerPass()), with(afterTesterPass(), func(s *State) {
					s.Rows[2].Completed = 300
					s.MovedAt = 300
					s.Owed[0].Effect = 2
					s.LastEffect = 5
				}), reviewerOwed(2)},
			},
		},
		{
			name:    "failed inputs on a plan that attests none are refused unspent",
			control: "rule 14 removed",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, failedInputs), refused(atTesting(), 1), []Effect{refuse(1, 409, "FAILED_TASKS_UNEXPECTED",
					"this completion attests no current inputs; nothing was recorded")}},
			},
		},
		{
			name:    "the last step's pass finishes a task with no retro or merge",
			control: "moving on past the last place leaves the task running",
			start:   lastStep,
			steps: []step{
				{NewReport(200, lastPass), with(lastStep, func(s *State) {
					s.Applied = []Applied{{Key: "tester-last", Report: testBody}}
					row := testedRow(200)
					row.Task, row.Place = "c", 2
					s.Rows = []Row{row}
					s.MovedAt = 200
					s.Tasks[0].State = TaskDone
					s.LastEffect = 2
				}), []Effect{finished(1, "c", 2, Tester, Testing, "tests pass", VerdictPass),
					stepEnd(2, StepRecord{Task: "c", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Result: ResultPassed,
						Record: "rec-test", Commit: "h2"})}},
			},
		},
		{
			name:    "a move into accepting raises no entry and owes the architect no task: the phase-finished notice hands it the acceptance",
			control: "enter owes the architect a task at accepting as at any other step",
			start:   toAccept,
			steps: []step{
				{NewReport(200, acceptPass), with(toAccept, func(s *State) {
					s.Applied = []Applied{{Key: "tester-accept", Report: testBody}}
					row := testedRow(200)
					row.Task, row.Place = "d", 1
					s.Rows = []Row{row}
					s.MovedAt = 200
					s.Tasks[0].At = 2
					s.Runs = append(s.Runs, Run{Task: "d", Place: 2, Role: Architect, Claim: owner})
					s.LastEffect = 2
				}), []Effect{finished(1, "d", 1, Tester, Testing, "tests pass", VerdictPass),
					stepEnd(2, StepRecord{Task: "d", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Result: ResultPassed,
						Record: "rec-test", Commit: "h2"})}},
			},
		},
	}
}

func numbered(e Effect, id core.EffectID) Effect {
	e.ID = id
	return e
}

func keyed(r Report, key string) Report {
	r.Key = key
	return r
}

// runsNone is the tester's report under key from LEG-7/tester-3, a claim that runs no step, naming
// no task; own says whether that claim is the role's own.
func runsNone(key string, own bool) Report {
	r := testerPass()
	r.Key, r.Claim, r.Task, r.OwnClaim = key, "LEG-7/tester-3", "", own
	return r
}

func withTask(r Report, task string) Report {
	r.Task = task
	return r
}

// noPlan is s as an issue with no plan rows holds it: its one task, its runs and its rows of task "".
func noPlan(s State) State {
	return with(s, func(s *State) {
		for i := range s.Tasks {
			s.Tasks[i].ID = ""
		}
		for i := range s.Runs {
			s.Runs[i].Task = ""
		}
		for i := range s.Rows {
			s.Rows[i].Task = ""
		}
		for i := range s.Owed {
			s.Owed[i].Task = ""
		}
	})
}

func unread(r Report) Report {
	r.GitHubUnread = true
	return r
}
