// Package crossneeds decides readiness and selection for qualified plan tasks. Its inputs have
// already been resolved against the selected composition. It does not read records or start work.
package crossneeds

import "slices"

// TaskRef is an original task occurrence. OriginalBlock is the stored attestation identity,
// not a displayed task key or the graph address of a block that could be deleted and re-added.
type TaskRef struct {
	OriginIssue, OriginalBlock string
}

// Selection is the document and selected execution coordinates, not an unpublished edit.
// Zero is an ordinary counter value; the adapter may only project nonnegative counters.
type Selection struct {
	Document            string
	Generation, Version uint64
}

type SelectedRef struct {
	Task      TaskRef
	Selection Selection
}

type Availability uint8

const (
	Active Availability = iota
	Inactive
	Inaccessible
	OtherDaemon
)

type FinalPass struct {
	Revision string
	Attempt  uint64
}

// MainMerge proves the source work is contained on main. A merge into another issue's branch
// supplies no such evidence.
type MainMerge struct {
	ProofRevision, ContainingRevision string
}

type TaskFacts struct {
	Selected     SelectedRef
	Availability Availability
	Repository   string
	WorkRevision string
	FinalAttempt uint64
	LastPass     *FinalPass
	OwnMerge     bool
	MainMerge    *MainMerge
}

type State []TaskFacts

type Task struct {
	Selected   SelectedRef
	Repository string
	Needs      []SelectedRef
	Attests    []TaskRef
}

type Milestone uint8

const (
	LastPass Milestone = iota
	OwnMain
)

// Evidence holds the proof of its Milestone; the other variant's fields are zero.
type Evidence struct {
	Milestone Milestone
	Pass      FinalPass
	Main      MainMerge
}

type InputProof struct {
	Selected   SelectedRef
	Repository string
	Evidence   Evidence
}

func (p InputProof) Revision() string {
	if p.Evidence.Milestone == OwnMain {
		return p.Evidence.Main.ProofRevision
	}
	return p.Evidence.Pass.Revision
}

func requiredMilestone(ownMerge, attests bool) Milestone {
	if ownMerge && !attests {
		return OwnMain
	}
	return LastPass
}

// selectedFacts takes the first row of the original occurrence and then checks the selection.
// An old or unavailable first row cannot be replaced by another row with the same identity.
func selectedFacts(s State, ref SelectedRef) *TaskFacts {
	for i := range s {
		if s[i].Selected.Task == ref.Task {
			return exactFacts(&s[i], ref)
		}
	}
	return nil
}

func exactFacts(row *TaskFacts, ref SelectedRef) *TaskFacts {
	if row == nil || row.Selected != ref || row.Availability != Active {
		return nil
	}
	return row
}

func proveNeed(row *TaskFacts, attests []TaskRef, ref SelectedRef) (InputProof, bool) {
	if row == nil {
		return InputProof{}, false
	}
	switch requiredMilestone(row.OwnMerge, row.OwnMerge && slices.Contains(attests, ref.Task)) {
	case OwnMain:
		if m := row.MainMerge; m != nil && m.ProofRevision != "" && m.ProofRevision == row.WorkRevision && m.ContainingRevision != "" {
			return InputProof{Selected: ref, Repository: row.Repository, Evidence: Evidence{Milestone: OwnMain, Main: *m}}, true
		}
	case LastPass:
		if p := row.LastPass; p != nil && p.Revision != "" && p.Revision == row.WorkRevision && p.Attempt == row.FinalAttempt {
			return InputProof{Selected: ref, Repository: row.Repository, Evidence: Evidence{Milestone: LastPass, Pass: *p}}, true
		}
	}
	return InputProof{}, false
}

func visitProofs(s State, task Task, visit func(int, InputProof) bool) bool {
	if len(task.Needs) == 1 {
		ref := task.Needs[0]
		proof, ok := proveNeed(selectedFacts(s, ref), task.Attests, ref)
		return ok && visit(0, proof)
	}
	if len(task.Needs) == 0 {
		return true
	}
	rows := make(map[TaskRef]*TaskFacts, len(s))
	for i := range s {
		ref := s[i].Selected.Task
		if rows[ref] == nil {
			rows[ref] = &s[i]
		}
	}
	for i, ref := range task.Needs {
		proof, ok := proveNeed(exactFacts(rows[ref.Task], ref), task.Attests, ref)
		if !ok || !visit(i, proof) {
			return false
		}
	}
	return true
}

// NeedsDone returns the complete vector in need order, or no vector if any need is not proved.
func NeedsDone(s State, task Task) ([]InputProof, bool) {
	var inputs []InputProof
	if !visitProofs(s, task, func(i int, proof InputProof) bool {
		if i == 0 {
			inputs = make([]InputProof, len(task.Needs))
		}
		inputs[i] = proof
		return true
	}) {
		return nil, false
	}
	return inputs, true
}

// LocalGates are decisions the existing scheduler supplies before enqueue and first start.
// They are not decided by the dependency rule.
type LocalGates struct {
	EnqueueOpen, FirstStartOpen bool
}

type Ticket struct {
	Subject    SelectedRef
	Repository string
	Inputs     []InputProof
}

func Enqueue(s State, task Task, gates LocalGates) (Ticket, bool) {
	if !gates.EnqueueOpen {
		return Ticket{}, false
	}
	inputs, ok := NeedsDone(s, task)
	if !ok {
		return Ticket{}, false
	}
	return Ticket{Subject: task.Selected, Repository: task.Repository, Inputs: inputs}, true
}

// FirstStart checks the scheduler's gate and the entire ticket against the selected work now.
func FirstStart(s State, task Task, gates LocalGates, ticket Ticket) bool {
	return gates.FirstStartOpen && task.Selected == ticket.Subject && task.Repository == ticket.Repository &&
		len(task.Needs) == len(ticket.Inputs) && visitProofs(s, task, func(i int, proof InputProof) bool {
		return proof == ticket.Inputs[i]
	})
}

func SameRepositoryInputs(repository string, inputs []InputProof) []InputProof {
	return repositoryInputs(repository, inputs, true)
}

func OtherRepositoryInputs(repository string, inputs []InputProof) []InputProof {
	return repositoryInputs(repository, inputs, false)
}

func repositoryInputs(repository string, inputs []InputProof, same bool) []InputProof {
	var result []InputProof
	for _, p := range inputs {
		if (p.Repository == repository) == same {
			result = append(result, p)
		}
	}
	return result
}
