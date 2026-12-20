package config

import (
	"strings"
	"testing"
)

// reviewOnGitHubFile is minimalFile with value as DEMO's `review_on_github`, and minimalFile
// itself for the empty value, which is the project that names no key.
func reviewOnGitHubFile(value string) string {
	if value == "" {
		return minimalFile
	}
	return strings.Replace(minimalFile, "  DEMO: {}\n", "  DEMO: {review_on_github: "+value+"}\n", 1)
}

// projects.<KEY>.review_on_github is `approve` where the file names none or names `approve`: the
// reviewer's APPROVE or REQUEST_CHANGES decides its round, as before the key. `comment` is refused
// while the reviewer cannot send its verdict at its completion, since a round whose GitHub review
// decides nothing would then have nothing to decide it. Every other word is refused naming the key,
// and naming the word only where it has a key's shape (keyShape), as production_check's words are.
func TestProjectReviewOnGitHubIsApproveAndRefusesCommentUntilTheVerdict(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		name, value string
		refusal     string
	}{
		{name: "no key at all"},
		{name: "approve", value: "approve"},
		{name: "comment", value: "comment", refusal: "projects.DEMO.review_on_github: comment is refused by this release: the reviewer cannot yet send its verdict at its completion (INFRA-4192, task t-w-verdict), and at comment no review of the review App decides a round, so every round would stay undecided; write approve or remove the key"},
		{name: "another word", value: "request_changes", refusal: `projects.DEMO.review_on_github must be approve or comment (got "request_changes")`},
		{name: "a token", value: token,
			refusal: "projects.DEMO.review_on_github at line 7 has no key's shape (" + keyShapeWords + "): it must be approve or comment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, reviewOnGitHubFile(tc.value)), noEnv)
			if tc.refusal != "" {
				if err == nil || err.Error() != tc.refusal {
					t.Fatalf("Load error = %v, want %q", err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Projects["DEMO"].CommentReviews {
				t.Fatal("CommentReviews = true, want the approving reviews of approve")
			}
		})
	}
}
