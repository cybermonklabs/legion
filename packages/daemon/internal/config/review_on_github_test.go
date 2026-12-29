package config

import (
	"strings"
	"testing"
)

func reviewOnGitHubFile(value string) string {
	if value == "" {
		return minimalFile
	}
	return strings.Replace(minimalFile, "  DEMO: {}\n", "  DEMO: {review_on_github: "+value+"}\n", 1)
}

func TestProjectReviewOnGitHub(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		name, value string
		refusal     string
		comment     bool
	}{
		{name: "no key at all"},
		{name: "approve", value: "approve"},
		{name: "comment", value: "comment", comment: true},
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
			if got := cfg.Projects["DEMO"].CommentReviews; got != tc.comment {
				t.Fatalf("CommentReviews = %t, want %t", got, tc.comment)
			}
		})
	}
}
