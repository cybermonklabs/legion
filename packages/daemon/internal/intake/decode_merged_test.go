package intake

import (
	"testing"
	"time"
)

func TestDecodeMergedCarriesItsBase(t *testing.T) {
	t.Parallel()
	const base = "legion/ACME-0"
	const mergedAt = "2026-11-30T10:00:00Z"
	decoded, err := decodeMessage("notifications.github.sjawhar.legion.pr.42", "CAPTURE", capturedRepositories,
		githubEventEnvelope(t, "stacked-merge", map[string]any{
			"kind": "pr", "action": "closed", "number": "42", "merged": "true",
			"head_ref": "legion/ACME-1", "head_repo": "sjawhar/legion", "head_sha": "head-1", "base_ref": base, "merge_commit_sha": "merge-1",
			"merged_at": mergedAt, "updated_at": "2026-11-30T10:05:00Z",
		}), nil)
	if err != nil {
		t.Fatal(err)
	}
	merged, ok := decoded.Fact.(PullRequestMerged)
	if !ok {
		t.Fatalf("decoded fact is %T, want PullRequestMerged", decoded.Fact)
	}
	if merged.Base != base {
		t.Fatalf("merged base = %q, want %q", merged.Base, base)
	}
	if got := merged.MergedAt.Format(time.RFC3339); got != mergedAt {
		t.Fatalf("merged time = %q, want %q", got, mergedAt)
	}
}
