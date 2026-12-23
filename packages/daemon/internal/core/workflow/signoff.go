package workflow

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func signOff(s State, at core.Time, task string) (State, []Effect) {
	st := &stepping{s: s, at: at}
	code, words, ti := signOffJudged(s, task)
	if code != "" {
		return st.refuse(409, code, words)
	}
	t := s.Tasks[ti]
	st.s.Rows = putRow(st.s.Rows, signedOffRow(s, t, at))
	st.settleAttestations()
	return st.s, st.effects
}

// SignOffJudgement is the judgement of the owner's sign-off of task, "" where the call names none,
// on s: the refusal, nil where none refuses it, and the id of the task it judged: the task it
// accepts, or the task whose wait for the join of its needs refuses it (SIGNOFF_JOIN_WAITING, whose
// refusal the engine's log line names by its task), and "" for any other refusal. It is the
// judgement Step applies to a sign_off event (signOffJudged), which the sign_off route asks on a
// state it loads read-only before it writes in Dispatch.
func SignOffJudgement(s State, task string) (*Refusal, string) {
	code, words, ti := signOffJudged(s, task)
	switch code {
	case "":
		return nil, s.Tasks[ti].ID
	case "SIGNOFF_JOIN_WAITING":
		return &Refusal{Status: 409, Code: code, Words: words}, s.Tasks[ti].ID
	}
	return &Refusal{Status: 409, Code: code, Words: words}, ""
}

func signedOffRow(s State, t Task, at core.Time) Row {
	step, _ := stepAt(t, t.At)
	row := rowAt(s.Rows, t.ID, t.At, step.Role)
	if row.Completed == 0 {
		row.Completed = at
	}
	return row
}

func signOffJudged(s State, task string) (code, words string, ti int) {
	if issueStanding(s) == AwaitingChildren {
		return waitingOnChildren, signOffWaitingWords(s.Issue, waitOwner(s), s.OpenChildren), 0
	}
	ti, code, words = signOffTaskOf(s, task)
	if code != "" {
		return code, words, 0
	}
	if t := s.Tasks[ti]; t.Wait == WaitJoin {
		return "SIGNOFF_JOIN_WAITING", signOffJoinWaitingWords(t.ID, s.Issue), ti
	}
	if code, names, holds := acceptanceHoldOf(s); holds {
		return code, signOffHoldWords(code, s.Issue, names, heldAcceptanceBack(s.Tasks[ti])), ti
	}
	return "", "", ti
}

func signOffTaskOf(s State, task string) (ti int, code, words string) {
	if task != "" {
		if len(s.Tasks) == 1 && s.Tasks[0].ID == "" {
			return 0, taskNotAtPhase, taskOfNoPlanWords(s.Issue, task)
		}
		i, ok := taskIndex(s.Tasks, task)
		if !ok {
			return 0, taskNotAtPhase, taskNotAtPhaseWords(s.Issue, task, "", Accepting)
		}
		if stands := taskStandingOf(s, s.Tasks[i]); stands != Accepting {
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

func acceptingTasks(s State) []int {
	var accepting []int
	for i, t := range s.Tasks {
		if taskStandingOf(s, t) == Accepting {
			accepting = append(accepting, i)
		}
	}
	return accepting
}

func waitOwner(s State) Task {
	return s.Tasks[slices.IndexFunc(s.Tasks, func(t Task) bool { return t.State == TaskAwaitingChildren })]
}

// AwaitingPerson is the issue's standing while its root waits on a person before its first step
// (State.AwaitingPerson), an own state no task row holds.
const AwaitingPerson Phase = "awaiting_person"

const (
	ownStateVerifying = "verifying"
	ownStateDone      = "done"
)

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

func orderRank(p Phase) int {
	if p == StepPhase {
		p = Implementing
	}
	return slices.Index([]Phase{Planning, Implementing, Testing, Reviewing, Accepting, Retro, Merging}, p) + 1
}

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
