package attesttarget

import "slices"

// Direct is what a task's testing and review steps attest: the task itself when it implements, else
// each entry of its attests list that names a task it needs and that implements (implementing). A
// task with no list attests no other task, as a need alone orders work and attests nothing.
func Direct(task string, implements bool, explicit, needs []string, implementing func(string) bool) []string {
	if implements {
		return []string{task}
	}
	switch len(explicit) {
	case 0:
		return nil
	case 1:
		if slices.Contains(needs, explicit[0]) && implementing(explicit[0]) {
			return explicit
		}
		return nil
	}
	needed := make(map[string]bool, len(needs))
	for _, id := range needs {
		needed[id] = true
	}
	kept := func(id string) bool { return needed[id] && implementing(id) }
	first := slices.IndexFunc(explicit, func(id string) bool { return !kept(id) })
	if first < 0 {
		return explicit
	}
	targets := slices.Clone(explicit[:first])
	for _, id := range explicit[first+1:] {
		if kept(id) {
			targets = append(targets, id)
		}
	}
	return targets
}
