package core

import "testing"

// TestIndependentPassStandsFailsClosed names the three permissive defaults this decision must not
// have: unknown authorship, a pass whose step names no agent, and an empty author list beside a
// named attester. Each of the three has escaped somewhere else in this system as a reading that
// looked clean because nothing was there to compare, so each is a case of its own here. The last
// row is the control: with the authors known and the attester named and other, a pass stands.
func TestIndependentPassStandsFailsClosed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		authors []string
		known   bool
		passes  []AttestedPass
		want    bool
	}{
		{name: "the authors are not known", authors: nil, known: false,
			passes: []AttestedPass{{Agent: "reviewer-1", Current: true}}},
		{name: "the attester's step names no agent", authors: []string{"impl-1"}, known: true,
			passes: []AttestedPass{{Agent: "", Current: true}}},
		{name: "the author list is empty beside a named attester", authors: nil, known: true,
			passes: []AttestedPass{{Agent: "reviewer-1", Current: true}}},
		{name: "the only pass is an author's own", authors: []string{"impl-1"}, known: true,
			passes: []AttestedPass{{Agent: "impl-1", Current: true}}},
		{name: "the independent pass is not current", authors: []string{"impl-1"}, known: true,
			passes: []AttestedPass{{Agent: "reviewer-1"}}},
		{name: "no pass at all", authors: []string{"impl-1"}, known: true},
		{name: "control: a current pass from another named agent", authors: []string{"impl-1"}, known: true,
			passes: []AttestedPass{{Agent: "reviewer-1", Current: true}}, want: true},
		{name: "control: an author's pass beside an independent one", authors: []string{"impl-1"}, known: true,
			passes: []AttestedPass{{Agent: "impl-1", Current: true}, {Agent: "tester-1", Current: true}}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := IndependentPassStands(tc.authors, tc.known, tc.passes); got != tc.want {
				t.Errorf("IndependentPassStands(%v, known %t, %v) = %t, want %t", tc.authors, tc.known, tc.passes, got, tc.want)
			}
		})
	}
}
