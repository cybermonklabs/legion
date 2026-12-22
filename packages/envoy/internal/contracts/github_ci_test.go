package contracts

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts/fixturetest"
	"github.com/sjawhar/envoy/internal/routing"
)

// githubFixtureBody is the fixture of scripts/fixtures/github named name, or the consumer scenario
// fixturetest builds under that name, as the webhook route reads it, and the same body decoded
// into a map a row can change.
func githubFixtureBody(t *testing.T, name string) ([]byte, map[string]any) {
	t.Helper()
	raw := fixturetest.Github(t, filepath.Join("..", "..", "scripts", "fixtures", "github"), strings.TrimSuffix(name, ".json"))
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
			input := GithubEnvelopeInput{Event: row.event, Delivery: ciTestDelivery, Body: testGithubEvent(row.event, body), EventID: "e", TraceID: "t"}
			item, copied := GithubCICopy(input, raw)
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
			marker := GithubCICopyMarker(item, input, len(raw), "too large")
			var named GithubCIMarker
			if err := json.Unmarshal([]byte(marker.Payload), &named); err != nil || marker.Topic != item.Topic || marker.DedupeKey != item.DedupeKey ||
				named.Delivery != ciTestDelivery || named.Event != row.event || named.BodyBytes != len(raw) || named.BodyOmitted != "too large" {
				t.Errorf("the marker is %+v on %q under %q (%v), want one naming the delivery and its %d bytes on the copy's subject and key", named, marker.Topic, marker.DedupeKey, err, len(raw))
			}
		})
	}
}

// copyMarkerOf is the marker that stands for the copy of input's delivery (GithubCICopyMarker),
// whose body GitHub sent as raw.
func copyMarkerOf(t *testing.T, input GithubEnvelopeInput, raw []byte, bodyBytes int, reason string) Envelope {
	t.Helper()
	copied, ok := GithubCICopy(input, raw)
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
		{"pull_request", "pull-request-dequeued.json", "1000001", "", "2222222222222222222222222222222222222222", "pull_request dequeued example-org/example-repo: #42; body left out"},
		{"status", "status-example.json", "1000001", "default", "6113728f27ae82c7b1a177c8d03f9e96e0adf246", "status success example-org/Hello-World: default at 6113728f"},
		{"check_run", "recorded/check_run-created.json", "1000001", "", "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
			"check_run created scrubbed-login-2/Hello-World: Octocoders-linter check run 1000001 queued; body left out, 1 bytes, r"},
		{"check_suite", "recorded/check_suite-completed.json", "1000001", "", "ec26c3e57ca3a959ca5aad62de7213c562f8c821", "check_suite completed scrubbed-login-2/Hello-World: "},
	} {
		raw, body := githubFixtureBody(t, row.fixture)
		item := copyMarkerOf(t, GithubEnvelopeInput{Event: row.event, Delivery: ciTestDelivery, Body: testGithubEvent(row.event, body), EventID: "e", TraceID: "t"}, raw, 1, "r")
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
	raw, body := githubFixtureBody(t, "recorded/check_run-created.json")
	item := copyMarkerOf(t, GithubEnvelopeInput{Event: "check_run", Delivery: ciTestDelivery, Body: testGithubEvent("check_run", body), EventID: "e", TraceID: "t"}, raw, 1, "too large")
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

// A marker names each value as the body wrote it. A check run's empty name, status and conclusion
// stay empty and only a missing one is null; an App or a check suite the body holds as an object is
// named, with a null id where it has none. A check run's, a check suite's and a merge group's id and
// run attempt are named where the body holds them, a whole number in decimal digits and a number
// field that is no number as Go writes the value the body held. A pull request's summary names the
// body's own number, whatever its pull_request object holds.
func TestACICopyMarkerKeepsEachValueAsTheBodyWroteIt(t *testing.T) {
	t.Parallel()
	repository := map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}}
	for _, row := range []struct {
		name, event string
		body        map[string]any
		want        map[string]any
		summary     string
	}{
		{"a check run's empty texts, an App with no id and a suite with a null id", "check_run",
			map[string]any{"action": "created", "repository": repository, "check_run": map[string]any{"id": 7, "name": "", "status": "", "conclusion": "",
				"head_sha": "abc", "app": map[string]any{}, "check_suite": map[string]any{"id": nil}}},
			map[string]any{"object_id": "7", "check_run": map[string]any{"name": "", "status": "", "conclusion": "",
				"app": map[string]any{"id": nil}, "check_suite": map[string]any{"id": nil}}}, ""},
		{"a check run with no name, no conclusion, no App and no suite, in its second attempt", "check_run",
			map[string]any{"action": "created", "repository": repository, "check_run": map[string]any{"id": 7, "status": "queued", "head_sha": "abc", "run_attempt": 2}},
			map[string]any{"run_attempt": "2", "check_run": map[string]any{"name": nil, "status": "queued", "conclusion": nil}}, ""},
		{"a check suite's run attempt and an id past 2^53", "check_suite",
			map[string]any{"action": "completed", "repository": repository, "check_suite": map[string]any{"id": 1e21, "head_sha": "abc", "run_attempt": 3}},
			map[string]any{"object_id": "1000000000000000000000", "run_attempt": "3"}, "check_suite completed acme/widgets:  check suite 1000000000000000000000 "},
		{"a merge group's id and run attempt", "merge_group",
			map[string]any{"action": "checks_requested", "repository": repository, "merge_group": map[string]any{"id": 11, "run_attempt": 1, "head_sha": "abc", "head_ref": "q"}},
			map[string]any{"object_id": "11", "run_attempt": "1", "head_sha": "abc"}, "merge_group checks_requested acme/widgets: q; body left out"},
		{"a pull request's own number beside an empty pull_request", "pull_request",
			map[string]any{"action": "dequeued", "repository": repository, "number": 42, "pull_request": map[string]any{}},
			map[string]any{"object_id": "", "head_sha": ""}, "pull_request dequeued acme/widgets: #42; body left out"},
		{"a status whose id is an object", "status",
			map[string]any{"id": map[string]any{"a": 1}, "sha": "abc", "context": "ci", "state": "success", "repository": repository},
			map[string]any{"object_id": "map[a:1]", "object_name": "ci"}, "status success acme/widgets: ci at abc; body left out"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			raw, err := json.Marshal(row.body)
			if err != nil {
				t.Fatal(err)
			}
			item := copyMarkerOf(t, GithubEnvelopeInput{Event: row.event, Delivery: ciTestDelivery, Body: testGithubEvent(row.event, row.body), EventID: "e", TraceID: "t"}, raw, 1, "r")
			var marker map[string]any
			if err := json.Unmarshal([]byte(item.Payload), &marker); err != nil {
				t.Fatal(err)
			}
			for key, want := range row.want {
				if got, held := marker[key]; !held || !reflect.DeepEqual(got, want) {
					t.Errorf("the marker's %s is %#v (held: %t), want %#v: %s", key, got, held, want, item.Payload)
				}
			}
			if !strings.HasPrefix(item.PayloadSummary, row.summary) {
				t.Errorf("summary = %q, want it to begin %q", item.PayloadSummary, row.summary)
			}
		})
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
// copies' (GithubTopicWithoutCI): its expansion takes pr.7 and no copy, while the topic as written
// takes both; a topic that names a kind, ci among them, and one outside the lane stay as written.
func TestASessionsGitHubWildcardFollowsEveryKindButTheCICopies(t *testing.T) {
	t.Parallel()
	pr := GithubSubject("acme", "widgets", "pr.7")
	copied := GithubCICopySubject("acme", "widgets", GithubWorkflowJob, "completed")
	for _, topic := range []string{"notifications.github.acme.widgets.>", "notifications.github.acme.>", "notifications.github.>", "notifications.github.acme.widgets.*.>", "notifications.github.*.*.>"} {
		if !filtersTake([]string{topic}, copied) {
			t.Fatalf("%s does not take %s as written, so this proves nothing", topic, copied)
		}
		expanded := GithubTopicWithoutCI(topic)
		if !filtersTake(expanded, pr) || filtersTake(expanded, copied) {
			t.Errorf("%s expands to %q, which takes %s: %t and %s: %t; want true and false", topic, expanded, pr, filtersTake(expanded, pr), copied, filtersTake(expanded, copied))
		}
		if NamesGithubCI(topic) {
			t.Errorf("%s names the CI kind", topic)
		}
	}
	for _, topic := range []string{"notifications.github.acme.widgets.ci.>", "notifications.github.acme.widgets.pr.>", "notifications.dispatch.>", "notifications.github.acme.widgets.ci.workflow_job.completed"} {
		if got := GithubTopicWithoutCI(topic); !slices.Equal(got, []string{topic}) {
			t.Errorf("%s expands to %q, want itself", topic, got)
		}
	}
	if !NamesGithubCI("notifications.github.acme.widgets.ci.>") || !IsGithubCIKindSubject(copied) || IsGithubCIKindSubject(pr) {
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
		if !IsGithubCIKindSubject(subject) {
			t.Errorf("%s is under the CI kind, but was not recognized", subject)
		}
	}
	for _, subject := range []string{
		"notifications.github.acme.widgets.ci",
		"notifications.github.acme.widgets.pr.7",
		"notifications.dispatch.acme.widgets.ci.hook_deliveries",
	} {
		if IsGithubCIKindSubject(subject) {
			t.Errorf("%s is not under the CI kind, but was recognized", subject)
		}
	}
}
