package main

import (
	"strings"
	"testing"
)

func TestLintInvocationArtifactUsesThePlanEntry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ entry, want string }{
		{"lint", "bazel-results-lint-lint-1"},
		{"lint-custom", "bazel-results-lint-lint-custom-1"},
	} {
		t.Run(tc.entry, func(t *testing.T) {
			got, err := invocationArtifactName("lint", []planEntry{{Entry: tc.entry}})
			if err != nil || got != tc.want {
				t.Fatalf("artifact=%q err=%v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestLintInvocationArtifactRequiresOnePlanEntry(t *testing.T) {
	t.Parallel()
	for _, entries := range [][]planEntry{nil, {{Entry: ""}}, {{Entry: "lint"}, {Entry: "another"}}} {
		if _, err := invocationArtifactName("lint", entries); err == nil {
			t.Fatalf("unreadable lint plan accepted: %+v", entries)
		}
	}
}

func TestLintInvocationArtifactRejectsTheOldName(t *testing.T) {
	t.Parallel()
	client := apiClient{}
	_, err := client.jobCacheInvocations(t.Context(), "acme/widgets", job{Name: "lint"}, []artifact{{ID: 1, Name: "bazel-results-lint-1"}}, []planEntry{{Entry: "lint"}})
	if err == nil || !strings.Contains(err.Error(), "bazel-results-lint-lint-1") {
		t.Fatalf("old artifact name is not rejected: %v", err)
	}
}
