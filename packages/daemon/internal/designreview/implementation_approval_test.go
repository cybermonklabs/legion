package designreview

import (
	"slices"
	"testing"
)

func TestVerificationCoversOnlyTheCitedScope(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		targets []VerificationTarget
		want    bool
	}{
		{"approved whole Verification", nil, true},
		{"another issue's requirement", []VerificationTarget{{Block: "r1"}}, false},
		{"unrelated requirement", []VerificationTarget{{Block: "r2", Matches: true}}, false},
		{"another version", []VerificationTarget{{Block: "r1", Matches: true, Version: 2}}, false},
		{"standalone spec approval keeps the unpinned check", []VerificationTarget{{Block: "r1", Matches: true}}, true},
		{"explicit coverage of the cited version", []VerificationTarget{{Block: "r1", Matches: true, Version: 3}}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := VerificationCovers([]string{"r1"}, 3, slices.Values(row.targets)); got != row.want {
				t.Fatalf("scope coverage = %t, want %t", got, row.want)
			}
		})
	}
}
