package phase

import "slices"

// AllValues returns the phase vocabulary without exposing the shared slice to mutation.
func AllValues() []Phase { return slices.Clone(All) }
