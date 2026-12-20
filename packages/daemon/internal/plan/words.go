package plan

import "strings"

// Words is steps one word each, in order, each its own word `role` or `role:key` (Step.String)
// with no JoinMark, so the word of the step at place n (from 1) is the answer's n-1: what a reader
// that names each step by its place reads (the workflow's text of a step), and the steps of a
// task in its plan node, which Dispatch's plan record takes from a Legion daemon in this form in
// every release. Written is the steps as the plan writes them. It is never nil, so no step is `[]`
// on the wire.
func Words(steps []Step) []string {
	words := make([]string, len(steps))
	for i, step := range steps {
		words[i] = step.String()
	}
	return words
}

// Written is steps as a plan writes them: one word for each step that runs with no step before it
// (Step.String), with the word of each step that runs together with it after a JoinMark
// (`tester+reviewer`), so ParseSteps of the words, joined by spaces, gives the steps back, and a
// plan read from the store prints as it was given: a project's default_steps in the settings and
// the line of `legion config check` that names them, as the file would write the list. A step
// that runs together with no step before it, which ParseSteps never gives, starts a word. It is
// never nil.
func Written(steps []Step) []string {
	words := make([]string, 0, len(steps))
	for i, step := range steps {
		if i > 0 && step.Together {
			words[len(words)-1] += JoinMark + step.String()
			continue
		}
		words = append(words, step.String())
	}
	return words
}

// JoinEnd is the place (from 1) of the last step that runs together with the step at place at, in
// a task of n steps where together(p) says whether the step at place p runs together with the step
// before it (Step.Together): at itself where the step after it runs alone. It asks 1 ≤ at ≤ n,
// and asks together only of the places after at, up to n, so never together(1). It and JoinStart
// are the one Go rule of a join's reach: each caller keeps its own guards before it asks, and the
// SQL readers of a join keep their own rule, since SQL cannot call Go.
func JoinEnd(n, at int, together func(place int) bool) int {
	end := at
	for end < n && together(end+1) {
		end++
	}
	return end
}

// JoinStart is the place (from 1) of the first step of the join that holds the step at place at,
// where together(p) says whether the step at place p runs together with the step before it
// (Step.Together): at itself where the step at at runs together with no step before it. It asks
// 1 ≤ at ≤ n, n the task's count of steps, and asks together only of at and the places before it
// down to 2, never together(1): the step at place 1 has no step before it, whatever its flag says.
func JoinStart(at int, together func(place int) bool) int {
	start := at
	for start > 1 && together(start) {
		start--
	}
	return start
}

// joins is each join of steps, a run of two or more steps each but the first of which runs
// together with the step before it (Step.Together), in step order: the part of steps it is and the
// place (from 1) of its first step. Each join reaches as JoinEnd says.
func joins(steps []Step) []join {
	var found []join
	together := func(place int) bool { return steps[place-1].Together }
	for first := 1; first <= len(steps); {
		last := JoinEnd(len(steps), first, together)
		if last > first {
			found = append(found, join{steps: steps[first-1 : last], at: first})
		}
		first = last + 1
	}
	return found
}

// join is one join of a task's steps (joins).
type join struct {
	steps []Step
	at    int
}

// word is the join as the plan writes it, one word (Written), built only for a reason that names
// it, so a plan of many joins builds no word for a cause past the bound of its kind.
func (j join) word() string {
	return strings.Join(Words(j.steps), JoinMark)
}

// last is the place (from 1) of the join's last step.
func (j join) last() int {
	return j.at + len(j.steps) - 1
}
