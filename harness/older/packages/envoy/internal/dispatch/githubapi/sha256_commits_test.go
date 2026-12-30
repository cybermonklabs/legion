package githubapi

import (
	"strings"
	"testing"
)

func TestAWorkflowRunsReadOfASHA256CommitIsOneCommits(t *testing.T) {
	t.Parallel()
	for query, want := range map[string]bool{
		"head_sha=" + strings.Repeat("c7", 32):                          true,
		"head_sha=" + strings.Repeat("C7", 32) + "&per_page=100&page=2": true,
		"head_sha=" + strings.Repeat("a", 40):                           true,
		"head_sha=" + strings.Repeat("a", 63):                           false,
		"head_sha=" + strings.Repeat("a", 65):                           false,
	} {
		if got := workflowRunsOfOneCommit(query); got != want {
			t.Errorf("workflowRunsOfOneCommit(%q) = %v, want %v", query, got, want)
		}
	}
}
