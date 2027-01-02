package clocktest

import (
	"slices"
	"time"
)

// ArmedSince returns the armed deadlines left after subtracting each matching occurrence in before.
// It preserves the order of armed and changes neither snapshot.
func ArmedSince(before, armed []time.Time) []time.Time {
	before = slices.Clone(before)
	var since []time.Time
	for _, at := range armed {
		if i := slices.IndexFunc(before, at.Equal); i >= 0 {
			before = slices.Delete(before, i, i+1)
			continue
		}
		since = append(since, at)
	}
	return since
}
