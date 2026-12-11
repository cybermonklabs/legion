package supervise

import "slices"

// AllStates returns every claim state in declaration order, in a fresh slice.
func AllStates() []ClaimState { return slices.Clone(allStates) }
