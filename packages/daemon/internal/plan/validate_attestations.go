package plan

import (
	"fmt"
	"slices"
)

type attestationDirection bool

const (
	towardAttestedWork attestationDirection = false
	towardAttesters    attestationDirection = true
)

// An implementation task's attesters read only its own work, not its dependencies.
func attestationEdges(tasks []Task, implements []bool, direction attestationDirection) [][]int {
	at := make(map[string]int, len(tasks))
	for i, task := range tasks {
		at[task.ID] = i
	}
	edges := make([][]int, len(tasks))
	for i, task := range tasks {
		if implements[i] {
			continue
		}
		for _, need := range task.Needs {
			j, ok := at[need]
			if !ok {
				continue
			}
			if direction == towardAttesters {
				edges[j] = append(edges[j], i)
			} else {
				edges[i] = append(edges[i], j)
			}
		}
	}
	return edges
}

type attestationWalk struct {
	edges   [][]int
	seen    []int
	source  []int
	walk    int
	pending []int
}

func newAttestationWalk(edges [][]int) attestationWalk {
	return attestationWalk{edges: edges, seen: make([]int, len(edges)), source: make([]int, len(edges))}
}

func (w *attestationWalk) queueUnseen(task, source int) {
	if w.seen[task] != w.walk {
		w.seen[task], w.source[task] = w.walk, source
		w.pending = append(w.pending, task)
	}
}

func (w *attestationWalk) from(roots []int) {
	w.walk++
	for _, root := range roots {
		w.queueUnseen(root, root)
	}
	for len(w.pending) > 0 {
		i := w.pending[len(w.pending)-1]
		w.pending = w.pending[:len(w.pending)-1]
		for _, j := range w.edges[i] {
			w.queueUnseen(j, w.source[i])
		}
	}
}

func (w *attestationWalk) reached(i int) bool {
	return w.walk != 0 && w.seen[i] == w.walk
}

func (w *attestationWalk) target(i int, tasks []Task) string {
	if w.reached(i) {
		return tasks[w.source[i]].ID
	}
	return ""
}

// AttestationStep records the type the effective step runs with, which can differ from the
// deployment's current type for a step the version keeps.
type AttestationStep struct {
	Step
	Type Type
}

// DefaultAttesterRefusals checks the keys of a project's configured default steps before the
// daemon can use them for an issue that has no owner's plan.
func DefaultAttesterRefusals(steps []Step, d Deployment) []Refusal {
	run := make([]AttestationStep, len(steps))
	for i, step := range steps {
		run[i] = AttestationStep{Step: step, Type: d.Roles[step.Role].Type}
	}
	return AttestationRefusals([]Task{{ID: DefaultTask}}, map[string][]AttestationStep{DefaultTask: run}, nil, nil)
}

// AttestationRefusals checks the steps the version would store, not just the steps named in its
// document. For a later version, heldRoles and done come from the plan in force.
func AttestationRefusals(tasks []Task, effective map[string][]AttestationStep, heldRoles map[string][]string, done map[string]bool) []Refusal {
	last := make([]int, len(tasks))
	implements := make([]bool, len(tasks))
	makers := map[string][]int{}
	var doneRoots []int
	for i, task := range tasks {
		last[i] = -1
		for n, step := range effective[task.ID] {
			if step.Type == TypeImplementation {
				last[i], implements[i] = n, true
				if step.Key != "" {
					makers[step.Key] = append(makers[step.Key], i)
				}
			}
		}
		if implements[i] && done[task.ID] {
			doneRoots = append(doneRoots, i)
		}
	}
	if len(makers) == 0 && len(doneRoots) == 0 {
		return nil
	}

	type attester struct {
		task, place           int
		keyTarget, doneTarget string
	}
	var checks []attester
	byKey := map[string][]int{}
	var added []int
	remainingRoles := map[string]int{}
	for i, task := range tasks {
		clear(remainingRoles)
		if len(doneRoots) != 0 {
			for _, role := range heldRoles[task.ID] {
				remainingRoles[role]++
			}
		}
		for n, step := range effective[task.ID] {
			kept := remainingRoles[step.Role] > 0
			if kept {
				remainingRoles[step.Role]--
			}
			if n <= last[i] || !StepAttests(step.Step, step.Type) {
				continue
			}
			checkKey := len(makers[step.Key]) != 0
			checkDone := len(doneRoots) != 0 && !kept
			if !checkKey && !checkDone {
				continue
			}
			check := len(checks)
			checks = append(checks, attester{task: i, place: n})
			if implements[i] {
				if _, sameKey := slices.BinarySearch(makers[step.Key], i); sameKey {
					checks[check].keyTarget = task.ID
				}
				if checkDone && done[task.ID] {
					checks[check].doneTarget = task.ID
				}
				continue
			}
			if checkKey {
				byKey[step.Key] = append(byKey[step.Key], check)
			}
			if checkDone {
				added = append(added, check)
			}
		}
	}
	if len(checks) == 0 {
		return nil
	}

	// Walking separately from each integration task would repeatedly read the same chain.
	var walk attestationWalk
	if len(added) != 0 || len(byKey) != 0 {
		walk = newAttestationWalk(attestationEdges(tasks, implements, towardAttesters))
	}
	if len(added) != 0 {
		walk.from(doneRoots)
		for _, i := range added {
			checks[i].doneTarget = walk.target(checks[i].task, tasks)
		}
	}
	for key, checksForKey := range byKey {
		walk.from(makers[key])
		for _, i := range checksForKey {
			checks[i].keyTarget = walk.target(checks[i].task, tasks)
		}
	}
	var found reasons
	for _, a := range checks {
		task := tasks[a.task].ID
		step := effective[task][a.place]
		if a.keyTarget != "" {
			found.add(attesterKey, task, func() string {
				return fmt.Sprintf("step %d of task %s (%s) attests task %s and uses the same key %s as an implementation step of that task. Use a different key or leave the key empty.",
					a.place+1, task, quoted(step.String()), a.keyTarget, quoted(step.Key))
			})
		}
		if a.doneTarget != "" {
			found.add(attesterOfDone, task, func() string {
				return fmt.Sprintf("this version adds step %d of task %s (%s) to attest task %s, which is done. A later version cannot add an attester of a done task.",
					a.place+1, task, quoted(step.String()), a.doneTarget)
			})
		}
	}
	return found.refusals()
}
