package workflow

import (
	"cmp"
	"slices"
	"strings"
)

// Attestation is one step's evidence about one implementation input, as task_attestations holds
// it: the input Task, the Attester task and the Position of its step, the Entry and join Attempt it
// was read on, the input's SourceHead, the ReadHead the step read, its Verdict and its Report.
type Attestation struct {
	Task       string
	Attester   string
	Position   int64
	Entry      int64
	Attempt    int64
	SourceHead string
	ReadHead   string
	Verdict    string
	Report     string
}

// Input is one key of a map of heads and the head it names: a task's joined inputs, a completion's
// expected inputs or an ancestry read's.
type Input struct {
	Key  string
	Head string
}

// AttestationRead is the completion route's ancestry read of the commit an attesting completion
// names (intake.AttestationRead); Head "" is no read.
type AttestationRead struct {
	Task     string
	Position int64
	Entry    int64
	Attempt  int64
	Head     string
	Inputs   []Input
}

// MergeForward is the record's ask that Role merge Base forward onto Head, made while the issue
// stood at Phase, and the merges forward of the same stretch of work that landed before it, oldest
// first (record.MergeForward); Head "" is no ask.
type MergeForward struct {
	Head      string
	Base      string
	Role      string
	Phase     Phase
	Own       bool
	Landed    string
	Earlier   []LandedMergeForward
	Withdrawn bool
}

// asked reads an ask that names no role as the implementer's, as a daemon before the merger was
// asked wrote every ask.
func (m MergeForward) asked() string {
	if m.Role == "" {
		return Implementer
	}
	return m.Role
}

type LandedMergeForward struct {
	Head   string
	Landed string
}

// Told is a message the attestation sends once, as processed_events marks it: its Kind and Key.
type Told struct {
	Kind string
	Key  string
}

// VerdictRead is a reviewer's completed read of an input, which only its round's approval makes a
// pass.
const VerdictRead = "read"

// What a running task's step waits for before its start is delivered (record.StepWait).
const (
	WaitJoin        = "join"
	WaitAgent       = "agent"
	WaitAttestation = "attestation"
)

func implements(t Task) bool {
	return slices.ContainsFunc(t.Line, func(step LineStep) bool { return step.Implements })
}

// stepsPassed counts a task in verifying, the done task that merges while its issue's close waits.
func stepsPassed(t Task) bool {
	return t.State == TaskPassed || t.State == TaskVerifying || t.State == TaskDone
}

func isDone(t Task) bool {
	return t.State == TaskVerifying || t.State == TaskDone
}

// implementationInputs is each task that implements whose work t reads: t's needs, through each
// need that implements nothing to its own needs, in the plan's order.
func implementationInputs(tasks []Task, t Task) []string {
	var seen, found []string
	var visit func(string)
	visit = func(id string) {
		if slices.Contains(seen, id) {
			return
		}
		seen = append(seen, id)
		u, ok := taskOf(tasks, id)
		switch {
		case !ok:
		case implements(u):
			found = append(found, id)
		default:
			for _, need := range u.Needs {
				visit(need)
			}
		}
	}
	for _, need := range t.Needs {
		visit(need)
	}
	var inputs []string
	for _, u := range tasks {
		if slices.Contains(found, u.ID) {
			inputs = append(inputs, u.ID)
		}
	}
	return inputs
}

// attestedInputs is the work the step at place of t attests: t's own where t implements, else the
// implementation inputs t reads.
func attestedInputs(s State, t Task, place int64) []string {
	if !s.Attests {
		return nil
	}
	if step, ok := stepAt(t, place); !ok || !step.Attests {
		return nil
	}
	if implements(t) {
		return []string{t.ID}
	}
	return implementationInputs(s.Tasks, t)
}

// joinInputs is the heads t's join takes, its direct needs' and its implementation inputs' passed
// heads and the joined work of a direct need beyond its pass, and whether each has passed at a
// recorded head.
func joinInputs(tasks []Task, t Task) ([]Input, bool) {
	var inputs []Input
	for _, id := range slices.Concat(t.Needs, implementationInputs(tasks, t)) {
		need, ok := taskOf(tasks, id)
		if !ok || !stepsPassed(need) || need.PassedHead == "" {
			return nil, false
		}
		inputs = putInput(inputs, Input{Key: id, Head: need.PassedHead})
		if slices.Contains(t.Needs, id) && need.JoinedHead != "" && need.JoinedHead != need.PassedHead {
			inputs = putInput(inputs, Input{Key: "work:" + id, Head: need.JoinedHead})
		}
	}
	return inputs, true
}

// completionInputs is the heads a completion of the step at place of t must have read: for a task
// that implements, the join that started its work, so later repairs of an input do not move it;
// for one that only attests, the inputs' latest passes; and each attested input's passed head.
func completionInputs(s State, t Task, place int64) ([]Input, bool) {
	var inputs []Input
	if implements(t) {
		for _, in := range t.JoinedInputs {
			if !strings.HasPrefix(in.Key, "attestation:") && !strings.HasPrefix(in.Key, "head:") {
				inputs = append(inputs, in)
			}
		}
	} else {
		var ready bool
		if inputs, ready = joinInputs(s.Tasks, t); !ready {
			return nil, false
		}
	}
	for _, id := range attestedInputs(s, t, place) {
		input, _ := taskOf(s.Tasks, id)
		if input.PassedHead == "" || id != t.ID && !stepsPassed(input) {
			return nil, false
		}
		inputs = putInput(inputs, Input{Key: id, Head: input.PassedHead})
	}
	return inputs, true
}

func headOf(inputs []Input, key string) string {
	if i, found := slices.BinarySearchFunc(inputs, key, func(in Input, key string) int { return cmp.Compare(in.Key, key) }); found {
		return inputs[i].Head
	}
	return ""
}

func evidenceOf(evidence []Attestation, task, attester string, position int64) (Attestation, bool) {
	for _, a := range evidence {
		if a.Task == task && a.Attester == attester && a.Position == position {
			return a, true
		}
	}
	return Attestation{}, false
}

// failedInputs is each input the step at place of t attests whose evidence of entry and t's join
// attempt failed it.
func failedInputs(s State, t Task, place, entry int64) []string {
	var failed []string
	for _, id := range attestedInputs(s, t, place) {
		if a, ok := evidenceOf(s.Evidence, id, t.ID, place); ok && a.Verdict == VerdictFail && a.Entry == entry && a.Attempt == t.JoinAttempt {
			failed = append(failed, id)
		}
	}
	return failed
}

// putAttestation keeps a, unless the evidence of its step is of a later join attempt or entry,
// which a read of an earlier one does not replace.
func putAttestation(evidence []Attestation, a Attestation) []Attestation {
	if old, ok := evidenceOf(evidence, a.Task, a.Attester, a.Position); ok && cmp.Or(cmp.Compare(a.Attempt, old.Attempt), cmp.Compare(a.Entry, old.Entry)) < 0 {
		return evidence
	}
	return put(evidence, a, func(x, y Attestation) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Attester, y.Attester), cmp.Compare(x.Position, y.Position))
	})
}

func putInput(inputs []Input, in Input) []Input {
	return put(inputs, in, func(x, y Input) int { return cmp.Compare(x.Key, y.Key) })
}

func taskOf(tasks []Task, id string) (Task, bool) {
	if i, ok := taskIndex(tasks, id); ok {
		return tasks[i], true
	}
	return Task{}, false
}

func putTold(told []Told, m Told) []Told {
	return put(told, m, func(x, y Told) int { return cmp.Or(cmp.Compare(x.Kind, y.Kind), cmp.Compare(x.Key, y.Key)) })
}

// owedMergeForward says whether the record's open ask of the head pr stands at is still owed by
// the role it asks while the issue stands at at (record.OwedMergeForward): the merger's in merging
// alone, and one made at the implementation step only while its worker is the role it asked.
func owedMergeForward(s State, pr PullRequest, at Phase) bool {
	mf := pr.MergeForward
	switch {
	case pr.State != PullRequestOpen || mf.Head == "" || mf.Head != pr.Head || mf.Landed != "" || mf.Withdrawn:
		return false
	case mf.asked() == Merger:
		return at == Merging
	case mf.Own:
		return at == mf.Phase && workerAt(s.Tasks, pr.Task, at) == mf.asked()
	}
	return true
}

// workerAt is the role that works task at p (record.Issue.RunWorkerAt): the role of the step a
// running task stands at there, any task's where task is "", else the role of p on today's line.
func workerAt(tasks []Task, task string, p Phase) string {
	for _, t := range tasks {
		if task != "" && t.ID != task {
			continue
		}
		if step, ok := stepAt(t, t.At); ok && t.State == TaskRunning && step.Phase == p {
			return step.Role
		}
	}
	return todaysRole(p)
}

func todaysRole(p Phase) string {
	switch p {
	case Admitted, Accepting:
		return Architect
	case Planning:
		return Planner
	case Implementing, Retro:
		return Implementer
	case Testing:
		return Tester
	case Reviewing:
		return Reviewer
	case Merging:
		return Merger
	}
	return ""
}
