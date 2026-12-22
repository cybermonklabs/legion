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

func TestProjectReviewOnGitHubDefaultsToApproveAndRefusesInvalidValues(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		name, value string
		refusal     string
	}{
		{name: "no key at all"},
		{name: "approve", value: "approve"},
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

func TestAProjectAtReviewOnGitHubCommentLoads(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, reviewOnGitHubFile("comment")), noEnv)
	if err != nil {
		t.Fatalf("Load review_on_github: comment: %v", err)
	}
	if !cfg.Projects["DEMO"].CommentReviews {
		t.Fatal("the configured project does not use comment reviews")
	}
}
