package daemon

import "testing"

type loadRates struct {
	dispatch, github, wake float64
}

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
