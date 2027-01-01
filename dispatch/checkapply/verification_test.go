package checkapply

import (
	"maps"
	"testing"
)

func TestAVerificationBasisHoldsOnlyOnItsBranchWithEveryWordKnown(t *testing.T) {
	t.Parallel()
	checks := []Check{
		{ID: "scoped", When: "before_merge", Branches: []string{"legion/X-a"}, RequiredWords: "scoped-1"},
		{ID: "whole", When: "before_merge", RequiredWords: "whole-1"},
		{ID: "later", When: "after_merge", Branches: []string{"legion/X-a"}, RequiredWords: "later-1"},
		{ID: "scoped", When: "before_merge", Branches: []string{"legion/X-a"}, RequiredWords: "scoped-2"},
	}
	basis := VerificationBasis{Artifact: "a1", Branch: "legion/X-a", Sequence: 7}
	if got, want := basis.ChecksFor("acme/one", checks), map[string]string{"scoped": "scoped-2"}; !maps.Equal(got, want) {
		t.Fatalf("ChecksFor on %s = %v, want %v: the named check alone, the later of its two words, no after_merge check", basis.Branch, got, want)
	}
	other := VerificationBasis{Branch: "legion/X"}
	if got, want := other.ChecksFor("acme/one", checks), map[string]string{"whole": "whole-1"}; !maps.Equal(got, want) {
		t.Fatalf("ChecksFor on %s = %v, want %v", other.Branch, got, want)
	}

	basis.Checks = basis.ChecksFor("acme/one", checks)
	if !basis.On("legion/X-a") || basis.On("legion/X") {
		t.Fatalf("On(%q) = %t and On(%q) = %t, want only the basis's own branch", "legion/X-a", basis.On("legion/X-a"), "legion/X", basis.On("legion/X"))
	}
	unknown := VerificationBasis{Branch: "legion/X-a", Checks: map[string]string{"scoped": "scoped-2", "whole": ""}}
	if unknown.On("legion/X-a") {
		t.Fatalf("a basis with no words for one of its checks holds on its branch: %+v", unknown)
	}

	if !basis.Matches("acme/one", checks) {
		t.Fatalf("the checks the basis was taken from do not match it: %+v", basis)
	}
	unscopedEdit := append([]Check(nil), checks...)
	unscopedEdit[1].RequiredWords = "whole-2"
	if !basis.Matches("acme/one", unscopedEdit) {
		t.Fatal("an edit of a check that does not apply to the basis's branch changed its match")
	}
	scopedEdit := append([]Check(nil), checks...)
	scopedEdit[3].RequiredWords = "scoped-3"
	if basis.Matches("acme/one", scopedEdit) {
		t.Fatal("an edit of the words of an applicable check still matches the basis")
	}
	added := append(append([]Check(nil), checks...), Check{ID: "extra", When: "before_merge", Branches: []string{"legion/X-a"}, RequiredWords: "extra-1"})
	if basis.Matches("acme/one", added) {
		t.Fatal("a check newly applicable to the basis's branch still matches the basis")
	}
	if basis.Matches("acme/two", []Check{{ID: "scoped", When: "before_merge", CIRepo: "acme/one", Branches: []string{"legion/X-a"}, RequiredWords: "scoped-2"}}) {
		t.Fatal("a check kept to another repository matches the basis in this one")
	}

	for _, row := range []struct {
		block, words string
		want         bool
	}{
		{block: "scoped", words: "scoped-2", want: true},
		{block: "scoped", words: "scoped-1"},
		{block: "scoped", words: ""},
		{block: "missing", words: ""},
		{block: "missing", words: "scoped-2"},
	} {
		if got := basis.Proves(row.block, row.words); got != row.want {
			t.Errorf("Proves(%q, %q) = %t, want %t", row.block, row.words, got, row.want)
		}
	}
}
