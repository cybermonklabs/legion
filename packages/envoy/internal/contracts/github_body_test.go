package contracts

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type bodyDelivery struct {
	name, event string
	raw         []byte
}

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

func fixtureRaw(t *testing.T, name string) []byte {
	t.Helper()
	raw, _ := githubFixtureBody(t, name)
	return raw
}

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

func bodyInput(t *testing.T, row bodyDelivery) GithubEnvelopeInput {
	t.Helper()
	body := map[string]any{}
	if err := json.Unmarshal(row.raw, &body); err != nil {
		t.Fatalf("decode %s: %v", row.name, err)
	}
	return GithubEnvelopeInput{Event: row.event, Delivery: "d-body", Body: body, EventID: "e-body", TraceID: "t-body"}
}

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

// The marker of a body left out goes on the delivery's envelopes where it names the object a reader
// reads from GitHub in its place. Of a pull request, a review and a push it always goes: a push has
// no number, and its marker names its ref and head. Of an issue, a comment or a sub-issue change it
// goes only with the number, and of a comment its id, that ctx-memory reads from GitHub in place of
// the body; without them the envelopes carry neither, as on main.
func TestTheMarkerOfABodyLeftOutGoesWhereItNamesTheObject(t *testing.T) {
	t.Parallel()
	unset := func(path ...string) func(map[string]any) {
		return func(body map[string]any) {
			parent := body
			for _, key := range path[:len(path)-1] {
				parent = parent[key].(map[string]any)
			}
			delete(parent, path[len(path)-1])
		}
	}
	for _, row := range []struct {
		delivery bodyDelivery
		marked   bool
	}{
		{bodyDelivery{"a pull request", "pull_request", fixtureRaw(t, "recorded/pull_request-opened.json")}, true},
		{bodyDelivery{"a review", "pull_request_review", fixtureRaw(t, "recorded/pull_request_review-submitted.json")}, true},
		{bodyDelivery{"a push, which has no number", "push", threeCommitPush(t)}, true},
		{bodyDelivery{"an issue", "issues", fixtureRaw(t, "recorded/issues-opened.json")}, true},
		{bodyDelivery{"an issue with no number", "issues", changedBody(t, "recorded/issues-opened.json", unset("issue", "number"))}, false},
		{bodyDelivery{"an issue numbered 0", "issues", changedBody(t, "recorded/issues-opened.json", func(body map[string]any) {
			body["issue"].(map[string]any)["number"] = 0
		})}, false},
		{bodyDelivery{"a comment", "issue_comment", fixtureRaw(t, "recorded/issue_comment-created.json")}, true},
		{bodyDelivery{"a comment with no id", "issue_comment", changedBody(t, "recorded/issue_comment-created.json", unset("comment", "id"))}, false},
		{bodyDelivery{"a review comment with no id", "pull_request_review_comment",
			changedBody(t, "recorded/pull_request_review_comment-created.json", unset("comment", "id"))}, false},
	} {
		t.Run(row.delivery.name, func(t *testing.T) {
			t.Parallel()
			input := bodyInput(t, row.delivery)
			input.BodyOmitted, input.BodyBytes = "left out for the test", len(row.delivery.raw)
			items := GithubEnvelopes(input, "@legion")
			if len(items) == 0 {
				t.Fatal("no envelopes, want the delivery's")
			}
			for _, item := range items {
				switch marker := item.GithubBodyOmitted; {
				case item.GithubBody != "":
					t.Errorf("%s carries %d bytes of body, want none", item.Topic, len(item.GithubBody))
				case row.marked && (marker == nil || marker.BodyOmitted != input.BodyOmitted || item.GithubEvent != row.delivery.event):
					t.Errorf("%s carries event %q and marker %+v, want the marker of %s", item.Topic, item.GithubEvent, marker, row.delivery.event)
				case !row.marked && (marker != nil || item.GithubEvent != ""):
					t.Errorf("%s carries event %q and marker %+v, want neither", item.Topic, item.GithubEvent, marker)
				}
			}
		})
	}
}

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
func TestReadinessIsANamedOnlyKind(t *testing.T) {
	t.Parallel()
	const repository = "notifications.github.acme.widgets"
	const readiness = repository + ".readiness"
	if !slices.Contains(GithubTopicKinds, "readiness") || !IsGithubNamedOnlySubject(readiness) {
		t.Fatal("readiness must be a known kind that wildcard subscribers do not receive")
	}
	if IsGithubCIKindSubject(readiness) {
		t.Fatal("a readiness envelope must not be decoded as a raw CI copy")
	}
	if filtersTake(GithubSessionTopics(repository+".>"), readiness) {
		t.Fatal("a wildcard session subscription takes a readiness event")
	}
	if filtersTake(GithubFiltersWithoutNamedOnly(repository), readiness) ||
		!filtersTake(GithubFiltersWithoutCI(repository), readiness) {
		t.Fatal("readiness must reach the keeper but not a general GitHub subscriber")
	}
	if got := GithubSessionTopics(readiness); !slices.Equal(got, []string{readiness}) {
		t.Fatalf("an explicit readiness subscription expands to %q, want the same subject", got)
	}
}

func TestBodyIsANamedOnlyKind(t *testing.T) {
	t.Parallel()
	const repository = "notifications.github.acme.widgets"
	const body = repository + ".body"
	const push = repository + ".push.branch.main"
	if !slices.Contains(GithubTopicKinds, "body") || !IsGithubNamedOnlySubject(body) || !NamesGithubNamedOnlyKind(body) {
		t.Fatal("body must be a known kind that a subscriber receives only by naming it")
	}
	if IsGithubCIKindSubject(body) || IsGithubNamedOnlySubject(push) {
		t.Fatal("the body copy must be told from a raw CI copy and from a push")
	}
	if !IsGithubBodySubject(body) || IsGithubBodySubject(push) || IsGithubBodySubject(repository+".readiness") || IsGithubBodySubject(body+".7") {
		t.Fatal("IsGithubBodySubject must take the repository's body subject alone")
	}
	for _, wildcard := range []string{"notifications.github.>", "notifications.github.*.*.>", "notifications.github.acme.>", repository + ".>", repository + ".*"} {
		if !filtersTake(GithubSessionTopics(wildcard), push) && !strings.HasSuffix(wildcard, ".*") {
			t.Errorf("control: the session topic %s does not take %s", wildcard, push)
		}
		if filtersTake(GithubSessionTopics(wildcard), body) {
			t.Errorf("the session topic %s takes %s", wildcard, body)
		}
		if !filtersTake(GithubNamedOnlyFromWildcard(wildcard), body) {
			t.Errorf("GithubNamedOnlyFromWildcard(%s) does not count %s as passed over", wildcard, body)
		}
	}
	if filtersTake(GithubFiltersWithoutNamedOnly(repository), body) {
		t.Fatal("a general GitHub subscriber takes the body copy")
	}
	if got := GithubSessionTopics(body); !slices.Equal(got, []string{body}) {
		t.Fatalf("an explicit body subscription expands to %q, want the same subject", got)
	}
}

func TestADeliveryWithItsBodyAddsOneCopyOnItsRepositorysBodySubjectLast(t *testing.T) {
	t.Parallel()
	mention := func(body map[string]any) { body["review"].(map[string]any)["body"] = "@legion please look" }
	for _, row := range []struct {
		delivery bodyDelivery
		subject  string
	}{
		{bodyDelivery{"a pull request", "pull_request", fixtureRaw(t, "recorded/pull_request-opened.json")}, "notifications.github.scrubbed-login-1.Hello-World.body"},
		{bodyDelivery{"a review that mentions @legion", "pull_request_review", changedBody(t, "recorded/pull_request_review-submitted.json", mention)}, "notifications.github.scrubbed-login-1.Hello-World.body"},
		{bodyDelivery{"a push of three commits", "push", threeCommitPush(t)}, "notifications.github.example-org.example-repo.body"},
	} {
		t.Run(row.delivery.name, func(t *testing.T) {
			t.Parallel()
			const projection = `{"action":"projected"}`
			input := bodyInput(t, row.delivery)
			without := GithubEnvelopes(input, "@legion")
			input.BodyProjection = projection
			with := GithubEnvelopes(input, "@legion")
			if len(without) == 0 || len(with) != len(without)+1 {
				t.Fatalf("%d envelopes with the body and %d without, want one more with it", len(with), len(without))
			}
			for i, item := range without {
				if with[i].Topic != item.Topic || with[i].GithubBody != projection || with[i].GithubEvent != row.delivery.event {
					t.Errorf("envelope %d is on %s with %q of %q, want %s with the projection", i, with[i].Topic, with[i].GithubBody, with[i].GithubEvent, item.Topic)
				}
			}
			copied, inPlace := with[len(with)-1], with[len(with)-2]
			if copied.Topic != row.subject {
				t.Fatalf("the last envelope is on %s, want %s", copied.Topic, row.subject)
			}
			copied.Topic = inPlace.Topic
			if !reflect.DeepEqual(copied, inPlace) {
				t.Errorf("the copy differs from the delivery's own envelope beyond its subject:\n copy %+v\n own  %+v", copied, inPlace)
			}
			if err := with[len(with)-1].Validate(); err != nil {
				t.Errorf("the copy does not validate: %v", err)
			}
			for _, item := range without {
				if strings.HasSuffix(item.Topic, ".body") {
					t.Errorf("a delivery without a body is published on %s", item.Topic)
				}
			}
		})
	}
}
