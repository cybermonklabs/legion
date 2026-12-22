package contracts

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// authorityEnvelopes is the envelopes the listener publishes for body, a delivery of event.
func authorityEnvelopes(t *testing.T, event string, body map[string]any) []Envelope {
	t.Helper()
	return GithubEnvelopes(GithubEnvelopeInput{Body: body, Delivery: "00000000-3130-4000-8000-00000000aaaa", Event: event, EventID: "e", TraceID: "t"}, "@legion")
}

// authorityAction is the delivery body of testdata/github-events/name with its action set to
// action.
func authorityAction(t *testing.T, name, action string) map[string]any {
	t.Helper()
	body := readGitHubEvent(t, name)
	body["action"] = action
	return body
}

// authorityCase is one delivery the listener publishes, and the event its envelope decodes to,
// with neither its action nor its delivery.
type authorityCase struct {
	event, action string
	body          map[string]any
	want          GitHubAuthorityEvent
}

// The listener publishes every repository action that can end a repository's authority, and
// each installation and authorization action that ends coverage or a grant: one envelope, on the
// kind's topic, whose payload decodes to the action it carries. The actions with no fixture of
// their own (created, archived, unarchived) are the privatized example with that action.
func TestGitHubAuthorityEventNormalizerPublishesEachActionThatEndsAuthority(t *testing.T) {
	t.Parallel()
	cases := []authorityCase{
		{event: "installation", action: "deleted", body: readGitHubEvent(t, "installation.deleted.provider-example.json"),
			want: GitHubAuthorityEvent{Kind: "installation", InstallationID: 2, RepositoryIDs: []int64{1296269}}},
		{event: "installation", action: "suspend", body: readGitHubEvent(t, "installation.suspend.provider-example.json"),
			want: GitHubAuthorityEvent{Kind: "installation", InstallationID: 16598467}},
		{event: "installation_repositories", action: "removed", body: readGitHubEvent(t, "installation_repositories.removed.provider-example.json"),
			want: GitHubAuthorityEvent{Kind: "installation_repositories", InstallationID: 2, RepositoryIDs: []int64{1296269}}},
		{event: "github_app_authorization", action: "revoked", body: readGitHubEvent(t, "github_app_authorization.revoked.provider-example.json"),
			want: GitHubAuthorityEvent{Kind: "github_app_authorization", GitHubUserID: 1}},
	}
	for _, action := range []string{"created", "deleted", "renamed", "transferred", "publicized", "privatized", "archived", "unarchived"} {
		cases = append(cases, authorityCase{event: "repository", action: action, body: authorityAction(t, "repository.privatized.provider-example.json", action),
			want: GitHubAuthorityEvent{Kind: "repository", RepositoryIDs: []int64{186853002}}})
	}
	for _, tc := range cases {
		t.Run(tc.event+"."+tc.action, func(t *testing.T) {
			t.Parallel()
			envelopes := authorityEnvelopes(t, tc.event, tc.body)
			if len(envelopes) != 1 {
				t.Fatalf("published %d envelopes, want one", len(envelopes))
			}
			if want := GithubSubject("unknown", "unknown", tc.event); tc.event != "repository" && envelopes[0].Topic != want {
				t.Errorf("topic %q, want %q: the delivery names no repository", envelopes[0].Topic, want)
			}
			if want := GithubSubject("Codertocat", "Hello-World", "repository"); tc.event == "repository" && envelopes[0].Topic != want {
				t.Errorf("topic %q, want %q", envelopes[0].Topic, want)
			}
			if envelopes[0].PayloadSummary == "" || !strings.HasPrefix(envelopes[0].PayloadSummary, tc.event+" "+tc.action) {
				t.Errorf("summary %q, want one that opens with %q", envelopes[0].PayloadSummary, tc.event+" "+tc.action)
			}
			got, ok, err := DecodeGitHubAuthorityEvent(envelopes[0])
			want := tc.want
			want.Action, want.Delivery = tc.action, envelopes[0].SourceEventID
			if err != nil || !ok || !reflect.DeepEqual(got, want) {
				t.Fatalf("DecodeGitHubAuthorityEvent = %+v, %v, %v; want %+v", got, ok, err, want)
			}
		})
	}
}

func TestGitHubAuthorityPublishesInstallationAccessGrants(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		kind, action, repositoryField string
		wantAll                       bool
	}{
		{"installation", "created", "repositories", false},
		{"installation_repositories", "added", "repositories_added", false},
		{"installation", "unsuspend", "", true},
	} {
		t.Run(test.kind+"."+test.action, func(t *testing.T) {
			body := authorityAction(t, "installation.deleted.provider-example.json", test.action)
			delete(body, "repositories")
			if test.repositoryField != "" {
				body[test.repositoryField] = []any{map[string]any{"id": 1296269, "full_name": "Octo/First"}}
			}
			envelopes := authorityEnvelopes(t, test.kind, body)
			if len(envelopes) != 1 {
				t.Fatalf("published %d installation access events, want one", len(envelopes))
			}
			got, ok, err := DecodeGitHubAuthorityEvent(envelopes[0])
			want := GitHubAuthorityEvent{Kind: test.kind, Action: test.action, InstallationID: 2,
				Delivery: envelopes[0].SourceEventID, EveryRepository: test.wantAll}
			if !test.wantAll {
				want.RepositoryIDs = []int64{1296269}
				want.RepositoryNames = []string{"octo/first"}
			}
			if err != nil || !ok || !reflect.DeepEqual(got, want) {
				t.Fatalf("DecodeGitHubAuthorityEvent = %+v, %v, %v; want %+v", got, ok, err, want)
			}
		})
	}
}

// An unrelated action or a delivery without the identity needed for invalidation publishes no event.
func TestGitHubAuthorityEventNormalizerPublishesNoOtherAction(t *testing.T) {
	t.Parallel()
	noRepositoryID := readGitHubEvent(t, "repository.privatized.provider-example.json")
	delete(mapValue(noRepositoryID["repository"]), "id")
	noInstallation := readGitHubEvent(t, "installation_repositories.removed.provider-example.json")
	delete(noInstallation, "installation")
	noSender := readGitHubEvent(t, "github_app_authorization.revoked.provider-example.json")
	delete(mapValue(noSender["sender"]), "id")
	for _, tc := range []struct {
		name, event string
		body        map[string]any
	}{
		{"repository edited", "repository", authorityAction(t, "repository.privatized.provider-example.json", "edited")},
		{"repository with no action", "repository", authorityAction(t, "repository.privatized.provider-example.json", "")},
		{"installation new_permissions_accepted", "installation", authorityAction(t, "installation.deleted.provider-example.json", "new_permissions_accepted")},
		{"github_app_authorization granted", "github_app_authorization", authorityAction(t, "github_app_authorization.revoked.provider-example.json", "granted")},
		{"repository with no id", "repository", noRepositoryID},
		{"installation_repositories with no installation", "installation_repositories", noInstallation},
		{"github_app_authorization with no user id", "github_app_authorization", noSender},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if envelopes := authorityEnvelopes(t, tc.event, tc.body); len(envelopes) != 0 {
				t.Fatalf("published %d envelopes, the first on %s with payload %s; want none", len(envelopes), envelopes[0].Topic, envelopes[0].Payload)
			}
		})
	}
}

// An installation delivery whose repository ids do not fit one field's text bound
// (maxEnvelopeTextRunes) is published with repositories_truncated in place of the list, as a flat
// object of strings, and decodes to an event that names every repository, so the intake ends
// more and never less than the delivery named.
func TestGitHubAuthorityEventInstallationListPastTheFieldBoundNamesEveryRepository(t *testing.T) {
	t.Parallel()
	body := readGitHubEvent(t, "installation.deleted.provider-example.json")
	var repositories []any
	for index := range 400 {
		repositories = append(repositories, map[string]any{"id": float64(1_000_000_000 + index), "full_name": "octocat/r" + strconv.Itoa(index)})
	}
	body["repositories"] = repositories
	envelopes := authorityEnvelopes(t, "installation", body)
	if len(envelopes) != 1 {
		t.Fatalf("published %d envelopes, want one", len(envelopes))
	}
	flat := map[string]string{}
	if err := json.Unmarshal([]byte(envelopes[0].Payload), &flat); err != nil {
		t.Fatalf("the payload %s is no flat object of strings: %v", envelopes[0].Payload, err)
	}
	if flat["repositories_truncated"] != "true" || flat["repository_ids"] != "" {
		t.Fatalf("payload %v, want repositories_truncated and no repository_ids", flat)
	}
	got, ok, err := DecodeGitHubAuthorityEvent(envelopes[0])
	want := GitHubAuthorityEvent{Kind: "installation", Action: "deleted", Delivery: envelopes[0].SourceEventID, InstallationID: 2, EveryRepository: true}
	if err != nil || !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("DecodeGitHubAuthorityEvent = %+v, %v, %v; want %+v", got, ok, err, want)
	}
}

// The decoder passes by every envelope that is not an authority event, with no error: one of
// another source, one whose payload is no JSON object, one with no kind or a kind that is not a
// string, and one of another kind. It refuses, with an error, a payload of an authority kind that
// does not hold what the kind needs, and an unknown field a newer listener adds changes nothing.
func TestGitHubAuthorityEventDecoderReadsOnlyItsKindsAndRefusesTheirMalformedPayloads(t *testing.T) {
	t.Parallel()
	envelope := func(source string, payload map[string]any) Envelope {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return Envelope{Source: source, SourceEventID: "delivery", Payload: string(raw)}
	}
	for _, tc := range []struct {
		name string
		item Envelope
	}{
		{"another source", envelope("agent", map[string]any{"kind": "repository", "action": "privatized", "repository_id": "1"})},
		{"a payload that is no object", Envelope{Source: "github", Payload: `["repository"]`}},
		{"an empty payload", Envelope{Source: "github"}},
		{"no kind", envelope("github", map[string]any{"action": "privatized", "repository_id": "1"})},
		{"a kind that is no string", envelope("github", map[string]any{"kind": 7, "action": "privatized"})},
		{"a pull request", envelope("github", map[string]any{"kind": "pr", "action": "opened", "repo": "acme/widgets"})},
	} {
		if got, ok, err := DecodeGitHubAuthorityEvent(tc.item); ok || err != nil || !reflect.DeepEqual(got, GitHubAuthorityEvent{}) {
			t.Errorf("%s: DecodeGitHubAuthorityEvent = %+v, %v, %v; want no event and no error", tc.name, got, ok, err)
		}
	}
	for _, tc := range []struct {
		name    string
		payload map[string]any
	}{
		{"a repository event with no action", map[string]any{"kind": "repository", "repository_id": "1"}},
		{"a repository event with no repository id", map[string]any{"kind": "repository", "action": "privatized"}},
		{"a repository event whose id is zero", map[string]any{"kind": "repository", "action": "privatized", "repository_id": "0"}},
		{"a repository event whose id is a number", map[string]any{"kind": "repository", "action": "privatized", "repository_id": 1}},
		{"a repository event whose installation id is no id", map[string]any{"kind": "repository", "action": "privatized", "repository_id": "1", "installation_id": "one"}},
		{"an installation event with no installation id", map[string]any{"kind": "installation", "action": "deleted", "repository_ids": "1"}},
		{"an installation event whose list holds an empty id", map[string]any{"kind": "installation", "action": "deleted", "installation_id": "2", "repository_ids": "1,,3"}},
		{"an installation event whose list holds a name", map[string]any{"kind": "installation_repositories", "action": "removed", "installation_id": "2", "repository_ids": "1,acme/widgets"}},
		{"an installation event whose truncation is not true", map[string]any{"kind": "installation", "action": "deleted", "installation_id": "2", "repositories_truncated": "yes"}},
		{"an authorization event with no user id", map[string]any{"kind": "github_app_authorization", "action": "revoked"}},
		{"an authorization event whose user id is negative", map[string]any{"kind": "github_app_authorization", "action": "revoked", "github_user_id": "-1"}},
	} {
		if got, ok, err := DecodeGitHubAuthorityEvent(envelope("github", tc.payload)); err == nil || ok {
			t.Errorf("%s: DecodeGitHubAuthorityEvent = %+v, %v, %v; want an error", tc.name, got, ok, err)
		}
	}
	got, ok, err := DecodeGitHubAuthorityEvent(envelope("github", map[string]any{
		"kind": "installation_repositories", "action": "removed", "installation_id": "2", "repository_ids": "1296269,7",
		"account": "octocat", "zz_optional_field": "a field a newer listener adds",
	}))
	want := GitHubAuthorityEvent{Kind: "installation_repositories", Action: "removed", Delivery: "delivery", InstallationID: 2, RepositoryIDs: []int64{1296269, 7}}
	if err != nil || !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("DecodeGitHubAuthorityEvent = %+v, %v, %v; want %+v", got, ok, err, want)
	}
}
