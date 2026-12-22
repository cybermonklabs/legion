package workflow

import "testing"

func TestAuthoredImplementationUsesTheCommitTrailerPair(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		message string
		want    bool
	}{
		{"implementation by the named session", "Fix the parser\n\nOmp-Session: named\nLegion-Role: builder\n", true},
		{"another session implemented", "Fix the parser\n\nOmp-Session: other\nLegion-Role: builder\n", false},
		{"the named session reviewed", "Fix a comment\n\nOmp-Session: named\nLegion-Role: reviewer\n", false},
		{"no session trailer", "Fix the parser\n\nLegion-Role: builder\n", false},
		{"trailers quoted in the body", "Document the commit convention\n\nOmp-Session: named\nLegion-Role: builder\n\nThese are examples.\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AuthoredImplementation("named", []string{"builder"}, tc.message); got != tc.want {
				t.Fatalf("this commit disqualified the named session: %t, want %t", got, tc.want)
			}
		})
	}
}
