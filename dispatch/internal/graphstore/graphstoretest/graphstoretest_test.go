package graphstoretest

import "testing"

func TestANameIsFoundOnlyAsAWholeWord(t *testing.T) {
	refusal := `block pointer refused: typed block "check" #c1 attribute "serves" points at dispatch://CORE-1/spec#b-r1, which no document holds; the limit is 42.`
	for _, tc := range []struct {
		name  string
		found bool
	}{
		{"serves", true},
		{`"serves"`, true},
		{`attribute "serves"`, true},
		{"dispatch://CORE-1/spec#b-r1, which no document holds", true},
		{"holds", true},
		{"42", true},
		{"check", true},
		{"serve", false},
		{"erves", false},
		{"CORE-1", false},
		{"spec", false},
		{"4", false},
		{"attribute serves", false},
		{"which no  document", false},
		{"", false},
	} {
		if got := NamesAsAWord(refusal, tc.name); got != tc.found {
			t.Errorf("NamesAsAWord(%q) = %v, want %v", tc.name, got, tc.found)
		}
	}
	if !NamesInOrder(refusal, "check", "serves", "holds") {
		t.Errorf("NamesInOrder does not find check, serves and holds in their order")
	}
	if NamesInOrder(refusal, "serves", "check") {
		t.Errorf("NamesInOrder finds serves before check")
	}
	if NamesInOrder("serves", "serves", "serves") {
		t.Errorf("NamesInOrder finds one word twice")
	}
}
