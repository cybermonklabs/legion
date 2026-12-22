package daemon

import "testing"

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

func TestTheLoadRigReadsItsRatesFromItsMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode string
		want loadRates
	}{
		{"c-keeps-up", loadRates{1, 0.5, 2}},
		{"c-hot-tree", loadRates{1, 0.5, 2}},
		{"c-keeps-up-9x", loadRates{2, 4.5, 1.5}},
	} {
		if got := loadModeRates(tc.mode); got != tc.want {
			t.Errorf("%s rates = %+v, want %+v", tc.mode, got, tc.want)
		}
	}
}
