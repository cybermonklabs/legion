package contracts

import "testing"

// A per-session form names its session only when it is well formed, and every subject under one of
// the four prefixes, well formed or not, is under a form's prefix: the rows of the shared fixture,
// which the TypeScript perSessionForm and underPerSessionFormPrefix run too.
func TestPerSessionFormOfReadsEachSubjectAsTheSharedFixtureDoes(t *testing.T) {
	t.Parallel()
	for _, row := range readSubjectProjectFixture(t).PerSessionForm {
		if got := UnderPerSessionFormPrefix(row.Subject); got != row.Prefix {
			t.Errorf("UnderPerSessionFormPrefix(%q) = %t, want %t", row.Subject, got, row.Prefix)
		}
		want := PerSessionForm{Kind: row.Kind, Session: row.Session}
		if got, ok := PerSessionFormOf(row.Subject); ok != (row.Kind != "") || got != want {
			t.Errorf("PerSessionFormOf(%q) = %+v, %t; want %+v, %t", row.Subject, got, ok, want, row.Kind != "")
		}
	}
}
