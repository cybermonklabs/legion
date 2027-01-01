package contracts

import (
	"reflect"
	"testing"
)

func defaultBranchEdit(t *testing.T, from, to string) map[string]any {
	t.Helper()
	body := authorityAction(t, "repository.privatized.provider-example.json", "edited")
	body["changes"] = map[string]any{"default_branch": map[string]any{"from": from}}
	mapValue(body["repository"])["default_branch"] = to
	return body
}

// GitHub's `repository` `edited` event that changes the default branch reaches Dispatch: the
// normalizer relays it on the repository's subject with the repository's immutable ID and both
// branches, and Dispatch reads it as a default-branch change (ruling 213 item 5), not as an
// authority event, so it ends no authority. Only GitHub's own envelope is a change. An edit of
// anything else is still not relayed (TestGitHubAuthorityEventNormalizerPublishesNoOtherAction).
//
// Fails where the normalizer drops every `edited` action: no envelope.
func TestTheNormalizerRelaysADefaultBranchChange(t *testing.T) {
	t.Parallel()
	envelopes := authorityEnvelopes(t, "repository", defaultBranchEdit(t, "main", "stable"))
	if len(envelopes) != 1 {
		t.Fatalf("published %d envelopes for a default-branch change, want one", len(envelopes))
	}
	if want := GithubSubject("Codertocat", "Hello-World", "repository"); envelopes[0].Topic != want {
		t.Errorf("topic %q, want %q", envelopes[0].Topic, want)
	}
	got, ok, err := DecodeGitHubDefaultBranchChange(envelopes[0])
	want := GitHubDefaultBranchChange{Delivery: envelopes[0].SourceEventID, Repo: "Codertocat/Hello-World", RepositoryID: 186853002, From: "main", To: "stable"}
	if err != nil || !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("DecodeGitHubDefaultBranchChange = %+v, %v, %v; want %+v", got, ok, err, want)
	}
	if event, ok, err := DecodeGitHubAuthorityEvent(envelopes[0]); ok || err != nil {
		t.Fatalf("DecodeGitHubAuthorityEvent = %+v, %v, %v; want no authority event: a default-branch change ends no authority", event, ok, err)
	}
	other := envelopes[0]
	other.Source = "agent"
	if got, ok, err := DecodeGitHubDefaultBranchChange(other); ok || err != nil {
		t.Fatalf("an envelope GitHub did not send decodes as %+v, %v, %v; want no change", got, ok, err)
	}
	for _, event := range []string{"renamed", "privatized"} {
		envelope := authorityEnvelopes(t, "repository", authorityAction(t, "repository.privatized.provider-example.json", event))[0]
		if got, ok, err := DecodeGitHubDefaultBranchChange(envelope); ok || err != nil {
			t.Fatalf("a repository %s event decodes as %+v, %v, %v; want no default-branch change", event, got, ok, err)
		}
	}
	for name, body := range map[string]map[string]any{
		"no branch it changed to": defaultBranchEdit(t, "main", ""),
		"no branch it changed from": func() map[string]any {
			body := defaultBranchEdit(t, "main", "stable")
			delete(body, "changes")
			return body
		}(),
	} {
		if envelopes := authorityEnvelopes(t, "repository", body); len(envelopes) != 0 {
			t.Errorf("an edit with %s published %d envelopes, want none", name, len(envelopes))
		}
	}
}
