package attesttarget

import "slices"

// Direct returns the task's own implementation first, then each other known implementation in
// its attests list, once and in list order. Needs alone does not select an attestation.
func Direct(task string, implements bool, explicit []string, implementing func(string) bool) []string {
	var targets []string
	if implements {
		targets = make([]string, 1, len(explicit)+1)
		targets[0] = task
	}
	for i, id := range explicit {
		seen := targets
		if targets == nil {
			seen = explicit[:i]
		}
		if id == task || slices.Contains(seen, id) || !implementing(id) {
			if targets == nil {
				targets = make([]string, i, len(explicit)-1)
				copy(targets, seen)
			}
		} else if targets != nil {
			targets = append(targets, id)
		}
	}
	if targets == nil && len(explicit) != 0 {
		return slices.Clone(explicit)
	}
	if len(targets) == 0 {
		return nil
	}
	return targets
}
