package store

import "testing"

func TestMeasuredBlockPinsRejectOneMoreBlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key          string
		main, growth, want int64
	}{
		{"recorded names", "internal/store recordedNames 1", 20143, 18, 19295},
		{"recent issues", "internal/record Postgres.RecentClaimIssues 1", 20143, 18, 20136},
		{"upsert", "internal/store upsertClaim 1", 41, 18, 47},
		{"unrelated read", "internal/store Store.IdlePods 1", 123, 18, 123},
		{"whole project", "internal/store Store.EveryClaimOfProjectTx 1", 123, 18, 141},
		{"pin is absolute", "internal/store recordedNames 1", 30000, 18, 19295},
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

// A read main has a function of is held to main's function read on the second seed, never to its
// own plain statement; a read main has none of is not held there; every other read is held to its
// own plain statement.
func TestSpreadBlockBoundsRejectOneMoreBlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key         string
		alone, main, want int64
		held              bool
	}{
		{"record, main's function", "internal/store Store.RecordClaimsTx 1", 20303, 20326, 20326, true},
		{"record, a plain statement above main's function", "internal/store Store.RecordClaimsTx 1", 20400, 20326, 20326, true},
		{"record, zero main", "internal/store Store.RecordClaimsTx 1", 20303, 0, 0, true},
		{"shown, no main function", "internal/store Store.ShownClaimsTx 1", 35955, 0, 0, false},
		{"recorded names, no main function", "internal/store recordedNames 1", 35812, 0, 0, false},
		{"recent issues, its plain statement", "internal/record Postgres.RecentClaimIssues 1", 33340, 0, 33340, true},
		{"live claims, its plain statement", "internal/store Store.LiveClaimsTx 1", 100, 0, 100, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bound, what, held := spreadBlockBound(tc.key, tc.alone, tc.main)
			if held != tc.held {
				t.Fatalf("held = %t, want %t", held, tc.held)
			}
			if !held {
				return
			}
			if bound != tc.want {
				t.Fatalf("bound = %d (%s), want %d", bound, what, tc.want)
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
