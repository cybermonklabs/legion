package store

import "testing"

func TestMeasuredBlockPinsRejectOneMoreBlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key          string
		main, growth, want int64
	}{
		{"recorded names", "internal/store recordedNames 1", 17625, 57, 18840},
		{"recent issues", "internal/record Postgres.RecentClaimIssues 1", 17625, 57, 19760},
		{"upsert", "internal/store upsertClaim 1", 41, 57, 47},
		{"unrelated read", "internal/store Store.IdlePods 1", 123, 57, 123},
		{"whole project", "internal/store Store.EveryClaimOfProjectTx 1", 123, 57, 180},
		{"pin is absolute", "internal/store recordedNames 1", 30000, 57, 18840},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bound, _ := measuredBlockBound(tc.key, tc.main, tc.growth)
			if bound != tc.want {
				t.Fatalf("bound = %d, want %d", bound, tc.want)
			}
			if exceedsBlockBound(bound, bound) {
				t.Errorf("the exact bound %d was rejected", bound)
			}
			if !exceedsBlockBound(bound+1, bound) {
				t.Errorf("one block above %d passed", bound)
			}
		})
	}
}

func TestSpreadBlockPinsRejectOneMoreBlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key   string
		alone, want int64
	}{
		{"record", "internal/store Store.RecordClaimsTx 1", 17796, 17799},
		{"shown", "internal/store Store.ShownClaimsTx 1", 33448, 33451},
		{"recorded names", "internal/store recordedNames 1", 33315, 33318},
		{"recent issues unchanged", "internal/record Postgres.RecentClaimIssues 1", 33340, 33340},
		{"unrelated unchanged", "internal/store Store.LiveClaimsTx 1", 100, 100},
		{"zero baseline", "internal/store recordedNames 1", 0, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bound := spreadBlockBound(tc.key, tc.alone)
			if bound != tc.want {
				t.Fatalf("bound = %d, want %d", bound, tc.want)
			}
			if exceedsBlockBound(bound, bound) {
				t.Errorf("the exact bound %d was rejected", bound)
			}
			if !exceedsBlockBound(bound+1, bound) {
				t.Errorf("one block above %d passed", bound)
			}
		})
	}
}
