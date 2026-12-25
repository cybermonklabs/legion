package commitid

import (
	"strings"
	"testing"
)

func TestValidTakesBothObjectFormsAndNothingElse(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]bool{
		strings.Repeat("a", 40):                    true,
		strings.Repeat("0", 64):                    true,
		"0123456789abcdef0123456789abcdef01234567": true,
		strings.Repeat("ab", 32):                   true,
		"":                                         false,
		strings.Repeat("a", 39):                    false,
		strings.Repeat("a", 41):                    false,
		strings.Repeat("a", 63):                    false,
		strings.Repeat("a", 65):                    false,
		strings.Repeat("a", 104):                   false,
		strings.Repeat("A", 40):                    false,
		strings.Repeat("A", 64):                    false,
		strings.Repeat("g", 40):                    false,
		strings.Repeat("a", 40) + "\n":             false,
		strings.Repeat("a", 64) + "\n":             false,
		"\n" + strings.Repeat("a", 40):             false,
	} {
		if got := Valid(id); got != want {
			t.Errorf("Valid(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestZeroIsGitHubsZeroCommitOfEitherForm(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]bool{
		strings.Repeat("0", 40):       true,
		strings.Repeat("0", 64):       true,
		strings.Repeat("0", 39):       false,
		strings.Repeat("0", 63) + "1": false,
		strings.Repeat("a", 40):       false,
		"":                            false,
	} {
		if got := Zero(id); got != want {
			t.Errorf("Zero(%q) = %v, want %v", id, got, want)
		}
	}
}
