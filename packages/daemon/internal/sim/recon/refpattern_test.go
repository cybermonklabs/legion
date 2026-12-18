package recon_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/recon"
)

// A supported ref pattern matches the whole ref; a single star cannot consume
// a slash, while a double star can. Unsupported syntax is not a clean mismatch.
func TestRefPatternsMatchOnlyTheirSupportedSubset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		pattern       string
		branch        string
		defaultBranch string
		matched       bool
		supported     bool
	}{
		{"default branch", "~DEFAULT_BRANCH", "main", "main", true, true},
		{"not default", "~DEFAULT_BRANCH", "feature", "main", false, true},
		{"default unknown", "~DEFAULT_BRANCH", "main", "", false, false},
		{"all", "~ALL", "feature/topic", "main", true, true},
		{"literal", "refs/heads/main", "main", "main", true, true},
		{"literal is anchored", "refs/heads/main", "main-old", "main", false, true},
		{"no implicit prefix", "main", "main", "main", false, true},
		{"star", "refs/heads/*", "feature", "main", true, true},
		{"star stops at slash", "refs/heads/*", "feature/topic", "main", false, true},
		{"star consumes empty", "refs/heads/topic*", "topic", "main", true, true},
		{"double star", "refs/heads/**", "feature/topic", "main", true, true},
		{"double star zero directories", "refs/heads/**/fix", "fix", "main", true, true},
		{"double star zero directories with suffix", "refs/heads/**/fix*", "fix-1", "main", true, true},
		{"double star suffix", "refs/heads/**/fix", "release/old/fix", "main", true, true},
		{"several wildcards", "refs/heads/release*/**/fix*", "release-1/old/topic/fix-2", "main", true, true},
		{"single nested wildcard", "refs/heads/release/*/fix", "release/old/topic/fix", "main", false, true},
		{"punctuation is literal", "refs/heads/release.1+", "release.1+", "main", true, true},
		{"punctuation is not regex", "refs/heads/release.1+", "releaseX11", "main", false, true},
		{"character class", "refs/heads/[ab]", "a", "main", false, false},
		{"question", "refs/heads/mai?", "main", "main", false, false},
		{"braces", "refs/heads/{main,release}", "main", "main", false, false},
		{"escape", `refs/heads/\*`, "main", "main", false, false},
		{"unknown token", "~OTHER", "main", "main", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			matched, supported := recon.MatchRef(tc.pattern, tc.branch, tc.defaultBranch)
			if matched != tc.matched || supported != tc.supported {
				t.Fatalf("MatchRef(%q, %q, %q) = %v, %v; want %v, %v", tc.pattern, tc.branch, tc.defaultBranch, matched, supported, tc.matched, tc.supported)
			}
		})
	}
}
