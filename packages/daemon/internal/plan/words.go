package plan

import "strings"

func Words(steps []Step) []string {
	words := make([]string, len(steps))
	for i, step := range steps {
		words[i] = step.String()
	}
	return words
}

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

func JoinEnd(n, at int, together func(place int) bool) int {
	end := at
	for end < n && together(end+1) {
		end++
	}
	return end
}

func JoinStart(at int, together func(place int) bool) int {
	start := at
	for start > 1 && together(start) {
		start--
	}
	return start
}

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

type join struct {
	steps []Step
	at    int
}

func (j join) word() string {
	return strings.Join(Words(j.steps), JoinMark)
}

func (j join) last() int {
	return j.at + len(j.steps) - 1
}
