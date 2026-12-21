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

func newAttestationWalk(tasks []Task, implements []bool, direction attestationDirection) attestationWalk {
	at := make(map[string]int, len(tasks))
	for i, task := range tasks {
		at[task.ID] = i
	}
	w := attestationWalk{edges: make([][]int, len(tasks))}
	add := func(from, to int) {
		if direction == towardAttesters {
			from, to = to, from
		}
		w.edges[from] = append(w.edges[from], to)
	}
	for i, task := range tasks {
		if implements[i] {
			continue
		}
		for _, need := range task.Needs {
			if j, ok := at[need]; ok {
				add(i, j)
			}
		}
		if task.Attests == nil {
			continue
		}
		if w.origins == nil {
			w.origins, w.terminals = map[int]int{}, map[int]int{}
		}
		// A selection applies to this attester, not to other tasks that reach it while
		// resolving their default targets. A selected non-implementing target is a leaf.
		origin := w.addNode(i)
		w.origins[i] = origin
		for _, id := range task.Attests {
			j, ok := at[id]
			if !ok {
				continue
			}
			if !implements[j] {
				if direction == towardAttestedWork {
					continue
				}
				leaf, ok := w.terminals[j]
				if !ok {
					leaf = w.addNode(j)
					w.terminals[j] = leaf
				}
				j = leaf
			}
			add(origin, j)
		}
	}
	w.seen, w.source = make([]int, len(w.edges)), make([]int, len(w.edges))
	return w
}

func (w *attestationWalk) addNode(task int) int {
	id := len(w.edges)
	w.edges = append(w.edges, nil)
	w.extraTasks = append(w.extraTasks, task)
	return id
}

func (w *attestationWalk) origin(i int) int {
	if node, ok := w.origins[i]; ok {
		return node
	}
	return i
}

type attestationWalk struct {
	edges              [][]int
	seen               []int
	source             []int
	walk               int
	pending            []int
	origins, terminals map[int]int
	extraTasks         []int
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
		source := w.source[i]
		if source >= len(tasks) {
			source = w.extraTasks[source-len(tasks)]
		}
		return tasks[source].ID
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
	var found reasons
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
		if implements[i] && task.Attests != nil {
			found.add(implementerAttests, task.ID, func() string {
				return fmt.Sprintf("task %s names attests [%s] but has an implementation step and attests its own work. Remove attests.",
					task.ID, listed(task.Attests))
			})
		}
	}
	if len(makers) == 0 && len(done) == 0 {
		return found.refusals()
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
		if len(done) != 0 {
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
			checkDone := len(done) != 0 && !kept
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
		return found.refusals()
	}

	// Walking separately from each integration task would repeatedly read the same chain.
	var walk attestationWalk
	if len(added) != 0 || len(byKey) != 0 {
		walk = newAttestationWalk(tasks, implements, towardAttesters)
	}
	if len(added) != 0 {
		for i, task := range tasks {
			if node, ok := walk.terminals[i]; ok && done[task.ID] {
				doneRoots = append(doneRoots, node)
			}
		}
		walk.from(doneRoots)
		for _, i := range added {
			checks[i].doneTarget = walk.target(walk.origin(checks[i].task), tasks)
		}
	}
	for key, checksForKey := range byKey {
		walk.from(makers[key])
		for _, i := range checksForKey {
			checks[i].keyTarget = walk.target(walk.origin(checks[i].task), tasks)
		}
	}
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
