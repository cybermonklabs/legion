package workflow

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// The owner's sign-off as an event of the core (EventSignOff): the sign_off route judges a sign-off
// by this judgement on a state it loads read-only before it writes in Dispatch (SignOffJudgement),
// and the fact applies the same Step, so one rule decides the sign-off.

// SignOffHeadCheckPending asks the shell to apply the fact so the core can
// queue a head comparison without writing an acceptance to Dispatch.
const SignOffHeadCheckPending = "SIGNOFF_HEAD_CHECK_PENDING"

// signOff judges the owner's acceptance. A refusal can ask for a head comparison
// without changing the acceptance. An accepted report completes the existing row
// and lets the attestation settle advance the task.
func signOff(s State, at core.Time, task, head string) (State, []Effect) {
	st := &stepping{s: s, at: at}
	code, words, ti := signOffJudged(s, task, head)
	if code != "" {
		if code == SignOffHeadCheckPending {
			st.readForward(s.Tasks[ti], head)
		}
		return st.refuse(409, code, words)
	}
	t := s.Tasks[ti]
	if place := rerunAcceptance(t); place != 0 {
		step, _ := stepAt(t, place)
		if t.JoinedHead != t.PullHead {
			t.JoinedHead = head
		}
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
		st.closeOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == place && o.Role == step.Role }, core.Advanced)
		st.rerunPassed(ti, place, StepRecord{Task: t.ID, Place: place, Role: step.Role, Claim: claimOf(s, t, place), Commit: head})
		return st.s, st.effects
	}
	st.s.Rows = putRow(st.s.Rows, signedOffRow(s, t, at))
	st.settleAttestations()
	return st.s, st.effects
}

// SignOffJudgement is the judgement of the owner's sign-off of task, "" where the call names none,
// on s. It returns the accepted task, or the task whose join blocks sign-off along with the refusal.
// The route uses the same judgement as the sign_off event, including the exact head of a rerun.
func SignOffJudgement(s State, task, head string) (*Refusal, string) {
	code, words, ti := signOffJudged(s, task, head)
	switch code {
	case "":
		return nil, s.Tasks[ti].ID
	case signOffJoinWaiting:
		return &Refusal{Status: 409, Code: code, Words: words}, s.Tasks[ti].ID
	}
	return &Refusal{Status: 409, Code: code, Words: words}, ""
}

// signedOffRow is the acceptance's row of t signed off at at: the row as s holds it, completed at
// at where it holds no completion.
func signedOffRow(s State, t Task, at core.Time) Row {
	step, _ := stepAt(t, t.At)
	row := rowAt(s.Rows, t.ID, t.At, step.Role)
	if row.Completed == 0 {
		row.Completed = at
	}
	return row
}

// signOffJudged is the judgement of the owner's sign-off of task, "" where the call names none, in
// the engine's order: a refusal's code and words, or "" and the index of the task the sign-off
// accepts. First the issue's wait on its open children (WAITING_ON_CHILDREN, where the issue
// stands in awaiting_children); then the task (signOffTaskOf); then a task whose step waits for the
// join of its needs (SIGNOFF_JOIN_WAITING: the move would clear the wait, so the merge and the retro
// would start on a branch that never took the needs' work; LEGION, 2026-12-19 11:10:53Z); then the
// first hold on the acceptance (acceptanceHoldOf).
func signOffJudged(s State, task, head string) (code, words string, ti int) {
	if issueStanding(s) == AwaitingChildren {
		return waitingOnChildren, signOffWaitingWords(s.Issue, waitOwner(s), s.OpenChildren), 0
	}
	ti, code, words = signOffTaskOf(s, task)
	if code != "" {
		return code, words, 0
	}
	if t := s.Tasks[ti]; t.Wait == WaitJoin {
		return signOffJoinWaiting, signOffJoinWaitingWords(t.ID, s.Issue), ti
	}
	if code, names, holds := acceptanceHoldOf(s); holds {
		return code, signOffHoldWords(code, s.Issue, names, heldAcceptanceBack(s.Tasks[ti])), ti
	}
	if t := s.Tasks[ti]; rerunAcceptance(t) != 0 {
		if head == "" {
			return "SIGNOFF_HEAD_REQUIRED", "name the head you accepted; this sign-off changed nothing", ti
		}
		if forwardDue(t, head) {
			return SignOffHeadCheckPending, "Legion is checking whether the accepted head carries to the current head; nothing was recorded. Retry sign_off with the same head once the comparison answers.", ti
		}
		if !carriedTo(t, head) {
			return "SIGNOFF_HEAD_MOVED", fmt.Sprintf("task %s now stands at head %s, not the head %s you accepted; this sign-off changed nothing", t.ID, t.PullHead, head), ti
		}
	}
	return "", "", ti
}

func rerunAcceptance(t Task) int64 {
	if standing(t) == Merging && len(t.Reruns) != 0 && rerunWaits(t, t.Reruns[0]) {
		if step, _ := stepAt(t, t.Reruns[0]); step.Phase == Accepting {
			return t.Reruns[0]
		}
	}
	return 0
}

// signOffTaskOf is the task a sign-off of task acts on, "" where the call names none, as the
// engine's actScope finds it: its index, or the refusal's code and words. A named task of a run
// with no plan rows (the loader's one task with no id), a named task the plan does not hold, or one
// that stands elsewhere: TASK_NOT_AT_PHASE; no named task and none at the acceptance:
// SIGNOFF_OUTSIDE_ACCEPTING, naming the issue's standing; no named task and two or more there:
// TASK_REQUIRED.
func signOffTaskOf(s State, task string) (ti int, code, words string) {
	if task != "" {
		if len(s.Tasks) == 1 && s.Tasks[0].ID == "" {
			return 0, taskNotAtPhase, taskOfNoPlanWords(s.Issue, task)
		}
		i, ok := taskIndex(s.Tasks, task)
		if !ok {
			return 0, taskNotAtPhase, taskNotAtPhaseWords(s.Issue, task, "", Accepting)
		}
		if stands := taskStandingOf(s, s.Tasks[i]); stands != Accepting && rerunAcceptance(s.Tasks[i]) == 0 {
			return 0, taskNotAtPhase, taskNotAtPhaseWords(s.Issue, task, stands, Accepting)
		}
		return i, "", ""
	}
	accepting := acceptingTasks(s)
	switch len(accepting) {
	case 0:
		return 0, signOffOutsideAccepting, signOffOutsideWords(s.Issue, issueStanding(s))
	case 1:
		return accepting[0], "", ""
	}
	ids := make([]string, len(accepting))
	for i, ti := range accepting {
		ids[i] = s.Tasks[ti].ID
	}
	return 0, taskRequired, taskRequiredWords(s.Issue, ids, Accepting)
}

// acceptingTasks is the index of each task that stands at its owner's acceptance (taskStandingOf),
// in task order.
func acceptingTasks(s State) []int {
	var accepting []int
	for i, t := range s.Tasks {
		if taskStandingOf(s, t) == Accepting || rerunAcceptance(t) != 0 {
			accepting = append(accepting, i)
		}
	}
	return accepting
}

// waitOwner is the task whose start the issue's wait on its open children holds: the first task
// awaiting its children. The judgement reads it only where the issue stands in awaiting_children,
// which a task awaiting its children puts it in.
func waitOwner(s State) Task {
	return s.Tasks[slices.IndexFunc(s.Tasks, func(t Task) bool { return t.State == TaskAwaitingChildren })]
}

// AwaitingPerson is the issue's standing while its root waits on a person before its first step
// (State.AwaitingPerson), an own state no task row holds.
const AwaitingPerson Phase = "awaiting_person"

// The issue's own states (State.OwnState) its standing reads.
const (
	ownStateVerifying = "verifying"
	ownStateDone      = "done"
)

// taskStandingOf is where t stands as the engine reads a task of the plan (record.StandingOfTask):
// done when passed or done, verifying for the task that merges while the issue's close waits, held
// when held for any cause, awaiting_children for the task whose start the issue's wait holds, else
// the phase of its place (admitted at no place); and an admitted task stands in awaiting_person
// where the issue's root waits on a person, in done where the issue's own state is done.
func taskStandingOf(s State, t Task) Phase {
	base := Admitted
	switch t.State {
	case TaskPassed, TaskDone:
		base = Done
	case TaskVerifying:
		base = Verifying
	case TaskHeld, TaskHeldForChildren:
		base = Held
	case TaskAwaitingChildren:
		base = AwaitingChildren
	default:
		if step, ok := stepAt(t, t.At); ok {
			base = step.Phase
		}
	}
	switch {
	case base == Admitted && s.AwaitingPerson:
		return AwaitingPerson
	case base == Admitted && s.OwnState == ownStateDone:
		return Done
	}
	return base
}

// orderRank is where p stands in today's order (phase.Order), from 1, a deployment's step at the
// implementer's place, and 0 for any other phase (the engine's orderRank).
func orderRank(p Phase) int {
	if p == StepPhase {
		p = Implementing
	}
	return slices.Index([]Phase{Planning, Implementing, Testing, Reviewing, Accepting, Retro, Merging}, p) + 1
}

// tasksPhaseBesides is the engine's tasksPhaseBesides over the core's tasks, the task at index
// besides left out (-1 for none): the phase of the running task whose phase comes first in today's
// order, the first in task order of two; else held where a task is held; else admitted where a task
// waits (a running task at no place of its line, as the loader presents a task that waits for its
// needs); else done; and whether a task it reads runs.
func tasksPhaseBesides(tasks []Task, besides int) (Phase, bool) {
	var running Phase
	rank, runs, holding, waits := 0, false, false, false
	for i, t := range tasks {
		if i == besides {
			continue
		}
		step, ok := stepAt(t, t.At)
		switch {
		case t.State == TaskPassed || t.State == TaskDone || t.State == TaskVerifying:
		case t.State == TaskRunning && ok:
			if r := orderRank(step.Phase); !runs || r < rank {
				running, rank, runs = step.Phase, r, true
			}
		case t.State == TaskHeld || t.State == TaskHeldForChildren:
			holding = true
		default:
			waits = true
		}
	}
	switch {
	case runs:
		return running, true
	case holding:
		return Held, false
	case waits:
		return Admitted, false
	}
	return Done, false
}

// issueStanding is where the issue stands, the one function the engine writes the issue's phase by
// (derivedStanding), over the core's tasks and the issue's own states: where the issue's wait on
// its open children holds a task's start, where its other tasks' work puts it while one of them
// runs, else awaiting_children; otherwise where its tasks put it, awaiting_person over admitted
// where its root waits on a person, verifying over admitted or done where its own state is
// verifying, done over admitted where its own state is done.
func issueStanding(s State) Phase {
	if owner := slices.IndexFunc(s.Tasks, func(t Task) bool { return t.State == TaskAwaitingChildren }); owner >= 0 {
		if p, runs := tasksPhaseBesides(s.Tasks, owner); runs {
			return p
		}
		return AwaitingChildren
	}
	p, _ := tasksPhaseBesides(s.Tasks, -1)
	switch {
	case p == Admitted && s.AwaitingPerson:
		return AwaitingPerson
	case (p == Admitted || p == Done) && s.OwnState == ownStateVerifying:
		return Verifying
	case p == Admitted && s.OwnState == ownStateDone:
		return Done
	}
	return p
}
