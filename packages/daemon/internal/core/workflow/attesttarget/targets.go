// Package attesttarget selects the direct targets used by the workflow and its record readers.
package attesttarget

import "slices"

// Direct returns nil only when the task uses the default resolution of its needs.
func Direct(task string, implements bool, explicit []string, valid func(string) bool) []string {
	if implements {
		return []string{task}
	}
	if first := slices.IndexFunc(explicit, func(id string) bool { return !valid(id) }); first >= 0 {
		targets := slices.Clone(explicit[:first])
		for _, id := range explicit[first+1:] {
			if valid(id) {
				targets = append(targets, id)
			}
		}
		return targets
	}
	return explicit
}
