package core

import "testing"

func TestValidOutcomeByKind(t *testing.T) {
	t.Parallel()
	// "saved" is no outcome of any kind: no core in this release opens the save kind, so a Close of
	// it is refused like any unknown kind's.
	outcomes := []Outcome{Started, Delivered, Advanced, Woken, Task, News, NewWait, "saved", "carried", "unknown", ""}
	for _, tc := range []struct {
		kind string
		want []Outcome
	}{
		{"start", []Outcome{Started}},
		{"deliver", []Outcome{Started}},
		{"step", []Outcome{Delivered, Advanced}},
		{"wait", []Outcome{Woken, Task, News, NewWait}},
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
