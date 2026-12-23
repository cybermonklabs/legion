package contracts

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// bodyDelivery is one signed delivery's event and its body as GitHub sent it.
type bodyDelivery struct {
	name, event string
	raw         []byte
}

// changedBody is the fixture of scripts/fixtures/github named name with change applied to its
// decoded object, encoded again: the bytes of a delivery octokit's examples hold none of.
func changedBody(t *testing.T, name string, change func(map[string]any)) []byte {
	t.Helper()
	_, body := githubFixtureBody(t, name)
	change(body)
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// fixtureRaw is the fixture of scripts/fixtures/github named name, as the file holds it.
func fixtureRaw(t *testing.T, name string) []byte {
	t.Helper()
	raw, _ := githubFixtureBody(t, name)
	return raw
}

// threeCommitPush is the push fixture of a branch with three commits and a head commit whose
// message runs over several lines, and the repository's pushed_at as GitHub sends a push's, in
// Unix seconds: a push octokit's recorded example (a tag deleted) does not show.
func threeCommitPush(t *testing.T) []byte {
	t.Helper()
	return changedBody(t, "push.json", func(body map[string]any) {
		commit := func(id, message string) map[string]any {
			return map[string]any{"id": id, "message": message, "added": []any{}, "modified": []any{"README.md"}, "removed": []any{}}
		}
		commits := []any{
			commit("1111111111111111111111111111111111111111", "First change"),
			commit("2222222222222222222222222222222222222222", "Second change"),
			commit("5555555555555555555555555555555555555555", "\n  Third change, the head\n\nWith a body that is not the subject."),
		}
		body["commits"] = commits
		body["head_commit"] = commits[2]
		body["repository"].(map[string]any)["pushed_at"] = 1766199600
	})
}

// bodyInput is the normalized input of the delivery under delivery d-body.
func bodyInput(t *testing.T, row bodyDelivery) GithubEnvelopeInput {
	t.Helper()
	body := map[string]any{}
	if err := json.Unmarshal(row.raw, &body); err != nil {
		t.Fatalf("decode %s: %v", row.name, err)
	}
	return GithubEnvelopeInput{Event: row.event, Delivery: "d-body", Body: body, EventID: "e-body", TraceID: "t-body"}
}

// The marker of each kind names the delivery's object (githubBodyObject's table), and keeps the
// envelope's topic, key and capped payload, without the body.
func TestTheMarkerNamesTheObject(t *testing.T) {
	t.Parallel()
	const headMoved = "9999999999999999999999999999999999999999"
	moveHead := func(body map[string]any) {
		body["pull_request"].(map[string]any)["head"].(map[string]any)["sha"] = headMoved
	}
	for _, row := range []struct {
		delivery bodyDelivery
		want     EnvelopeGithubBodyOmitted
	}{
		{bodyDelivery{"a pull request", "pull_request", fixtureRaw(t, "recorded/pull_request-opened.json")},
			EnvelopeGithubBodyOmitted{Action: "opened", Repository: "scrubbed-login-1/Hello-World", ObjectID: "1000001", Number: "2", HeadSha: "ec26c3e57ca3a959ca5aad62de7213c562f8c821"}},
		{bodyDelivery{"a review of a head the pull request moved on from", "pull_request_review", changedBody(t, "recorded/pull_request_review-submitted.json", moveHead)},
			EnvelopeGithubBodyOmitted{Action: "submitted", Repository: "scrubbed-login-1/Hello-World", ObjectID: "1000001", Number: "2", HeadSha: "ec26c3e57ca3a959ca5aad62de7213c562f8c821"}},
		{bodyDelivery{"a push of three commits", "push", threeCommitPush(t)},
			EnvelopeGithubBodyOmitted{Repository: "example-org/example-repo", ObjectName: "refs/heads/main", HeadSha: "5555555555555555555555555555555555555555",
				Before: "4444444444444444444444444444444444444444", Pusher: "octocat", Sender: "octocat", HeadSubject: "Third change, the head"}},
		{bodyDelivery{"a push that deletes a tag", "push", fixtureRaw(t, "recorded/push.json")},
			EnvelopeGithubBodyOmitted{Repository: "scrubbed-login-1/Hello-World", ObjectName: "refs/tags/simple-tag",
				Before: "6113728f27ae82c7b1a177c8d03f9e96e0adf246", Pusher: "scrubbed-login-1", Sender: "scrubbed-login-1"}},
	} {
		t.Run(row.delivery.name, func(t *testing.T) {
			t.Parallel()
			input := bodyInput(t, row.delivery)
			item := GithubEnvelope(input)
			item.GithubBody = `{"projection":true}`
			marker := GithubBodyMarker(item, input, len(row.delivery.raw), "too large for the test")
			want := row.want
			want.BodyOmitted, want.BodyBytes, want.Event, want.Delivery = "too large for the test", int64(len(row.delivery.raw)), row.delivery.event, "d-body"
			if marker.GithubBodyOmitted == nil || *marker.GithubBodyOmitted != want {
				t.Fatalf("the marker names %+v, want %+v", marker.GithubBodyOmitted, want)
			}
			if marker.GithubBody != "" || marker.GithubEvent != row.delivery.event {
				t.Errorf("the marker carries %d bytes of body and event %q, want none and %q", len(marker.GithubBody), marker.GithubEvent, row.delivery.event)
			}
			if marker.Payload == "" || marker.Payload != item.Payload || marker.Topic != item.Topic || marker.DedupeKey != item.DedupeKey || marker.PayloadSummary != item.PayloadSummary {
				t.Errorf("the marker is on %s under %q with payload %q, want the envelope's %s, %q and %q", marker.Topic, marker.DedupeKey, marker.Payload, item.Topic, item.DedupeKey, item.Payload)
			}
			if err := marker.Validate(); err != nil {
				t.Errorf("the marker does not validate: %v", err)
			}
		})
	}
}

// A session's wildcard of a repository follows every kind of GitHub's lane but the two a
// subscriber gets only by naming them: the CI copies and the Event Streams events. The keeper's
// filters, every kind but the CI copies, still hold the stream kind.
func TestStreamIsANamedOnlyKind(t *testing.T) {
	t.Parallel()
	if !slices.Contains(GithubTopicKinds, "stream") {
		t.Fatalf("GithubTopicKinds %v holds no stream, so this proves nothing", GithubTopicKinds)
	}
	const repository = "notifications.github.acme.widgets"
	session := GithubSessionTopics(repository + ".>")
	for _, filter := range session {
		kind := strings.Split(filter, ".")[4]
		if kind == "stream" || kind == GithubCIKind {
			t.Errorf("a session's %s.> follows %s", repository, filter)
		}
	}
	if !slices.Contains(session, repository+".pr") || !slices.Contains(session, repository+".pr.>") {
		t.Errorf("a session's %s.> follows %q, which leaves out pull requests", repository, session)
	}
	for _, topic := range []string{repository + ".stream.>", repository + ".stream.7.merge_conflict", repository + ".ci.>"} {
		if got := GithubSessionTopics(topic); !slices.Equal(got, []string{topic}) {
			t.Errorf("%s, which names its kind, expands to %q, want itself", topic, got)
		}
	}
	stream := GithubSubject("acme", "widgets", "stream.7.merge_conflict")
	if filtersTake(GithubFiltersWithoutNamedOnly(repository), stream) {
		t.Errorf("GithubFiltersWithoutNamedOnly(%s) takes %s", repository, stream)
	}
	if !filtersTake(GithubFiltersWithoutCI(repository), stream) {
		t.Errorf("GithubFiltersWithoutCI(%s), the keeper's, does not take %s", repository, stream)
	}
	if !IsGithubNamedOnlySubject(stream) || !IsGithubNamedOnlySubject(GithubCICopySubject("acme", "widgets", GithubWorkflowJob, "completed")) || IsGithubNamedOnlySubject(GithubSubject("acme", "widgets", "pr.7")) {
		t.Errorf("IsGithubNamedOnlySubject does not tell %s and a CI copy from a pull request", stream)
	}
	if !NamesGithubNamedOnlyKind(repository+".stream.>") || NamesGithubNamedOnlyKind(repository+".>") || NamesGithubNamedOnlyKind(repository+".*.7") {
		t.Errorf("NamesGithubNamedOnlyKind does not tell a topic that names stream from a wildcard")
	}
}
