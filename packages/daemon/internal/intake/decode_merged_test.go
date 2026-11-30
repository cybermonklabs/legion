package intake

import "testing"

func TestDecodeMergedCarriesItsBase(t *testing.T) {
	t.Parallel()
	const base = "legion/ACME-0"
	decoded, err := decodeMessage("notifications.github.sjawhar.legion.pr.42", "CAPTURE", capturedRepositories,
		githubEventEnvelope(t, "stacked-merge", map[string]any{
			"kind": "pr", "action": "closed", "number": "42", "merged": "true",
			"head_ref": "legion/ACME-1", "head_sha": "head-1", "base_ref": base, "merge_commit_sha": "merge-1",
		}))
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
}
