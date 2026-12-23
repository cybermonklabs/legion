package core

import "testing"

func TestValidOutcomeByKind(t *testing.T) {
	t.Parallel()
	outcomes := []Outcome{Started, Delivered, Advanced, "woken", "task", "news", "new_wait", "saved", "carried", "unknown", ""}
	for _, tc := range []struct {
		kind string
		want []Outcome
	}{
		{"start", []Outcome{Started}},
		{"deliver", nil},
		{"step", []Outcome{Delivered, Advanced}},
		{"wait", nil},
		{"save", nil},
		{"notice", nil},
		{"unknown", nil},
		{"", nil},
	} {
		for _, outcome := range outcomes {
			want := false
			for _, permitted := range tc.want {
				want = want || outcome == permitted
			}
			if got := ValidOutcome(tc.kind, outcome); got != want {
				t.Errorf("ValidOutcome(%q, %q) = %t; want %t", tc.kind, outcome, got, want)
			}
		}
	}
}
