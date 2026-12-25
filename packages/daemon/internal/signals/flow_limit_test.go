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
		wantCount int
	}{
		{"round down at a half", 47, "108", "211", 211},
		{"fractional target", 79, "85.5", "281", 281},
		{"six deliveries", 6, "85.5", "21", 21},
		{"one delivery", 1, "85.5", "3", 3},
		{"no deliveries", 0, "85.5", "1", 1},
		{"positive result below one", 1, "0.01", "1", 1},
		{"exact boundary", 3, "24.0", "3", 3},
		{"outside the range of int", 1, "1e30", "41666666666666666666666666666", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target, ok := new(big.Rat).SetString(tc.target)
			if !ok {
				t.Fatalf("invalid test target %q", tc.target)
			}
			if got, count := FlowLimit(tc.delivered, target); got != tc.want || count != tc.wantCount {
				t.Errorf("flow limit with %d delivered and T=%s: got %s/%d, want %s/%d", tc.delivered, tc.target, got, count, tc.want, tc.wantCount)
			}
		})
	}
}
