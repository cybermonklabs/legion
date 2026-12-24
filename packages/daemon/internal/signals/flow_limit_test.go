package signals

import (
	"math/big"
	"testing"
)

func TestFlowLimitRoundsDownWithFloorOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		delivered int
		target    string
		want      string
	}{
		{"round down at a half", 47, "108", "211"},
		{"fractional target", 79, "85.5", "281"},
		{"six deliveries", 6, "85.5", "21"},
		{"one delivery", 1, "85.5", "3"},
		{"no deliveries", 0, "85.5", "1"},
		{"positive result below one", 1, "0.01", "1"},
		{"exact boundary", 3, "24.0", "3"},
		{"outside the range of int", 1, "1e30", "41666666666666666666666666666"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target, ok := new(big.Rat).SetString(tc.target)
			if !ok {
				t.Fatalf("invalid test target %q", tc.target)
			}
			if got := FlowLimit(tc.delivered, target).String(); got != tc.want {
				t.Errorf("flow limit with %d delivered and T=%s: got %s, want %s", tc.delivered, tc.target, got, tc.want)
			}
		})
	}
}
