package contracts

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

// defaultBranchEditInput is GitHub's repository edited delivery for Acme/Widgets (GitHub id 3130,
// installation 2) with changes, or none where changes is nil.
func defaultBranchEditInput(changes map[string]any) GithubEnvelopeInput {
	body := map[string]any{
		"action": "edited",
		"repository": map[string]any{"id": float64(3130), "full_name": "Acme/Widgets", "name": "Widgets",
			"owner": map[string]any{"login": "Acme"}, "default_branch": "trunk"},
		"installation": map[string]any{"id": float64(2)},
		"sender":       map[string]any{"id": float64(1), "login": "octocat", "type": "User"},
	}
	if changes != nil {
		body["changes"] = changes
	}
	return GithubEnvelopeInput{Event: "repository", Delivery: "00000000-3130-4000-8000-00000000d0b1",
		EventID: "default-branch-event", TraceID: "default-branch-trace", Body: body}
}

func defaultBranchChanges() map[string]any {
	return map[string]any{"default_branch": map[string]any{"from": "master"}}
}

func defaultBranchPayload(t *testing.T, item Envelope) map[string]string {
	t.Helper()
	flat := map[string]string{}
	if err := json.Unmarshal([]byte(item.Payload), &flat); err != nil {
		t.Fatalf("the payload %s is no flat object of strings: %v", item.Payload, err)
	}
	return flat
}

// A repository edit that changes the default branch publishes one envelope on the repository's own
// subject kind repository_default_branch, a token no filter of main names and main's authority
// decoder does not read, whose payload names the repository, its GitHub id and its installation.
func TestARepositoryEditThatChangesTheDefaultBranchPublishesItsOwnKind(t *testing.T) {
	t.Parallel()
	input := defaultBranchEditInput(defaultBranchChanges())
	envelopes := GithubEnvelopes(input, "@legion")
	if len(envelopes) != 1 {
		t.Fatalf("a change of the default branch published %d envelopes, want one: %+v", len(envelopes), envelopes)
	}
	item := envelopes[0]
	tokens := strings.Split(item.Topic, ".")
	if item.Topic != GithubSubject("Acme", "Widgets", GitHubRepositoryDefaultBranchKind) || len(tokens) != 5 || tokens[4] != "repository_default_branch" {
		t.Fatalf("the envelope goes on %q; want the repository's subject of kind repository_default_branch", item.Topic)
	}
	if slices.Contains(GithubTopicKinds, tokens[4]) || IsGitHubAuthorityKind(tokens[4]) {
		t.Errorf("the kind %q is one of main's topic kinds or authority kinds; want a token of its own", tokens[4])
	}
	want := map[string]string{"kind": "repository_default_branch", "repo": "Acme/Widgets", "repository_id": "3130", "installation_id": "2"}
	if payload := defaultBranchPayload(t, item); !maps.Equal(payload, want) {
		t.Errorf("the payload is %v; want %v", payload, want)
	}
	if item.Source != "github" || item.SourceEventID != input.Delivery || item.DedupeKey != "github."+input.Delivery ||
		item.EventID != input.EventID || item.TraceID != input.TraceID {
		t.Errorf("the envelope is %+v; want source github, the delivery %s as its source event id and dedupe key, and the input's event and trace ids",
			item, input.Delivery)
	}
	if event, ok, err := DecodeGitHubAuthorityEvent(item); ok || err != nil {
		t.Errorf("main's authority decoder reads the envelope as %+v, %t, %v; want it not read", event, ok, err)
	}
}

// A repository edit that leaves the default branch (no changes, or changes to other fields, or a
// changes.default_branch of null) publishes no envelope. The same delivery with changes.default_branch
// publishes one, so the test can fail.
func TestARepositoryEditThatLeavesTheDefaultBranchPublishesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		changes map[string]any
	}{
		{name: "no changes"},
		{name: "a new description", changes: map[string]any{"description": map[string]any{"from": "old"}}},
		{name: "a new homepage and topics", changes: map[string]any{"homepage": map[string]any{"from": ""}, "topics": map[string]any{"from": []any{}}}},
		{name: "a changes.default_branch of null", changes: map[string]any{"default_branch": nil}},
	} {
		if envelopes := GithubEnvelopes(defaultBranchEditInput(row.changes), "@legion"); len(envelopes) != 0 {
			t.Errorf("%s published %d envelopes, the first on %s with payload %s; want none", row.name, len(envelopes), envelopes[0].Topic, envelopes[0].Payload)
		}
	}
	if envelopes := GithubEnvelopes(defaultBranchEditInput(defaultBranchChanges()), "@legion"); len(envelopes) != 1 {
		t.Fatalf("setup: a change of the default branch published %d envelopes, want one", len(envelopes))
	}
}

// A default-branch edit of a repository whose name or owner is the word unknown publishes its
// envelope under that name, as any other repository's does: the word is a name GitHub allows, not a
// name missing from the body.
func TestADefaultBranchEditOfARepositoryCalledUnknownPublishes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ owner, name string }{{"acme", "unknown"}, {"unknown", "widgets"}} {
		repo := row.owner + "/" + row.name
		input := defaultBranchEditInput(defaultBranchChanges())
		input.Body["repository"] = map[string]any{"id": float64(3130), "full_name": repo, "name": row.name,
			"owner": map[string]any{"login": row.owner}, "default_branch": "trunk"}
		envelopes := GithubEnvelopes(input, "@legion")
		subject := GithubSubject(row.owner, row.name, GitHubRepositoryDefaultBranchKind)
		if len(envelopes) != 1 || envelopes[0].Topic != subject {
			t.Errorf("a change of %s's default branch published %+v; want one envelope on %s", repo, envelopes, subject)
			continue
		}
		if payload := defaultBranchPayload(t, envelopes[0]); payload["repo"] != repo || payload["repository_id"] != "3130" {
			t.Errorf("the envelope of a change of %s's default branch carries %v; want the repository %s and its id 3130", repo, payload, repo)
		}
	}
}

// A default-branch edit whose body gives no owner or no name of the repository, in its full name
// or beside it, publishes nothing: no subject names the repository. The same edit that gives both
// publishes one envelope, so the test can fail.
func TestADefaultBranchEditMissingAnOwnerOrANamePublishesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		repository map[string]any
	}{
		{name: "a full name with no name, and no name beside it", repository: map[string]any{"id": float64(3130), "full_name": "Acme/",
			"owner": map[string]any{"login": "Acme"}}},
		{name: "a full name with no owner, and no owner beside it", repository: map[string]any{"id": float64(3130), "full_name": "/Widgets",
			"name": "Widgets"}},
		{name: "no full name, owner or name", repository: map[string]any{"id": float64(3130)}},
	} {
		input := defaultBranchEditInput(defaultBranchChanges())
		input.Body["repository"] = row.repository
		if envelopes := GithubEnvelopes(input, "@legion"); len(envelopes) != 0 {
			t.Errorf("%s published %d envelopes, the first on %q with payload %s; want none", row.name, len(envelopes), envelopes[0].Topic, envelopes[0].Payload)
		}
	}
	if envelopes := GithubEnvelopes(defaultBranchEditInput(defaultBranchChanges()), "@legion"); len(envelopes) != 1 {
		t.Fatalf("setup: a change of the default branch published %d envelopes, want one", len(envelopes))
	}
}

// The default-branch envelope carries no GitHub body, its cut or the marker of an omitted one, and no
// copy of it goes on the body subject, whatever the listener kept of the delivery's body.
func TestTheDefaultBranchEnvelopeCarriesNoBody(t *testing.T) {
	t.Parallel()
	projected := defaultBranchEditInput(defaultBranchChanges())
	projected.BodyProjection = `{"action":"edited","changes":{"default_branch":{"from":"master"}}}`
	projected.SlimBody = `{"action":"edited"}`
	omitted := defaultBranchEditInput(defaultBranchChanges())
	omitted.BodyOmitted, omitted.BodyBytes = "incomplete", 4096
	for name, input := range map[string]GithubEnvelopeInput{"a kept body": projected, "an omitted body": omitted} {
		envelopes := GithubEnvelopes(input, "@legion")
		if len(envelopes) != 1 {
			t.Errorf("%s: published %d envelopes, want one and no body copy", name, len(envelopes))
			continue
		}
		item := envelopes[0]
		if item.GithubEvent != "" || item.GithubBody != "" || item.GithubBodyOmitted != nil || item.PayloadRef != "" {
			t.Errorf("%s: the envelope carries github_event %q, github_body %q, github_body_omitted %+v, payload_ref %q; want none",
				name, item.GithubEvent, item.GithubBody, item.GithubBodyOmitted, item.PayloadRef)
		}
		if keys := slices.Sorted(maps.Keys(defaultBranchPayload(t, item))); !slices.Equal(keys, []string{"installation_id", "kind", "repo", "repository_id"}) {
			t.Errorf("%s: the payload holds %q; want only installation_id, kind, repo and repository_id", name, keys)
		}
	}
}

// Main's authority envelope of a repository edit is unchanged: main's normalizer gives an edit,
// with or without a change of the default branch, no authority payload, and no envelope goes on the
// repository's authority subject or decodes as an authority event. A rename, for contrast, publishes
// main's authority envelope there.
func TestTheAuthorityEnvelopeOfARepositoryEditIsMains(t *testing.T) {
	t.Parallel()
	authoritySubject := GithubSubject("Acme", "Widgets", GitHubAuthorityKindRepository)
	for name, input := range map[string]GithubEnvelopeInput{
		"an edit of the default branch": defaultBranchEditInput(defaultBranchChanges()),
		"an edit of the description":    defaultBranchEditInput(map[string]any{"description": map[string]any{"from": "old"}}),
	} {
		if payload := GithubEnvelope(input).Payload; payload != "" {
			t.Errorf("%s: main's envelope carries the payload %s; want none", name, payload)
		}
		for _, item := range GithubEnvelopes(input, "@legion") {
			if item.Topic == authoritySubject {
				t.Errorf("%s: published an envelope on the authority subject %s with payload %s", name, item.Topic, item.Payload)
			}
			if event, ok, err := DecodeGitHubAuthorityEvent(item); ok || err != nil {
				t.Errorf("%s: an envelope on %s decodes as the authority event %+v, %t, %v; want none", name, item.Topic, event, ok, err)
			}
		}
	}
	renamed := defaultBranchEditInput(nil)
	renamed.Body["action"] = "renamed"
	envelopes := GithubEnvelopes(renamed, "@legion")
	if len(envelopes) != 1 || envelopes[0].Topic != authoritySubject {
		t.Fatalf("setup: a rename published %+v; want one envelope on %s", envelopes, authoritySubject)
	}
	if event, ok, err := DecodeGitHubAuthorityEvent(envelopes[0]); !ok || err != nil || event.Action != "renamed" {
		t.Fatalf("setup: the rename's envelope decodes as %+v, %t, %v; want the authority event renamed", event, ok, err)
	}
}
