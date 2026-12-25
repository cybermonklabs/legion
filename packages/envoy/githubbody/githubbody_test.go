package githubbody_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/listenerwire"
)

func pullRequestOpened(t *testing.T, fullName string, number int) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "scripts", "fixtures", "github", "recorded", "pull_request-opened.json"))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	body["repository"].(map[string]any)["full_name"] = fullName
	body["pull_request"].(map[string]any)["number"] = number
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func withBody(topic, event string, raw []byte) listenerwire.Envelope {
	return listenerwire.Envelope{Source: "github", Topic: topic, GithubEvent: event, GithubBody: string(raw)}
}

func TestOfReadsTheWholeBody(t *testing.T) {
	t.Parallel()
	raw := pullRequestOpened(t, "Acme/Widgets", 7)
	got, err := githubbody.Of(withBody("notifications.github.acme.widgets.pr.7", "pull_request", raw))
	if err != nil {
		t.Fatalf("Of = %v, want no error", err)
	}
	if got.Event != "pull_request" || !bytes.Equal(got.Raw, raw) || got.Omitted != nil {
		t.Fatalf("Of = {%q, %d bytes, %v}, want {pull_request, the %d bytes sent, no marker}", got.Event, len(got.Raw), got.Omitted, len(raw))
	}
}

func TestOfRefusesAnotherObject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		env  listenerwire.Envelope
		want error
	}{
		{"another repository", withBody("notifications.github.acme.widgets.pr.7", "pull_request", pullRequestOpened(t, "acme/gadgets", 7)), githubbody.ErrOtherObject},
		{"another number", withBody("notifications.github.acme.widgets.pr.7", "pull_request", pullRequestOpened(t, "acme/widgets", 8)), githubbody.ErrOtherObject},
		{"a marker of another repository", listenerwire.Envelope{
			Source: "github", Topic: "notifications.github.acme.widgets.pr.7", GithubEvent: "pull_request",
			GithubBodyOmitted: &listenerwire.EnvelopeGithubBodyOmitted{BodyOmitted: "too large", BodyBytes: 2 << 20, Event: "pull_request", Delivery: "d", Repository: "acme/gadgets", Number: "7"},
		}, githubbody.ErrOtherObject},
		{"a marker of another number", listenerwire.Envelope{
			Source: "github", Topic: "notifications.github.acme.widgets.pr.7", GithubEvent: "pull_request",
			GithubBodyOmitted: &listenerwire.EnvelopeGithubBodyOmitted{BodyOmitted: "too large", BodyBytes: 2 << 20, Event: "pull_request", Delivery: "d", Repository: "acme/widgets", Number: "8"},
		}, githubbody.ErrOtherObject},
		{"a dotted name on its token", withBody("notifications.github.acme.my_repo.pr.7", "pull_request", pullRequestOpened(t, "acme/my.repo", 7)), nil},
		{"a marker of its own object", listenerwire.Envelope{
			Source: "github", Topic: "notifications.github.acme.widgets.pr.7", GithubEvent: "pull_request",
			GithubBodyOmitted: &listenerwire.EnvelopeGithubBodyOmitted{BodyOmitted: "too large", BodyBytes: 2 << 20, Event: "pull_request", Delivery: "d", Repository: "Acme/Widgets", Number: "7"},
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := githubbody.Of(row.env)
			if !errors.Is(err, row.want) || (row.want == nil && err != nil) {
				t.Fatalf("Of = %v, want %v", err, row.want)
			}
			if row.want == nil && got.Event != "pull_request" {
				t.Fatalf("Of = event %q, want pull_request", got.Event)
			}
		})
	}
}

func TestOfWithoutBodyIsNone(t *testing.T) {
	t.Parallel()
	_, err := githubbody.Of(listenerwire.Envelope{Source: "github", Topic: "notifications.github.acme.widgets.pr.7", Payload: `{"kind":"pr"}`})
	if !errors.Is(err, githubbody.ErrNone) {
		t.Fatalf("Of = %v, want ErrNone", err)
	}
}

// A pull_request body keeps its repository's default branch through the listener's projection, and
// PullRequestOf reads it, in each of octokit's recorded pull request examples. Mutant: the field
// left out of PullRequestEvent's repository, which the projection then drops.
func TestAPullRequestBodyCarriesTheDefaultBranch(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob(filepath.Join("..", "scripts", "fixtures", "github", "recorded", "pull_request-*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("the recorded pull request examples: %d files, %v; want at least one", len(paths), err)
	}
	for _, path := range paths {
		name := filepath.Base(path)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			raw, fields := recordedBody(t, name)
			want := field(t, fields, "repository", "default_branch")
			if want == "null" || want == `""` {
				t.Fatalf("the example names no repository.default_branch: %s", want)
			}
			projected, err := githubbody.Project("pull_request", raw)
			if err != nil {
				t.Fatalf("Project: %v", err)
			}
			_, kept := recordedBodyOf(t, []byte(projected))
			if got := field(t, kept, "repository", "default_branch"); got != want {
				t.Errorf("the projection keeps repository.default_branch %s, want the example's %s", got, want)
			}
			event, err := githubbody.PullRequestOf(githubbody.Body{Event: "pull_request", Raw: json.RawMessage(projected)})
			if err != nil {
				t.Fatalf("PullRequestOf: %v", err)
			}
			if got := text(t, event.Repository.DefaultBranch); got != want {
				t.Errorf("PullRequestOf reads the default branch %s, want the example's %s", got, want)
			}
		})
	}
}
