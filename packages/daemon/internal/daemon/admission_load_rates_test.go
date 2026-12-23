package daemon

// loadRates is one mode's stated rates a second: Dispatch issue events, GitHub messages and
// listener wakes.
type loadRates struct {
	dispatch, github, wake float64
}

// loadModeRates is mode's stated rates: c-keeps-up-9x's 2/s, 4.5/s and 1.5/s, and every other
// mode's c-keeps-up rates, 1/s, 0.5/s and 2/s. A measured GitHub mix replaces the GitHub rate of
// c-keeps-up-9x and c-hot-tree (loadInputsOf).
func loadModeRates(mode string) loadRates {
	if mode == "c-keeps-up-9x" {
		return loadRates{2, 4.5, 1.5}
	}
	return loadRates{1, 0.5, 2}
}
