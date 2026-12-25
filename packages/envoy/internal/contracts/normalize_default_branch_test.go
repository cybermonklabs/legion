package contracts

import "testing"

// The pr and push payloads carry the repository's default branch as GitHub's body names it
// (repository.default_branch), and none where the body names none. Each row wants the branch the
// body it publishes names: octokit's recorded examples as recorded, renamed so that the default
// branch is neither the pull request's base nor the push's master_branch, and with the field
// removed. Mutant: the base ref or master_branch read in place of default_branch, which the
// renamed rows fail.
func TestNormalizedPullRequestAndPushCarryTheDefaultBranch(t *testing.T) {
	t.Parallel()
	renamed := func(body map[string]any) { mapValue(body["repository"])["default_branch"] = "trunk" }
	unnamed := func(body map[string]any) { delete(mapValue(body["repository"]), "default_branch") }
	for _, tc := range []struct {
		name, event, fixture, kind string
		edit                       func(map[string]any)
	}{
		{"pull_request opened", "pull_request", "pull_request-opened", "pr", nil},
		{"pull_request synchronize", "pull_request", "pull_request-synchronize", "pr", nil},
		{"pull_request closed", "pull_request", "pull_request-closed", "pr", nil},
		{"push", "push", "push", "push", nil},
		{"a pull request whose default branch is not its base", "pull_request", "pull_request-opened", "pr", renamed},
		{"a push whose default branch is not its master_branch", "push", "push", "push", renamed},
		{"a pull request whose body names no default branch", "pull_request", "pull_request-opened", "pr", unnamed},
		{"a push whose body names no default branch", "push", "push", "push", unnamed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := recordedGitHubBody(t, tc.fixture)
			if tc.edit != nil {
				tc.edit(body)
			}
			want, named := mapValue(body["repository"])["default_branch"].(string)
			if tc.edit == nil && (!named || want == "") {
				t.Fatalf("the recorded %s names no repository.default_branch", tc.fixture)
			}
			published := GithubEnvelopes(GithubEnvelopeInput{Event: tc.event, Delivery: "d", EventID: "e", TraceID: "t", Body: body}, "@legion")
			if len(published) == 0 {
				t.Fatalf("the listener published no envelope of the %s body", tc.event)
			}
			for _, envelope := range published {
				payload := decodePayload(t, envelope.Payload)
				if payload["kind"] != tc.kind {
					t.Fatalf("the payload on %s is of kind %q, want %q", envelope.Topic, payload["kind"], tc.kind)
				}
				if got, present := payload["default_branch"]; got != want || present != named {
					t.Errorf("the payload on %s carries default_branch %q (present %t), want %q (present %t)", envelope.Topic, got, present, want, named)
				}
			}
		})
	}
}
