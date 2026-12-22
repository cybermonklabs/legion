package contracts

import (
	"testing"
)

// TestGithubPayloadPushCarriesGitHubsPushTime: a push's payload carries repository.pushed_at, the
// time GitHub gives the push, as RFC 3339 in UTC, which the merge window's decision journal takes
// as the time of a push to the default branch. GitHub sends it as Unix seconds in a push event and
// as RFC 3339 text elsewhere; a push with none carries no key.
func TestGithubPayloadPushCarriesGitHubsPushTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		pushedAt any
		want     string
	}{
		{"unix seconds", float64(1765982102), "2025-12-17T14:35:02Z"},
		{"RFC 3339 text", "2026-12-17T16:52:31Z", "2026-12-17T16:52:31Z"},
		{"none", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repository := map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}}
			if tc.pushedAt != nil {
				repository["pushed_at"] = tc.pushedAt
			}
			payload := decodePayload(t, GithubEnvelope(GithubEnvelopeInput{Event: "push", Delivery: "d", EventID: "e", TraceID: "t", Body: map[string]any{
				"ref": "refs/heads/main", "after": "after", "before": "before", "repository": repository,
			}}).Payload)
			got, present := payload["pushed_at"]
			if got != tc.want || present != (tc.want != "") {
				t.Fatalf("pushed_at = %q (present %t), want %q", got, present, tc.want)
			}
		})
	}
}

func TestGitHubEventsCarryResultsBranchEvidence(t *testing.T) {
	t.Parallel()
	const (
		before = "1111111111111111111111111111111111111111"
		after  = "2222222222222222222222222222222222222222"
	)
	repository := map[string]any{
		"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"},
		"default_branch": "main",
	}
	pull := decodePayload(t, GithubEnvelope(GithubEnvelopeInput{Event: "pull_request", Delivery: "d", EventID: "e", TraceID: "t", Body: map[string]any{
		"action": "opened", "number": float64(4), "repository": repository,
		"pull_request": map[string]any{"head": map[string]any{"sha": after}},
	}}).Payload)
	if got := pull["default_branch"]; got != "main" {
		t.Errorf("pull request default_branch = %q, want main", got)
	}
	for _, row := range []struct {
		name   string
		forced any
		ids    []any
		want   string
	}{
		{"whole forward push", false, []any{map[string]any{"id": after}}, after},
		{"forced", true, []any{map[string]any{"id": after}}, ""},
		{"missing force marker", nil, []any{map[string]any{"id": after}}, ""},
		{"no final head", false, []any{map[string]any{"id": before}}, ""},
		{"at the truncation limit", false, make([]any, 2048), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			payload := decodePayload(t, GithubEnvelope(GithubEnvelopeInput{Event: "push", Delivery: "d", EventID: "e", TraceID: "t", Body: map[string]any{
				"ref": "refs/heads/main", "after": after, "before": before, "repository": repository,
				"commits": row.ids, "forced": row.forced,
			}}).Payload)
			if got := payload["default_branch"]; got != "main" {
				t.Errorf("push default_branch = %q, want main", got)
			}
			if got := payload["complete_commit_shas"]; got != row.want {
				t.Errorf("complete_commit_shas = %q, want %q", got, row.want)
			}
		})
	}
}
