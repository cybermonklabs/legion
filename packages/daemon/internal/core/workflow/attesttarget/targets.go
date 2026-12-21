package attesttarget

import (
	"iter"
	"slices"
)

type Selection uint8

const (
	Inherited Selection = iota
	OwnWork
	Explicit
)

func Select(implements bool, explicit []string) Selection {
	switch {
	case implements:
		return OwnWork
	case explicit != nil:
		return Explicit
	default:
		return Inherited
	}
}

// Direct returns nil only when the task uses the default resolution of its needs.
func Direct(task string, implements bool, explicit, needs []string, taskIDs iter.Seq[string]) []string {
	switch Select(implements, explicit) {
	case OwnWork:
		return []string{task}
	case Inherited:
		return nil
	}
	switch len(explicit) {
	case 0:
		return explicit
	case 1:
		if !slices.Contains(needs, explicit[0]) {
			return explicit[:0:0]
		}
		for id := range taskIDs {
			if id == explicit[0] {
				return explicit
			}
		}
		return explicit[:0:0]
	}
	const needed, known = 1, 2
	membership := make(map[string]uint8, len(explicit))
	for _, id := range explicit {
		membership[id] = 0
	}
	for _, id := range needs {
		if flags, ok := membership[id]; ok {
			membership[id] = flags | needed
		}
	}
	for id := range taskIDs {
		if flags, ok := membership[id]; ok {
			membership[id] = flags | known
		}
	}
	if first := slices.IndexFunc(explicit, func(id string) bool { return membership[id] != needed|known }); first >= 0 {
		targets := slices.Clone(explicit[:first])
		for _, id := range explicit[first+1:] {
			if membership[id] == needed|known {
				targets = append(targets, id)
			}
		}
		return targets
	}
	return explicit
}
