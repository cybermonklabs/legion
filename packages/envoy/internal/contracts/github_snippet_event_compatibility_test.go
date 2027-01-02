package contracts

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func readGitHubEvent(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "github-events", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	return body
}

func withUnknownFields(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	extended := map[string]any{}
	if err := json.Unmarshal(raw, &extended); err != nil {
		t.Fatal(err)
	}
	extended["zz_future_field"] = map[string]any{"added_by": "a later GitHub"}
	for _, key := range []string{"repository", "installation", "sender"} {
		if object, ok := extended[key].(map[string]any); ok {
			object["zz_future_field"] = "a field this build does not know"
		}
	}
	return extended
}

func TestGitHubSnippetEventCompatibility(t *testing.T) {
	t.Parallel()
	repository := func(action, name, previous string, id, installation int64) GitHubAuthorityEvent {
		return GitHubAuthorityEvent{
			Action: action, InstallationID: installation, Kind: "repository", RepositoryIDs: []int64{id},
			Repository: name, PreviousRepository: previous,
		}
	}
	cases := []struct {
		file  string
		event string
		topic string
		want  GitHubAuthorityEvent
	}{
		{"repository.privatized.provider-example.json", "repository", GithubSubject("Codertocat", "Hello-World", "repository"), repository("privatized", "Codertocat/Hello-World", "", 186853002, 0)},
		{"repository.privatized.with-organization.provider-example.json", "repository", GithubSubject("Codertocat", "Hello-World", "repository"), repository("privatized", "Codertocat/Hello-World", "", 186853002, 0)},
		{"repository.publicized.provider-example.json", "repository", GithubSubject("Codertocat", "Hello-World", "repository"), repository("publicized", "Codertocat/Hello-World", "", 186853002, 0)},
		{"repository.publicized.with-organization.provider-example.json", "repository", GithubSubject("Codertocat", "Hello-World", "repository"), repository("publicized", "Codertocat/Hello-World", "", 186853002, 0)},
		{"repository.deleted.mutated.json", "repository", GithubSubject("Codertocat", "Hello-World", "repository"), repository("deleted", "Codertocat/Hello-World", "", 186853002, 0)},
		{"repository.renamed.provider-example.json", "repository", GithubSubject("Octocoders", "Hello-World", "repository"), repository("renamed", "Octocoders/Hello-World", "Octocoders/Hello-World", 186853261, 1)},
		{"repository.transferred.provider-example.json", "repository", GithubSubject("Octocoders", "Hello-World", "repository"), repository("transferred", "Octocoders/Hello-World", "octocat/Hello-World", 186853261, 0)},
		{"repository.transferred.with-installation.provider-example.json", "repository", GithubSubject("Octocoders", "Hello-World", "repository"), repository("transferred", "Octocoders/Hello-World", "octocat/Hello-World", 186853261, 1)},
		{"repository.transferred.with-organization.provider-example.json", "repository", GithubSubject("Octocoders", "Hello-World", "repository"), repository("transferred", "Octocoders/Hello-World", "octocat/Hello-World", 186853261, 0)},
		{
			file:  "installation_repositories.removed.provider-example.json",
			event: "installation_repositories",
			want:  GitHubAuthorityEvent{Action: "removed", InstallationID: 2, Account: "octocat", Kind: "installation_repositories", RepositoryIDs: []int64{1296269}},
		},
		{
			file:  "installation.deleted.provider-example.json",
			event: "installation",
			want:  GitHubAuthorityEvent{Action: "deleted", InstallationID: 2, Account: "octocat", Kind: "installation", RepositoryIDs: []int64{1296269}},
		},
		{
			file:  "installation.suspend.provider-example.json",
			event: "installation",
			want:  GitHubAuthorityEvent{Action: "suspend", InstallationID: 16598467, Account: "Codertocat", Kind: "installation"},
		},
		{
			file:  "installation.created.provider-example.json",
			event: "installation",
			want:  GitHubAuthorityEvent{Action: "created", InstallationID: 957387, Account: "Codertocat", Kind: "installation", RepositoryIDs: []int64{186853002}},
		},
		{
			file:  "installation.new_permissions_accepted.provider-example.json",
			event: "installation",
			want:  GitHubAuthorityEvent{Action: "new_permissions_accepted", InstallationID: 957387, Account: "Codertocat", Kind: "installation", RepositoryIDs: []int64{186853002}},
		},
		{
			file:  "installation.unsuspend.provider-example.json",
			event: "installation",
			want:  GitHubAuthorityEvent{Action: "unsuspend", InstallationID: 16598467, Account: "Codertocat", Kind: "installation"},
		},
		{
			file:  "installation_repositories.added.provider-example.json",
			event: "installation_repositories",
			want: GitHubAuthorityEvent{Action: "added", InstallationID: 957387, Account: "Codertocat", Kind: "installation_repositories",
				RepositoryIDs: []int64{186853007}, AddedRepositories: []string{"Codertocat/Space"}},
		},
		{
			file:  "github_app_authorization.revoked.provider-example.json",
			event: "github_app_authorization",
			want:  GitHubAuthorityEvent{Action: "revoked", GitHubUserID: 1, Kind: "github_app_authorization"},
		},
	}
	for index, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()
			delivery := fmt.Sprintf("00000000-3130-4000-8000-%012d", index+1)
			want := tc.want
			want.Delivery = delivery
			envelopes := GithubEnvelopes(GithubEnvelopeInput{Body: readGitHubEvent(t, tc.file), Delivery: delivery, Event: tc.event}, "@legion")
			if len(envelopes) != 1 {
				t.Fatalf("GithubEnvelopes published %d envelopes for a %s delivery, want one: %+v", len(envelopes), tc.event, envelopes)
			}
			item := envelopes[0]
			if item.DedupeKey != "github."+delivery || item.SourceEventID != delivery || item.Source != "github" {
				t.Errorf("envelope source %q, delivery %q, dedupe key %q; want github, %s and github.%s", item.Source, item.SourceEventID, item.DedupeKey, delivery, delivery)
			}
			if tc.topic != "" && item.Topic != tc.topic {
				t.Errorf("topic %q, want %q", item.Topic, tc.topic)
			}
			if !strings.HasPrefix(item.Topic, GithubTopicPrefix) {
				t.Errorf("topic %q is not under the GitHub prefix %q", item.Topic, GithubTopicPrefix)
			}
			flat := map[string]string{}
			if err := json.Unmarshal([]byte(item.Payload), &flat); err != nil {
				t.Fatalf("an older reader cannot parse the payload %s as a flat object of strings: %v", item.Payload, err)
			}
			got, ok, err := DecodeGitHubAuthorityEvent(item)
			if err != nil || !ok {
				t.Fatalf("DecodeGitHubAuthorityEvent = %+v, %v, %v; want the event", got, ok, err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("DecodeGitHubAuthorityEvent = %+v, want %+v", got, want)
			}

			newer := item
			extended := maps.Clone(flat)
			extended["zz_optional_field"] = "a field a newer listener adds"
			raw, err := json.Marshal(extended)
			if err != nil {
				t.Fatal(err)
			}
			newer.Payload = string(raw)
			if got, ok, err := DecodeGitHubAuthorityEvent(newer); err != nil || !ok || !reflect.DeepEqual(got, want) {
				t.Errorf("with a newer listener's optional field: %+v, %v, %v; want %+v", got, ok, err, want)
			}

			added := GithubEnvelopes(GithubEnvelopeInput{Body: withUnknownFields(t, readGitHubEvent(t, tc.file)), Delivery: delivery, Event: tc.event}, "@legion")
			if len(added) != 1 {
				t.Fatalf("GithubEnvelopes published %d envelopes for a delivery with fields GitHub added, want one", len(added))
			}
			if got, ok, err := DecodeGitHubAuthorityEvent(added[0]); err != nil || !ok || !reflect.DeepEqual(got, want) {
				t.Errorf("with fields GitHub added to the delivery: %+v, %v, %v; want %+v", got, ok, err, want)
			}
		})
	}

	t.Run("envelopes an older listener published", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join("..", "..", "..", "contracts", "fixtures", "github-envelopes")
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		read := 0
		for _, entry := range entries {
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			var golden githubEnvelopeGolden
			if err := json.Unmarshal(raw, &golden); err != nil {
				t.Fatalf("decode %s: %v", entry.Name(), err)
			}
			payload, err := json.Marshal(golden.Payload)
			if err != nil {
				t.Fatal(err)
			}
			item := Envelope{
				DedupeKey:      "github.older-" + entry.Name(),
				Payload:        string(payload),
				PayloadSummary: golden.PayloadSummary,
				Source:         "github",
				SourceEventID:  "older-" + entry.Name(),
				Topic:          golden.Topic,
			}
			got, ok, err := DecodeGitHubAuthorityEvent(item)
			if err != nil || ok || !reflect.DeepEqual(got, GitHubAuthorityEvent{}) {
				t.Errorf("%s: DecodeGitHubAuthorityEvent = %+v, %v, %v; want no event and no error", entry.Name(), got, ok, err)
			}
			read++
		}
		if read == 0 {
			t.Fatalf("%s holds no envelope golden to read", dir)
		}
	})
}
