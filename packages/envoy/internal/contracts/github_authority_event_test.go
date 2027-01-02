package contracts

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/sjawhar/envoy/listenerwire"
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

func installationAccount(body map[string]any) string {
	installation, _ := body["installation"].(map[string]any)
	account, _ := installation["account"].(map[string]any)
	login, _ := account["login"].(string)
	return login
}

func TestGitHubAuthorityEventNormalizerPublishesEachAuthorityAction(t *testing.T) {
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
		{event: "installation", action: "created", body: readGitHubEvent(t, "installation.created.provider-example.json"),
			want: GitHubAuthorityEvent{Kind: "installation", InstallationID: 957387, RepositoryIDs: []int64{186853002}}},
		{event: "installation", action: "new_permissions_accepted", body: readGitHubEvent(t, "installation.new_permissions_accepted.provider-example.json"),
			want: GitHubAuthorityEvent{Kind: "installation", InstallationID: 957387, RepositoryIDs: []int64{186853002}}},
		{event: "installation", action: "unsuspend", body: readGitHubEvent(t, "installation.unsuspend.provider-example.json"),
			want: GitHubAuthorityEvent{Kind: "installation", InstallationID: 16598467}},
		{event: "installation_repositories", action: "added", body: readGitHubEvent(t, "installation_repositories.added.provider-example.json"),
			want: GitHubAuthorityEvent{Kind: "installation_repositories", InstallationID: 957387, RepositoryIDs: []int64{186853007}, AddedRepositories: []string{"Codertocat/Space"}}},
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
			if strings.HasPrefix(tc.event, "installation") {
				want.Account = installationAccount(tc.body)
			}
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
	grantWithNoInstallation := readGitHubEvent(t, "installation.created.provider-example.json")
	delete(grantWithNoInstallation, "installation")
	noSender := readGitHubEvent(t, "github_app_authorization.revoked.provider-example.json")
	delete(mapValue(noSender["sender"]), "id")
	for _, tc := range []struct {
		name, event string
		body        map[string]any
	}{
		{"repository edited", "repository", authorityAction(t, "repository.privatized.provider-example.json", "edited")},
		{"repository with no action", "repository", authorityAction(t, "repository.privatized.provider-example.json", "")},
		{"github_app_authorization granted", "github_app_authorization", authorityAction(t, "github_app_authorization.revoked.provider-example.json", "granted")},
		{"installation edited", "installation", authorityAction(t, "installation.created.provider-example.json", "edited")},
		{"installation_repositories edited", "installation_repositories", authorityAction(t, "installation_repositories.added.provider-example.json", "edited")},
		{"installation created with no installation", "installation", grantWithNoInstallation},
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
// unsuspension and acceptance of new permissions, and added repositories, are published on their
// kind's subject with the installation's account, added repositories also with their names, and
// decode to a grant, on which a reader ends nothing.
func TestGitHubAuthorityEventNormalizerPublishesGrantsThatEndNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, event string
		body        map[string]any
		added       []string
	}{
		{name: "installation created", event: "installation", body: readGitHubEvent(t, "installation.created.provider-example.json")},
		{name: "installation unsuspend", event: "installation", body: readGitHubEvent(t, "installation.unsuspend.provider-example.json")},
		{name: "installation new_permissions_accepted", event: "installation", body: readGitHubEvent(t, "installation.new_permissions_accepted.provider-example.json")},
		{name: "installation_repositories added", event: "installation_repositories", body: readGitHubEvent(t, "installation_repositories.added.provider-example.json"),
			added: []string{"Codertocat/Space"}},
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
			if names, listed := flat["added_repositories"]; listed != (tc.added != nil) || names != strings.Join(tc.added, ",") {
				t.Errorf("payload %v, want added_repositories %q", flat, strings.Join(tc.added, ","))
			}
			got, ok, err := DecodeGitHubAuthorityEvent(envelopes[0])
			if err != nil || !ok || !got.Grants() || got.GitHubUserID != 0 || got.Account != wantAccount || !reflect.DeepEqual(got.AddedRepositories, tc.added) {
				t.Fatalf("DecodeGitHubAuthorityEvent = %+v, %v, %v; want a grant of account %s naming the added repositories %v", got, ok, err, wantAccount, tc.added)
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
	want := GitHubAuthorityEvent{Kind: "installation", Action: "deleted", Delivery: envelopes[0].SourceEventID, InstallationID: 2, Account: installationAccount(body), EveryRepository: true}
	if err != nil || !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("DecodeGitHubAuthorityEvent = %+v, %v, %v; want %+v", got, ok, err, want)
	}
}

func publishedAuthorityEnvelope(t *testing.T, event string, body map[string]any) Envelope {
	t.Helper()
	envelopes := authorityEnvelopes(t, event, body)
	if len(envelopes) != 1 {
		t.Fatalf("a %s %s delivery published %d envelopes, want one", event, body["action"], len(envelopes))
	}
	return envelopes[0]
}

func TestGitHubAuthorityEventGrantsReachTheDaemonsInstallationSubjects(t *testing.T) {
	t.Parallel()
	heard := func(subject string) bool {
		return slices.ContainsFunc(listenerwire.GitHubInstallationSubjects(), func(filter string) bool {
			return server.SubjectMatchesFilter(subject, filter)
		})
	}
	for _, tc := range []struct{ event, name string }{
		{"installation", "installation.created.provider-example.json"},
		{"installation", "installation.new_permissions_accepted.provider-example.json"},
		{"installation", "installation.unsuspend.provider-example.json"},
		{"installation_repositories", "installation_repositories.added.provider-example.json"},
	} {
		envelope := publishedAuthorityEnvelope(t, tc.event, readGitHubEvent(t, tc.name))
		if !heard(envelope.Topic) {
			t.Errorf("%s: topic %q is outside the daemon's installation subjects %v", tc.name, envelope.Topic, listenerwire.GitHubInstallationSubjects())
		}
		if event, ok, err := DecodeGitHubAuthorityEvent(envelope); err != nil || !ok || !event.Grants() {
			t.Errorf("%s: DecodeGitHubAuthorityEvent = %+v, %v, %v; want a grant", tc.name, event, ok, err)
		}
	}
	for _, subject := range []string{GithubSubject("acme", "widgets", "repository"), GithubSubject("unknown", "unknown", "github_app_authorization"), "notifications.github.repository_cache"} {
		if heard(subject) {
			t.Errorf("the daemon's installation subjects reach %s", subject)
		}
	}
}

func TestGitHubAuthorityEventRepositoriesEventListsTheRepositoriesItsActionMoved(t *testing.T) {
	t.Parallel()
	body := readGitHubEvent(t, "installation_repositories.added.provider-example.json")
	body["repositories_added"] = []any{map[string]any{"id": float64(11)}, map[string]any{"id": float64(12)}}
	body["repositories_removed"] = []any{map[string]any{"id": float64(21)}}
	body["repositories"] = []any{map[string]any{"id": float64(31)}}
	for action, want := range map[string][]int64{"added": {11, 12}, "removed": {21}} {
		body["action"] = action
		got, ok, err := DecodeGitHubAuthorityEvent(publishedAuthorityEnvelope(t, "installation_repositories", body))
		if err != nil || !ok || !reflect.DeepEqual(got.RepositoryIDs, want) || got.EveryRepository {
			t.Errorf("%s: DecodeGitHubAuthorityEvent = %+v, %v, %v; want the repositories %v", action, got, ok, err, want)
		}
	}
}

func TestGitHubAuthorityEventAddedListPastTheFieldBoundNamesEveryRepository(t *testing.T) {
	t.Parallel()
	body := readGitHubEvent(t, "installation_repositories.added.provider-example.json")
	var repositories []any
	var names []string
	for index := range 400 {
		repositories = append(repositories, map[string]any{"id": float64(1_000_000_000 + index), "full_name": "octocat/r" + strconv.Itoa(index)})
		names = append(names, "octocat/r"+strconv.Itoa(index))
	}
	body["repositories_added"] = repositories
	item := publishedAuthorityEnvelope(t, "installation_repositories", body)
	flat := map[string]string{}
	if err := json.Unmarshal([]byte(item.Payload), &flat); err != nil {
		t.Fatalf("the payload %s is no flat object of strings: %v", item.Payload, err)
	}
	if flat["repositories_truncated"] != "true" || flat["repository_ids"] != "" {
		t.Fatalf("payload %v, want repositories_truncated and no repository_ids", flat)
	}
	got, ok, err := DecodeGitHubAuthorityEvent(item)
	want := GitHubAuthorityEvent{Kind: "installation_repositories", Action: "added", Delivery: item.SourceEventID,
		InstallationID: 957387, Account: installationAccount(body), EveryRepository: true, AddedRepositories: names}
	if err != nil || !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("DecodeGitHubAuthorityEvent = %+v, %v, %v; want %+v", got, ok, err, want)
	}
}

func TestGitHubAuthorityEventListOfTheFieldBoundIsWholeAndOneCharacterPastIsTruncated(t *testing.T) {
	t.Parallel()
	body := readGitHubEvent(t, "installation_repositories.added.provider-example.json")
	for _, tc := range []struct {
		last      int64
		length    int
		truncated bool
	}{{last: 42, length: 2048}, {last: 420, length: 2049, truncated: true}} {
		var repositories []any
		var ids []int64
		var texts []string
		for index := range 186 {
			ids = append(ids, int64(1_000_000_000+index))
		}
		ids = append(ids, tc.last)
		for _, id := range ids {
			repositories = append(repositories, map[string]any{"id": float64(id)})
			texts = append(texts, strconv.FormatInt(id, 10))
		}
		joined := strings.Join(texts, ",")
		if len(joined) != tc.length {
			t.Fatalf("the list joins to %d characters, want %d", len(joined), tc.length)
		}
		body["repositories_added"] = repositories
		item := publishedAuthorityEnvelope(t, "installation_repositories", body)
		flat := map[string]string{}
		if err := json.Unmarshal([]byte(item.Payload), &flat); err != nil {
			t.Fatalf("the payload %s is no flat object of strings: %v", item.Payload, err)
		}
		got, ok, err := DecodeGitHubAuthorityEvent(item)
		if err != nil || !ok {
			t.Fatalf("a list of %d characters: DecodeGitHubAuthorityEvent = %+v, %v, %v", tc.length, got, ok, err)
		}
		if tc.truncated {
			if flat["repositories_truncated"] != "true" || flat["repository_ids"] != "" || !got.EveryRepository || got.RepositoryIDs != nil {
				t.Errorf("a list of %d characters: payload truncated=%q ids of %d characters, decoded every=%t ids=%d; want it truncated, naming every repository",
					tc.length, flat["repositories_truncated"], len(flat["repository_ids"]), got.EveryRepository, len(got.RepositoryIDs))
			}
			continue
		}
		if flat["repositories_truncated"] != "" || flat["repository_ids"] != joined || got.EveryRepository || !reflect.DeepEqual(got.RepositoryIDs, ids) {
			t.Errorf("a list of %d characters: payload truncated=%q ids of %d characters, decoded every=%t ids=%d; want the whole list of %d repositories",
				tc.length, flat["repositories_truncated"], len(flat["repository_ids"]), got.EveryRepository, len(got.RepositoryIDs), len(ids))
		}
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
	want := GitHubAuthorityEvent{Kind: "installation_repositories", Action: "removed", Delivery: "delivery", InstallationID: 2, Account: "octocat", RepositoryIDs: []int64{1296269, 7}}
	if err != nil || !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("DecodeGitHubAuthorityEvent = %+v, %v, %v; want %+v", got, ok, err, want)
	}
}
