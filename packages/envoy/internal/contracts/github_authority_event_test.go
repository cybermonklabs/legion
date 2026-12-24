package contracts

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func authorityEnvelopes(t *testing.T, event string, body map[string]any) []Envelope {
	t.Helper()
	return GithubEnvelopes(GithubEnvelopeInput{Body: body, Delivery: "00000000-3130-4000-8000-00000000aaaa", Event: event, EventID: "e", TraceID: "t"}, "@legion")
}

func authorityAction(t *testing.T, name, action string) map[string]any {
	t.Helper()
	body := readGitHubEvent(t, name)
	body["action"] = action
	return body
}

type authorityCase struct {
	event, action string
	body          map[string]any
	want          GitHubAuthorityEvent
}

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

// TestGitHubAuthorityEventNormalizerPublishesGrantsThatEndNothing: an installation's creation,
// unsuspension and added repositories are published on their kind's subject with no field a
// Dispatch of the previous release ends authority by.
func TestGitHubAuthorityEventNormalizerPublishesGrantsThatEndNothing(t *testing.T) {
	t.Parallel()
	added := readGitHubEvent(t, "installation_repositories.removed.provider-example.json")
	added["action"] = "added"
	added["repositories_added"], added["repositories_removed"] = added["repositories_removed"], []any{}
	for _, tc := range []struct {
		name, event, listed string
		body                map[string]any
	}{
		{name: "installation created", event: "installation", body: authorityAction(t, "installation.deleted.provider-example.json", "created")},
		{name: "installation unsuspend", event: "installation", body: authorityAction(t, "installation.suspend.provider-example.json", "unsuspend")},
		{name: "installation_repositories added", event: "installation_repositories", listed: "repositories_added", body: added},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			envelopes := authorityEnvelopes(t, tc.event, tc.body)
			if len(envelopes) != 1 {
				t.Fatalf("published %d envelopes, want one", len(envelopes))
			}
			if want := GithubSubject("unknown", "unknown", tc.event); envelopes[0].Topic != want {
				t.Errorf("topic %q, want %q", envelopes[0].Topic, want)
			}
			flat := map[string]string{}
			if err := json.Unmarshal([]byte(envelopes[0].Payload), &flat); err != nil {
				t.Fatalf("the payload %s is no flat object of strings: %v", envelopes[0].Payload, err)
			}
			installation := tc.body["installation"].(map[string]any)
			wantInstallation := strconv.FormatInt(int64(installation["id"].(float64)), 10)
			wantAccount := installation["account"].(map[string]any)["login"].(string)
			if flat["kind"] != tc.event || flat["action"] != tc.body["action"] || flat["installation_id"] != wantInstallation || flat["account"] != wantAccount {
				t.Errorf("payload %v, want kind %s, action %s, installation_id %s and account %s", flat, tc.event, tc.body["action"], wantInstallation, wantAccount)
			}
			for _, ending := range []string{"repository_ids", "repositories_truncated"} {
				if _, present := flat[ending]; present {
					t.Errorf("payload %v names %s, by which a Dispatch of the previous release ends authority", flat, ending)
				}
			}
			var ids []string
			if tc.listed != "" {
				for _, repository := range tc.body[tc.listed].([]any) {
					ids = append(ids, strconv.FormatInt(int64(repository.(map[string]any)["id"].(float64)), 10))
				}
			}
			if listed, present := flat["added_repository_ids"]; present != (tc.listed != "") || listed != strings.Join(ids, ",") {
				t.Errorf("payload %v names added repositories %q (present %t), want %q", flat, listed, present, strings.Join(ids, ","))
			}
			got, ok, err := DecodeGitHubAuthorityEvent(envelopes[0])
			if err != nil || !ok || got.RepositoryIDs != nil || got.EveryRepository || got.GitHubUserID != 0 {
				t.Fatalf("DecodeGitHubAuthorityEvent = %+v, %v, %v; want the event, naming nothing to end", got, ok, err)
			}
		})
	}
}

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
