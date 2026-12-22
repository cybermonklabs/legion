package workflow

import "testing"

func TestAuthoredImplementationUsesTheCommitTrailerPair(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, author, role string
		want               bool
	}{
		{"implementation by the named session", "named", "builder", true},
		{"another session implemented", "other", "builder", false},
		{"the named session reviewed", "named", "reviewer", false},
		{"no session trailer", "", "builder", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AuthoredImplementation("named", []string{"builder"}, tc.author, tc.role); got != tc.want {
				t.Fatalf("this commit disqualified the named session: %t, want %t", got, tc.want)
			}
		})
	}
}
