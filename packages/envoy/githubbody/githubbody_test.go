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

// pullRequestOpened is octokit's pull_request/opened example (scripts/fixtures/github/recorded),
// with its repository's full name and its pull request's number written over, encoded again: the
// bytes an envelope carries as GitHub sent them.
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

// withBody is an envelope of the GitHub lane on topic carrying raw whole as event's body.
func withBody(topic, event string, raw []byte) listenerwire.Envelope {
	return listenerwire.Envelope{Source: "github", Topic: topic, GithubEvent: event, GithubBody: string(raw)}
}

// A whole body on its own subject comes back byte for byte with its event, its repository read
// without case: GitHub names Acme/Widgets as acme/widgets too.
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

// A body that names another repository, or another number than its subject's, and a marker that
// names another repository, are refused as another object; a dotted name matches the token the
// listener writes it as.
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

// An envelope with neither a body nor a marker, as a listener before bodies or with them off
// publishes, has none, and its reader keeps reading the capped payload.
func TestOfWithoutBodyIsNone(t *testing.T) {
	t.Parallel()
	_, err := githubbody.Of(listenerwire.Envelope{Source: "github", Topic: "notifications.github.acme.widgets.pr.7", Payload: `{"kind":"pr"}`})
	if !errors.Is(err, githubbody.ErrNone) {
		t.Fatalf("Of = %v, want ErrNone", err)
	}
}
