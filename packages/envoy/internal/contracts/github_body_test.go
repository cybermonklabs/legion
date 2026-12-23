package contracts

import (
	"encoding/json"
	"os"
	"path/filepath"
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

// authorityBody is the provider example testdata/github-events/name, as the file holds it.
func authorityBody(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "github-events", name))
	if err != nil {
		t.Fatalf("read the example %s: %v", name, err)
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

// legionMention is the pull request comment fixture with a body that mentions @legion, so the
// listener publishes it three times: on the pull request's mention, the repository's mention and
// its own topic.
func legionMention(t *testing.T) []byte {
	t.Helper()
	return changedBody(t, "issue-comment-pr-created.json", func(body map[string]any) {
		body["comment"].(map[string]any)["body"] = "@legion please look at the failing check"
	})
}

// nonCIDeliveries is a delivery of each non-CI kind the listener publishes.
func nonCIDeliveries(t *testing.T) []bodyDelivery {
	t.Helper()
	return []bodyDelivery{
		{"a pull request opened", "pull_request", fixtureRaw(t, "recorded/pull_request-opened.json")},
		{"a pull request synchronized", "pull_request", fixtureRaw(t, "pull-request-synchronize.json")},
		{"a pull request edited", "pull_request", changedBody(t, "recorded/pull_request-opened.json", func(body map[string]any) { body["action"] = "edited" })},
		{"a pull request merged", "pull_request", fixtureRaw(t, "pull-request-closed-merged.json")},
		{"a pull request dequeued", "pull_request", fixtureRaw(t, "pull-request-dequeued.json")},
		{"a review submitted", "pull_request_review", fixtureRaw(t, "recorded/pull_request_review-submitted.json")},
		{"a review comment created", "pull_request_review_comment", fixtureRaw(t, "recorded/pull_request_review_comment-created.json")},
		{"a comment that mentions @legion", "issue_comment", legionMention(t)},
		{"an issue opened", "issues", fixtureRaw(t, "recorded/issues-opened.json")},
		{"a sub-issue added", "sub_issues", fixtureRaw(t, "sub-issues-added.json")},
		{"a push of three commits", "push", threeCommitPush(t)},
		{"a merge group's checks requested", "merge_group", fixtureRaw(t, "recorded/merge_group-checks_requested.json")},
		{"a repository renamed", "repository", authorityBody(t, "repository.renamed.provider-example.json")},
		{"an installation deleted", "installation", authorityBody(t, "installation.deleted.provider-example.json")},
		{"an installation's repositories removed", "installation_repositories", authorityBody(t, "installation_repositories.removed.provider-example.json")},
		{"an authorization revoked", "github_app_authorization", authorityBody(t, "github_app_authorization.revoked.provider-example.json")},
	}
}

// bodyInput is the input of the delivery under delivery d-body, with raw as its body when withRaw.
func bodyInput(t *testing.T, row bodyDelivery, withRaw bool) GithubEnvelopeInput {
	t.Helper()
	body := map[string]any{}
	if err := json.Unmarshal(row.raw, &body); err != nil {
		t.Fatalf("decode %s: %v", row.name, err)
	}
	input := GithubEnvelopeInput{Event: row.event, Delivery: "d-body", Body: body, EventID: "e-body", TraceID: "t-body"}
	if withRaw {
		input.Raw = row.raw
	}
	return input
}

// Every envelope of a non-CI delivery, each mention copy among them, carries GitHub's event and its
// body byte for byte beside the payload it carried before, which is unchanged; without the body
// none carries one.
func TestEachNonCIEnvelopeCarriesTheBody(t *testing.T) {
	t.Parallel()
	for _, row := range nonCIDeliveries(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			before := GithubEnvelopes(bodyInput(t, row, false), "@legion")
			got := GithubEnvelopes(bodyInput(t, row, true), "@legion")
			if len(before) == 0 || len(got) != len(before) {
				t.Fatalf("%d envelopes with the body and %d without, want the same number above none", len(got), len(before))
			}
			if row.event == "issue_comment" && len(got) != 3 {
				t.Fatalf("the mention gives %d envelopes, want its three copies", len(got))
			}
			for index, item := range got {
				if before[index].GithubEvent != "" || before[index].GithubBody != "" || before[index].GithubBodyOmitted != nil {
					t.Errorf("%s without the body carries %q, %d bytes, %v, want no body", before[index].Topic, before[index].GithubEvent, len(before[index].GithubBody), before[index].GithubBodyOmitted)
				}
				if item.GithubEvent != row.event || item.GithubBody != string(row.raw) || item.GithubBodyOmitted != nil {
					t.Errorf("%s carries event %q and %d bytes of body (marker %v), want %q and the %d bytes sent", item.Topic, item.GithubEvent, len(item.GithubBody), item.GithubBodyOmitted, row.event, len(row.raw))
				}
				if item.Topic != before[index].Topic || item.Payload != before[index].Payload || item.DedupeKey != before[index].DedupeKey {
					t.Errorf("%s with the body is %s %q %q, want the topic, payload and key it had without: %s %q %q", item.Topic, item.Topic, item.Payload, item.DedupeKey, before[index].Topic, before[index].Payload, before[index].DedupeKey)
				}
				if err := item.Validate(); err != nil {
					t.Errorf("%s does not validate: %v", item.Topic, err)
				}
			}
		})
	}
}

// A CI-results run, a run of the default branch with its copy, and a finished Actions job carry no
// body: GitHub's lane carries their body in the CI copies alone.
func TestCIAndDerivedEnvelopesCarryNoBody(t *testing.T) {
	t.Parallel()
	ciResults := changedBody(t, "workflow-run-with-pr.json", func(body map[string]any) {
		body["workflow_run"].(map[string]any)["path"] = CIResultsPath
	})
	for _, row := range []struct {
		delivery bodyDelivery
		want     int
	}{
		{bodyDelivery{"a CI-results run", "workflow_run", ciResults}, 1},
		{bodyDelivery{"a default-branch run and its copy", "workflow_run", fixtureRaw(t, "workflow-run-default-branch-push.json")}, 2},
		{bodyDelivery{"a finished Actions job", "check_run", fixtureRaw(t, "check-run-actions-job-without-pr.json")}, 1},
	} {
		t.Run(row.delivery.name, func(t *testing.T) {
			t.Parallel()
			got := GithubEnvelopes(bodyInput(t, row.delivery, true), "@legion")
			if len(got) != row.want {
				t.Fatalf("%d envelopes, want %d", len(got), row.want)
			}
			for _, item := range got {
				if item.GithubEvent != "" || item.GithubBody != "" || item.GithubBodyOmitted != nil {
					t.Errorf("%s carries %q, %d bytes of body, %v, want none", item.Topic, item.GithubEvent, len(item.GithubBody), item.GithubBodyOmitted)
				}
			}
		})
	}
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
		{bodyDelivery{"a review comment of a head the pull request moved on from", "pull_request_review_comment", changedBody(t, "recorded/pull_request_review_comment-created.json", moveHead)},
			EnvelopeGithubBodyOmitted{Action: "created", Repository: "scrubbed-login-1/Hello-World", ObjectID: "1000002", Number: "2", HeadSha: "ec26c3e57ca3a959ca5aad62de7213c562f8c821"}},
		{bodyDelivery{"a comment", "issue_comment", fixtureRaw(t, "recorded/issue_comment-created.json")},
			EnvelopeGithubBodyOmitted{Action: "created", Repository: "scrubbed-login-1/Hello-World", ObjectID: "1000005", Number: "1"}},
		{bodyDelivery{"an issue", "issues", fixtureRaw(t, "recorded/issues-opened.json")},
			EnvelopeGithubBodyOmitted{Action: "opened", Repository: "scrubbed-login-1/Hello-World", ObjectID: "1000001", Number: "1"}},
		{bodyDelivery{"a sub-issue", "sub_issues", changedBody(t, "sub-issues-added.json", func(body map[string]any) {
			body["sub_issue"].(map[string]any)["id"] = 900043
		})}, EnvelopeGithubBodyOmitted{Action: "sub_issue_added", Repository: "example-org/example-repo", ObjectID: "900043", Number: "41"}},
		{bodyDelivery{"a push of three commits", "push", threeCommitPush(t)},
			EnvelopeGithubBodyOmitted{Repository: "example-org/example-repo", ObjectName: "refs/heads/main", HeadSha: "5555555555555555555555555555555555555555",
				Before: "4444444444444444444444444444444444444444", Pusher: "octocat", Sender: "octocat", HeadSubject: "Third change, the head"}},
		{bodyDelivery{"a push that deletes a tag", "push", fixtureRaw(t, "recorded/push.json")},
			EnvelopeGithubBodyOmitted{Repository: "scrubbed-login-1/Hello-World", ObjectName: "refs/tags/simple-tag",
				Before: "6113728f27ae82c7b1a177c8d03f9e96e0adf246", Pusher: "scrubbed-login-1", Sender: "scrubbed-login-1"}},
		{bodyDelivery{"a merge group", "merge_group", fixtureRaw(t, "recorded/merge_group-checks_requested.json")},
			EnvelopeGithubBodyOmitted{Action: "checks_requested", Repository: "scrubbed-login-1/octo-repo",
				ObjectName: "refs/heads/gh-readonly-queue/main/pr-104-929f8209d40f77f4abc622a499c93a83babdbe64", HeadSha: "2ffea6db159f6b6c47a24e778fb9ef40cf6b1c7d"}},
		{bodyDelivery{"a repository", "repository", authorityBody(t, "repository.renamed.provider-example.json")},
			EnvelopeGithubBodyOmitted{Action: "renamed", Repository: "Octocoders/Hello-World", ObjectID: "186853261"}},
		{bodyDelivery{"an installation", "installation", authorityBody(t, "installation.deleted.provider-example.json")},
			EnvelopeGithubBodyOmitted{Action: "deleted", Repository: "unknown/unknown", ObjectID: "2"}},
		{bodyDelivery{"an authorization", "github_app_authorization", authorityBody(t, "github_app_authorization.revoked.provider-example.json")},
			EnvelopeGithubBodyOmitted{Action: "revoked", Repository: "unknown/unknown", ObjectID: "1"}},
	} {
		t.Run(row.delivery.name, func(t *testing.T) {
			t.Parallel()
			input := bodyInput(t, row.delivery, true)
			items := GithubEnvelopes(input, "@legion")
			if len(items) == 0 || items[0].GithubBody == "" {
				t.Fatalf("the delivery gives %d envelopes, want the first with its body", len(items))
			}
			item := items[0]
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

// A body that holds an object of another repository than the delivery's own, a cross-repository
// sub-issue or an issue transferred out, goes as its marker though it fits, since a reader held to
// the delivery's repository (an edge listener's session) must not get the other repository's
// object; one that names its own repository, in another case, goes whole.
func TestABodyOfAnotherRepositoryGoesAsItsMarker(t *testing.T) {
	t.Parallel()
	ownRepository := func(fullName string) func(map[string]any) {
		return func(body map[string]any) {
			body["repository"].(map[string]any)["full_name"] = fullName
		}
	}
	for _, row := range []struct {
		delivery bodyDelivery
		marker   bool
	}{
		{bodyDelivery{"a sub-issue of another repository", "sub_issues", changedBody(t, "sub-issues-added.json", func(body map[string]any) {
			ownRepository("acme/widgets")(body)
			body["sub_issue_repo"] = map[string]any{"full_name": "acme/private"}
		})}, true},
		{bodyDelivery{"a sub-issue of its own repository", "sub_issues", changedBody(t, "sub-issues-added.json", func(body map[string]any) {
			ownRepository("acme/widgets")(body)
			body["sub_issue_repo"] = map[string]any{"full_name": "Acme/Widgets"}
		})}, false},
		{bodyDelivery{"an issue transferred out", "issues", changedBody(t, "recorded/issues-opened.json", func(body map[string]any) {
			ownRepository("acme/widgets")(body)
			body["action"] = "transferred"
			body["changes"] = map[string]any{"new_repository": map[string]any{"full_name": "acme/private"}}
		})}, true},
	} {
		t.Run(row.delivery.name, func(t *testing.T) {
			t.Parallel()
			before := GithubEnvelopes(bodyInput(t, row.delivery, false), "@legion")
			got := GithubEnvelopes(bodyInput(t, row.delivery, true), "@legion")
			if len(got) == 0 || len(got) != len(before) {
				t.Fatalf("%d envelopes with the body and %d without, want the same number above none", len(got), len(before))
			}
			for index, item := range got {
				if item.Payload != before[index].Payload || item.Topic != before[index].Topic {
					t.Errorf("%s carries payload %q, want the payload it had without the body, %q", item.Topic, item.Payload, before[index].Payload)
				}
				if !row.marker {
					if item.GithubBody != string(row.delivery.raw) || item.GithubBodyOmitted != nil {
						t.Errorf("%s carries %d bytes of body and marker %+v, want the body whole", item.Topic, len(item.GithubBody), item.GithubBodyOmitted)
					}
					continue
				}
				if item.GithubBody != "" || item.GithubBodyOmitted == nil || item.GithubBodyOmitted.BodyOmitted != "the body holds an object of another repository" {
					t.Errorf("%s carries %d bytes of body and marker %+v, want the marker of another repository's object", item.Topic, len(item.GithubBody), item.GithubBodyOmitted)
				}
				if err := item.Validate(); err != nil {
					t.Errorf("%s does not validate: %v", item.Topic, err)
				}
			}
		})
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
