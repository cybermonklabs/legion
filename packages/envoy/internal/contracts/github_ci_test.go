package contracts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/routing"
)

// githubFixtureBody is the fixture of scripts/fixtures/github named name, as the file holds it, and
// the same body decoded as the webhook route decodes it.
func githubFixtureBody(t *testing.T, name string) ([]byte, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the fixture %s: %v", name, err)
	}
	return raw, body
}

// Each CI kind's delivery has one copy, a valid envelope on notifications.github.<owner>.<repo>.ci.
// <event>.<action> (a status's state in place of its action), keyed on its delivery, whose payload
// is the body as GitHub sent it, every byte of it. A pull request that does not move through the
// merge queue, an event that is no CI kind, a status that names no state and a body that holds no
// object named as its event have none.
func TestEachCIDeliveryHasOneCopyOnItsGitHubLaneSubject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		event, fixture string
		change         func(map[string]any)
		subject        string
	}{
		{GithubWorkflowJob, "recorded/workflow_job-waiting.json", nil, "notifications.github.scrubbed-login-1.elastic-machines-testing.ci.workflow_job.waiting"},
		{GithubWorkflowRun, "recorded/workflow_run-completed.json", nil, "notifications.github.scrubbed-login-1.octo-repo.ci.workflow_run.completed"},
		{"check_run", "recorded/check_run-rerequested.json", nil, "notifications.github.scrubbed-login-1.hello-world.ci.check_run.rerequested"},
		{"check_suite", "recorded/check_suite-requested.json", nil, "notifications.github.scrubbed-login-2.Hello-World.ci.check_suite.requested"},
		{"status", "status-example.json", nil, "notifications.github.example-org.Hello-World.ci.status.success"},
		{"status", "status-example.json", func(body map[string]any) { body["state"] = "a.b c" }, "notifications.github.example-org.Hello-World.ci.status.a_b_c"},
		{"merge_group", "recorded/merge_group-checks_requested.json", nil, "notifications.github.scrubbed-login-1.octo-repo.ci.merge_group.checks_requested"},
		{"pull_request", "pull-request-dequeued.json", nil, "notifications.github.example-org.example-repo.ci.pull_request.dequeued"},
		{"pull_request", "pull-request-dequeued.json", func(body map[string]any) { body["action"] = "enqueued" }, "notifications.github.example-org.example-repo.ci.pull_request.enqueued"},
		{"pull_request", "pull-request-opened-dotted-repository.json", func(body map[string]any) { body["action"] = "enqueued" }, "notifications.github.example-org.example_repo.ci.pull_request.enqueued"},
		{"pull_request", "recorded/pull_request-synchronize.json", nil, ""},
		{"issue_comment", "issue-comment-created.json", nil, ""},
		{"status", "status-example.json", func(body map[string]any) { delete(body, "state") }, ""},
		{"check_run", "recorded/check_suite-requested.json", nil, ""},
		{GithubWorkflowJob, "recorded/workflow_run-completed.json", nil, ""},
	} {
		t.Run(row.event+" "+row.fixture+" "+row.subject, func(t *testing.T) {
			t.Parallel()
			raw, body := githubFixtureBody(t, row.fixture)
			if row.change != nil {
				row.change(body)
				encoded, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				raw = encoded
			}
			item, copied := GithubCICopy(GithubEnvelopeInput{Event: row.event, Delivery: ciTestDelivery, Body: body, EventID: "e", TraceID: "t"}, raw)
			if copied != (row.subject != "") {
				t.Fatalf("the delivery has a copy: %t (%q), want %t", copied, item.Topic, row.subject != "")
			}
			if !copied {
				return
			}
			if err := item.Validate(); err != nil {
				t.Fatalf("the copy is not valid: %v", err)
			}
			if item.Topic != row.subject || item.Payload != string(raw) || item.Source != "github" ||
				item.SourceEventID != ciTestDelivery || item.DedupeKey != "github-ci."+ciTestDelivery {
				t.Errorf("the copy is on %q from %q under %q with a payload of %d bytes, want GitHub's %d bytes whole on %q from %q under github-ci.%s",
					item.Topic, item.SourceEventID, item.DedupeKey, len(item.Payload), len(raw), row.subject, ciTestDelivery, ciTestDelivery)
			}
			if !strings.HasPrefix(item.PayloadSummary, row.event+" ") {
				t.Errorf("summary = %q, want it to begin with the event", item.PayloadSummary)
			}
			marker := GithubCICopyMarker(item, GithubEnvelopeInput{Event: row.event, Delivery: ciTestDelivery, Body: body, EventID: "e", TraceID: "t"}, len(raw), "too large")
			var named GithubCIMarker
			if err := json.Unmarshal([]byte(marker.Payload), &named); err != nil || marker.Topic != item.Topic || marker.DedupeKey != item.DedupeKey ||
				named.Delivery != ciTestDelivery || named.Event != row.event || named.BodyBytes != len(raw) || named.BodyOmitted != "too large" {
				t.Errorf("the marker is %+v on %q under %q (%v), want one naming the delivery and its %d bytes on the copy's subject and key", named, marker.Topic, marker.DedupeKey, err, len(raw))
			}
		})
	}
}

// copyMarkerOf is the marker that stands for the copy of input's delivery (GithubCICopyMarker).
func copyMarkerOf(t *testing.T, input GithubEnvelopeInput, bodyBytes int, reason string) Envelope {
	t.Helper()
	copied, ok := GithubCICopy(input, nil)
	if !ok {
		t.Fatalf("the %s delivery has no copy to stand for", input.Event)
	}
	return GithubCICopyMarker(copied, input, bodyBytes, reason)
}

// A marker names what a reader needs to read the object of its delivery once: a status's id, its
// commit and its context, by which GitHub reads it; a check run's id and head commit, with its
// name, id and status in the envelope's summary; and a pull request's head, its head's sha. Only a
// status's marker names an object by name.
func TestACICopyMarkerNamesItsDeliverysObject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		event, fixture, id, name, headSHA, summary string
	}{
		{"pull_request", "pull-request-dequeued.json", "", "", "2222222222222222222222222222222222222222", "pull_request dequeued example-org/example-repo: #42; body left out"},
		{"status", "status-example.json", "1000001", "default", "6113728f27ae82c7b1a177c8d03f9e96e0adf246", "status success example-org/Hello-World: default at 6113728f"},
		{"check_run", "recorded/check_run-created.json", "1000001", "", "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
			"check_run created scrubbed-login-2/Hello-World: Octocoders-linter check run 1000001 queued; body left out, 1 bytes, r"},
		{"check_suite", "recorded/check_suite-completed.json", "1000001", "", "ec26c3e57ca3a959ca5aad62de7213c562f8c821", "check_suite completed scrubbed-login-2/Hello-World: "},
	} {
		_, body := githubFixtureBody(t, row.fixture)
		item := copyMarkerOf(t, GithubEnvelopeInput{Event: row.event, Delivery: ciTestDelivery, Body: body, EventID: "e", TraceID: "t"}, 1, "r")
		var marker GithubCIMarker
		if err := json.Unmarshal([]byte(item.Payload), &marker); err != nil {
			t.Fatal(err)
		}
		if marker.HeadSHA != row.headSHA || marker.ObjectID != row.id || marker.ObjectName != row.name {
			t.Errorf("%s: the marker names object %q %q at %q, want %q %q at %q", row.event, marker.ObjectID, marker.ObjectName, marker.HeadSHA, row.id, row.name, row.headSHA)
		}
		if !strings.HasPrefix(item.PayloadSummary, row.summary) {
			t.Errorf("%s: the marker's summary is %q, want it to begin %q", row.event, item.PayloadSummary, row.summary)
		}
		if strings.Contains(item.Payload, `"object_name"`) != (row.name != "") {
			t.Errorf("%s: the marker's payload %s names an object name: %t, want %t", row.event, item.Payload, !(row.name != ""), row.name != "")
		}
	}
}

func TestCheckRunMarkerKeepsTheFieldsNeededToPlaceIt(t *testing.T) {
	t.Parallel()
	_, body := githubFixtureBody(t, "recorded/check_run-created.json")
	item := copyMarkerOf(t, GithubEnvelopeInput{Event: "check_run", Delivery: ciTestDelivery, Body: body, EventID: "e", TraceID: "t"}, 1, "too large")
	var marker map[string]any
	if err := json.Unmarshal([]byte(item.Payload), &marker); err != nil {
		t.Fatal(err)
	}
	run, ok := marker["check_run"].(map[string]any)
	if !ok {
		t.Fatalf("marker has no check_run fields: %s", item.Payload)
	}
	app, _ := run["app"].(map[string]any)
	suite, _ := run["check_suite"].(map[string]any)
	if run["name"] != "Octocoders-linter" || run["status"] != "queued" || run["conclusion"] != nil ||
		app["id"] != float64(1000006) || suite["id"] != float64(1000002) {
		t.Fatalf("check_run = %v; want name Octocoders-linter, status queued, null conclusion, app 1000006 and suite 1000002", run)
	}
}

func filtersTake(filters []string, subject string) bool {
	return slices.ContainsFunc(filters, func(filter string) bool { return routing.Match(filter, subject) })
}

// GitHub's filters without the CI copies take, of every repository or of one, each kind of
// GithubTopicKinds right after the repository and with more tokens after it, and no subject under
// the ci kind, the copies' among them; a repository's take no other repository's.
func TestGitHubFiltersWithoutCITakeEveryKindButTheCopies(t *testing.T) {
	t.Parallel()
	if !slices.Contains(GithubTopicKinds, GithubCIKind) {
		t.Fatalf("GithubTopicKinds %v holds no %q, so this proves nothing", GithubTopicKinds, GithubCIKind)
	}
	every := GithubFiltersWithoutCI(GithubTopicPrefix + "*.*")
	one := GithubFiltersWithoutCI(GithubRepositoryPrefix("example-org", "example.repo"))
	for _, kind := range GithubTopicKinds {
		for _, subject := range []string{GithubSubject("example-org", "example.repo", kind), GithubSubject("example-org", "example.repo", kind+".7.comment")} {
			want := kind != GithubCIKind
			if filtersTake(every, subject) != want || filtersTake(one, subject) != want {
				t.Errorf("the filters take %s: every repository's %t, the repository's %t; want %t", subject, filtersTake(every, subject), filtersTake(one, subject), want)
			}
		}
	}
	copied := GithubCICopySubject("example-org", "example.repo", "check_run", "completed")
	if filtersTake(every, copied) || filtersTake(one, copied) {
		t.Errorf("the filters take the copy's subject %s", copied)
	}
	if other := GithubSubject("example-org", "other", "pr.7"); filtersTake(one, other) {
		t.Errorf("the repository's filters take another repository's %s", other)
	}
}

// A session's topic of GitHub's lane whose kind token is a wildcard follows every kind but the CI
// copies' (GithubSessionTopics): its expansion takes pr.7 and no copy, while the topic as written
// takes both; a topic that names a kind, ci among them, and one outside the lane stay as written.
func TestASessionsGitHubWildcardFollowsEveryKindButTheCICopies(t *testing.T) {
	t.Parallel()
	pr := GithubSubject("acme", "widgets", "pr.7")
	copied := GithubCICopySubject("acme", "widgets", GithubWorkflowJob, "completed")
	for _, topic := range []string{"notifications.github.acme.widgets.>", "notifications.github.acme.>", "notifications.github.>", "notifications.github.acme.widgets.*.>", "notifications.github.*.*.>"} {
		if !filtersTake([]string{topic}, copied) {
			t.Fatalf("%s does not take %s as written, so this proves nothing", topic, copied)
		}
		expanded := GithubSessionTopics(topic)
		if !filtersTake(expanded, pr) || filtersTake(expanded, copied) {
			t.Errorf("%s expands to %q, which takes %s: %t and %s: %t; want true and false", topic, expanded, pr, filtersTake(expanded, pr), copied, filtersTake(expanded, copied))
		}
		if NamesGithubNamedOnlyKind(topic) {
			t.Errorf("%s names the CI kind", topic)
		}
	}
	for _, topic := range []string{"notifications.github.acme.widgets.ci.>", "notifications.github.acme.widgets.pr.>", "notifications.dispatch.>", "notifications.github.acme.widgets.ci.workflow_job.completed"} {
		if got := GithubSessionTopics(topic); !slices.Equal(got, []string{topic}) {
			t.Errorf("%s expands to %q, want itself", topic, got)
		}
	}
	if !NamesGithubNamedOnlyKind("notifications.github.acme.widgets.ci.>") || !IsGithubNamedOnlySubject(copied) || IsGithubNamedOnlySubject(pr) {
		t.Error("the CI kind is not read where it is named")
	}
}

func TestGitHubCIKindCoversEverySubjectUnderTheKind(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{
		"notifications.github.acme.widgets.ci.workflow_job.completed",
		"notifications.github.acme.widgets.ci.hook_deliveries",
		"notifications.github.acme.widgets.ci.hook_deliveries.page.1",
	} {
		if !IsGithubNamedOnlySubject(subject) {
			t.Errorf("%s is under the CI kind, but was not recognized", subject)
		}
	}
	for _, subject := range []string{
		"notifications.github.acme.widgets.ci",
		"notifications.github.acme.widgets.pr.7",
		"notifications.dispatch.acme.widgets.ci.hook_deliveries",
	} {
		if IsGithubNamedOnlySubject(subject) {
			t.Errorf("%s is not under the CI kind, but was recognized", subject)
		}
	}
}
