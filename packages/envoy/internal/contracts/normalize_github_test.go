package contracts

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/logtest"
)

func TestSlackEnvelopeHandlesNonObjectEvent(t *testing.T) {
	t.Parallel()
	item := SlackEnvelope(SlackEnvelopeInput{
		EventID: "e-malformed",
		TraceID: "t-malformed",
		Body: map[string]any{
			"team_id":  "T01234567",
			"event_id": "Ev123",
			"event":    "not-an-object",
		},
	})
	if item.Topic != "notifications.slack.T01234567.unknown.message" {
		t.Fatalf("unexpected topic: %s", item.Topic)
	}
	if err := item.Validate(); err != nil {
		t.Fatalf("expected valid envelope: %v", err)
	}
}

func TestGithubEnvelopesPushToBranch(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "push",
		Delivery: "d-push-1",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"ref": "refs/heads/main",
			"repository": map[string]any{
				"full_name": "sjawhar/legion",
				"name":      "legion",
				"owner":     map[string]any{"login": "sjawhar"},
			},
		},
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("expected 1 envelope, got %d", len(items))
	}
	if items[0].Topic != "notifications.github.sjawhar.legion.push.branch.main" {
		t.Fatalf("unexpected topic: %s", items[0].Topic)
	}
}

func TestGithubEnvelopesPushToTag(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "push",
		Delivery: "d-push-2",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"ref": "refs/tags/v1.0.0",
			"repository": map[string]any{
				"full_name": "sjawhar/legion",
				"name":      "legion",
				"owner":     map[string]any{"login": "sjawhar"},
			},
		},
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("expected 1 envelope, got %d", len(items))
	}
	if items[0].Topic != "notifications.github.sjawhar.legion.push.tag.v1_0_0" {
		t.Fatalf("unexpected topic: %s", items[0].Topic)
	}
}

func TestGithubEnvelopesPushToDottedBranch(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "push",
		Delivery: "d-push-3",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"ref": "refs/heads/release.v2",
			"repository": map[string]any{
				"full_name": "sjawhar/legion",
				"name":      "legion",
				"owner":     map[string]any{"login": "sjawhar"},
			},
		},
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("expected 1 envelope, got %d", len(items))
	}
	if items[0].Topic != "notifications.github.sjawhar.legion.push.branch.release_v2" {
		t.Fatalf("unexpected topic: %s", items[0].Topic)
	}
}

func TestGithubEnvelopesPushToSlashedBranch(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "push",
		Delivery: "d-push-4",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"ref": "refs/heads/feat/foo",
			"repository": map[string]any{
				"full_name": "sjawhar/legion",
				"name":      "legion",
				"owner":     map[string]any{"login": "sjawhar"},
			},
		},
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("expected 1 envelope, got %d", len(items))
	}
	if items[0].Topic != "notifications.github.sjawhar.legion.push.branch.feat/foo" {
		t.Fatalf("unexpected topic: %s", items[0].Topic)
	}
}

func TestGithubEnvelopesPushToNonHeadsTagsRefDropsEnvelope(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "push",
		Delivery: "d-push-5",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"ref": "refs/pull/123/merge",
			"repository": map[string]any{
				"full_name": "sjawhar/legion",
				"name":      "legion",
				"owner":     map[string]any{"login": "sjawhar"},
			},
		},
	}, "@legion")
	if len(items) != 0 {
		t.Fatalf("expected 0 envelopes (non-heads/tags ref), got %d", len(items))
	}
}

func TestGithubEnvelopesWorkflowRunInProgress(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "workflow_run",
		Delivery: "d-wf-1",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"action": "in_progress",
			"repository": map[string]any{
				"full_name": "example-org/example-repo",
				"name":      "example-repo",
				"owner":     map[string]any{"login": "example-org"},
			},
			"workflow_run": map[string]any{
				"id":          float64(42),
				"name":        "CI",
				"path":        ".github/workflows/ci.yml",
				"head_branch": "main",
				"status":      "in_progress",
				"html_url":    "https://example-host/actions/runs/42",
			},
		},
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("expected 1 envelope, got %d", len(items))
	}
	if items[0].Topic != "notifications.github.example-org.example-repo.workflow.ci_yml.in_progress" {
		t.Fatalf("unexpected workflow topic: %s", items[0].Topic)
	}
	if got, want := items[0].PayloadSummary, "workflow CI main run 42 in_progress"; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}

func TestGithubEnvelopesWorkflowRunCompleted(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "workflow_run",
		Delivery: "d-wf-2",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"action": "completed",
			"repository": map[string]any{
				"full_name": "example-org/example-repo",
				"name":      "example-repo",
				"owner":     map[string]any{"login": "example-org"},
			},
			"workflow_run": map[string]any{
				"id":          float64(43),
				"name":        "Release Prod",
				"path":        ".github/workflows/release-prod.yaml",
				"head_branch": "main",
				"status":      "completed",
				"conclusion":  "success",
				"html_url":    "https://example-host/actions/runs/43",
			},
		},
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("expected 1 envelope, got %d", len(items))
	}
	if items[0].Topic != "notifications.github.example-org.example-repo.workflow.release-prod_yaml.completed" {
		t.Fatalf("unexpected workflow topic: %s", items[0].Topic)
	}
	if items[0].Payload == "" {
		t.Fatal("expected non-empty Payload for completed workflow_run")
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(items[0].Payload), &payload); err != nil {
		t.Fatalf("invalid payload JSON: %v", err)
	}
	if payload["conclusion"] != "success" || payload["run_id"] != "43" || payload["branch"] != "main" {
		t.Fatalf("unexpected payload: %v", payload)
	}
}

func TestGithubEnvelopesWorkflowRunLargeRunIDNotScientific(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "workflow_run",
		Delivery: "d-wf-bigid",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"action": "completed",
			"repository": map[string]any{
				"full_name": "sjawhar/legion",
				"name":      "legion",
				"owner":     map[string]any{"login": "sjawhar"},
			},
			"workflow_run": map[string]any{
				"id":          float64(25964358269),
				"name":        "Legion Envoy and Contracts",
				"path":        ".github/workflows/envoy-and-contracts.yaml",
				"head_branch": "main",
				"status":      "completed",
				"conclusion":  "success",
				"html_url":    "https://github.com/sjawhar/legion/actions/runs/25964358269",
			},
		},
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("expected 1 envelope, got %d", len(items))
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(items[0].Payload), &payload); err != nil {
		t.Fatalf("invalid payload JSON: %v", err)
	}
	if payload["run_id"] != "25964358269" {
		t.Fatalf("run_id rendered incorrectly: got %q, want %q", payload["run_id"], "25964358269")
	}
}

func TestGithubEnvelopesWorkflowRunMissingPathDropsEnvelope(t *testing.T) {
	t.Parallel()
	items := GithubEnvelopes(GithubEnvelopeInput{
		Event:    "workflow_run",
		Delivery: "d-wf-3",
		EventID:  "e1",
		TraceID:  "t1",
		Body: map[string]any{
			"action": "completed",
			"repository": map[string]any{
				"full_name": "sjawhar/legion",
				"name":      "legion",
				"owner":     map[string]any{"login": "sjawhar"},
			},
			"workflow_run": map[string]any{
				"id":     float64(44),
				"status": "completed",
			},
		},
	}, "@legion")
	if len(items) != 0 {
		t.Fatalf("expected 0 envelopes (missing path), got %d", len(items))
	}
}

func githubFixture(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", name+".json"))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode fixture %s: %v", name, err)
	}
	return body
}

func workflowRunEnvelopes(body map[string]any) []Envelope {
	return GithubEnvelopes(GithubEnvelopeInput{Event: "workflow_run", Delivery: "d-run", EventID: "e-run", TraceID: "t-run", Body: body}, "@legion")
}

func envelopeTopics(items []Envelope) []string {
	topics := make([]string, 0, len(items))
	for _, item := range items {
		topics = append(topics, item.Topic)
	}
	return topics
}

func TestGithubEnvelopesDefaultBranchWorkflowRunCopyGoesFirst(t *testing.T) {
	t.Parallel()
	items := workflowRunEnvelopes(githubFixture(t, "workflow-run-default-branch-schedule"))
	want := []string{
		"notifications.github.cybermonklabs.legion.default_branch.workflow.e2e_yaml.completed.schedule",
		"notifications.github.cybermonklabs.legion.workflow.e2e_yaml.completed",
	}
	if got := envelopeTopics(items); !slices.Equal(got, want) {
		t.Fatalf("topics = %q, want %q: the default-branch copy first, then the workflow envelope", got, want)
	}
	for _, item := range items {
		if err := item.Validate(); err != nil {
			t.Fatalf("the envelope on %s does not validate: %v", item.Topic, err)
		}
	}
	copied, workflow := items[0], items[1]
	if copied.DedupeKey != "github.d-run" || workflow.DedupeKey != "github.d-run" {
		t.Fatalf("dedupe keys = %q and %q, want github.d-run for both", copied.DedupeKey, workflow.DedupeKey)
	}
	equalised := copied
	equalised.Topic = workflow.Topic
	if !reflect.DeepEqual(equalised, workflow) {
		t.Fatalf("the copy differs from the workflow envelope in more than its topic:\ncopy     %+v\nworkflow %+v", copied, workflow)
	}
}

func TestGithubEnvelopesDefaultBranchWorkflowRunCopyNamesItsEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ fixture, event, copyTopic, workflowTopic string }{
		{
			fixture:       "workflow-run-default-branch-schedule",
			event:         "schedule",
			copyTopic:     "notifications.github.cybermonklabs.legion.default_branch.workflow.e2e_yaml.completed.schedule",
			workflowTopic: "notifications.github.cybermonklabs.legion.workflow.e2e_yaml.completed",
		},
		{
			fixture:       "workflow-run-default-branch-push",
			event:         "push",
			copyTopic:     "notifications.github.cybermonklabs.legion.default_branch.workflow.release-envoy-listener_yaml.completed.push",
			workflowTopic: "notifications.github.cybermonklabs.legion.workflow.release-envoy-listener_yaml.completed",
		},
	} {
		t.Run(tc.event, func(t *testing.T) {
			items := workflowRunEnvelopes(githubFixture(t, tc.fixture))
			if got, want := envelopeTopics(items), []string{tc.copyTopic, tc.workflowTopic}; !slices.Equal(got, want) {
				t.Fatalf("topics = %q, want %q", got, want)
			}
			for _, item := range items {
				if got := decodePayload(t, item.Payload)["event"]; got != tc.event {
					t.Errorf("the payload on %s gives event %q, want %q", item.Topic, got, tc.event)
				}
			}
		})
	}
}

// An associated pull request adds the run's pull request copy and keeps a scheduled default-branch
// run's own envelopes.
func TestGithubEnvelopesDefaultBranchWorkflowRunWithAPullRequestIsRelayed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		event, branch, head string
		want                []string
	}{
		{"schedule", "main", "CYBERMONKLABS/LEGION", []string{
			"notifications.github.cybermonklabs.legion.default_branch.workflow.e2e_yaml.completed.schedule",
			"notifications.github.cybermonklabs.legion.pr_workflow.7.e2e_yaml.completed",
			"notifications.github.cybermonklabs.legion.workflow.e2e_yaml.completed",
		}},
		{"pull_request", "main", "cybermonklabs/legion", []string{"notifications.github.cybermonklabs.legion.pr_workflow.7.e2e_yaml.completed"}},
		{"pull_request_target", "main", "cybermonklabs/legion", []string{"notifications.github.cybermonklabs.legion.pr_workflow.7.e2e_yaml.completed"}},
		{"push", "feature", "cybermonklabs/legion", []string{"notifications.github.cybermonklabs.legion.pr_workflow.7.e2e_yaml.completed"}},
		{"push", "main", "acme/fork", []string{"notifications.github.cybermonklabs.legion.pr_workflow.7.e2e_yaml.completed"}},
	} {
		t.Run(row.event+" "+row.branch+" "+row.head, func(t *testing.T) {
			body := githubFixture(t, "workflow-run-default-branch-schedule")
			run := mapValue(body["workflow_run"])
			run["pull_requests"] = []any{map[string]any{"number": float64(7)}}
			run["event"], run["head_branch"], run["head_repository"] = row.event, row.branch, map[string]any{"full_name": row.head}
			if got := envelopeTopics(workflowRunEnvelopes(body)); !slices.Equal(got, row.want) {
				t.Fatalf("topics = %q, want %q", got, row.want)
			}
		})
	}
}

func TestRetiredResultsWorkflowsFollowTheOrdinaryWorkflowRelayRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fixture, path, event, branch string
		topics                             []string
	}{
		{
			name: "a scheduled run of ci-results.yaml on main", fixture: "workflow-run-default-branch-schedule",
			path: ".github/workflows/ci-results.yaml", event: "schedule", branch: "main",
			topics: []string{
				"notifications.github.cybermonklabs.legion.default_branch.workflow.ci-results_yaml.completed.schedule",
				"notifications.github.cybermonklabs.legion.pr_workflow.7.ci-results_yaml.completed",
				"notifications.github.cybermonklabs.legion.pr_workflow.9.ci-results_yaml.completed",
				"notifications.github.cybermonklabs.legion.workflow.ci-results_yaml.completed",
			},
		},
		{
			name: "a push run of ci-results-push.yaml on a branch", fixture: "workflow-run-other-branch-dispatch",
			path: ".github/workflows/ci-results-push.yaml", event: "push", branch: "acme-1-browser-shards",
			topics: []string{
				"notifications.github.cybermonklabs.legion.pr_workflow.7.ci-results-push_yaml.completed",
				"notifications.github.cybermonklabs.legion.pr_workflow.9.ci-results-push_yaml.completed",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := githubFixture(t, tc.fixture)
			run := mapValue(body["workflow_run"])
			run["path"], run["event"], run["head_branch"] = tc.path, tc.event, tc.branch
			run["pull_requests"] = []any{map[string]any{"number": float64(7)}, map[string]any{"number": float64(9)}}
			items := workflowRunEnvelopes(body)
			if got := envelopeTopics(items); !slices.Equal(got, tc.topics) {
				t.Fatalf("topics = %q, want %q", got, tc.topics)
			}
			for _, item := range items {
				if err := item.Validate(); err != nil {
					t.Fatalf("the envelope on %s does not validate: %v", item.Topic, err)
				}
				payload := decodePayload(t, item.Payload)
				if payload["path"] != tc.path || payload["pr_numbers"] != "7,9" || item.DedupeKey != "github.d-run" {
					t.Errorf("the envelope on %s has path %q, pr_numbers %q and dedupe key %q; want %s, 7,9 and github.d-run",
						item.Topic, payload["path"], payload["pr_numbers"], item.DedupeKey, tc.path)
				}
			}
		})
	}
}

func TestGithubEnvelopesDefaultBranchWorkflowRunOnAnotherBranchHasNoCopy(t *testing.T) {
	t.Parallel()
	items := workflowRunEnvelopes(githubFixture(t, "workflow-run-other-branch-dispatch"))
	want := []string{"notifications.github.cybermonklabs.legion.workflow.dispatch-browser-nightly_yaml.completed"}
	if got := envelopeTopics(items); !slices.Equal(got, want) {
		t.Fatalf("topics = %q, want %q", got, want)
	}
	if got := decodePayload(t, items[0].Payload)["event"]; got != "workflow_dispatch" {
		t.Fatalf("payload event = %q, want workflow_dispatch", got)
	}
}

func TestGithubEnvelopesDefaultBranchWorkflowRunOfAForkHasNoCopy(t *testing.T) {
	t.Parallel()
	items := workflowRunEnvelopes(githubFixture(t, "workflow-run-fork-pull-request"))
	want := []string{"notifications.github.cli.cli.workflow.lint_yml.completed"}
	if got := envelopeTopics(items); !slices.Equal(got, want) {
		t.Fatalf("a fork's run on trunk published on %q, want %q alone", got, want)
	}
	body := githubFixture(t, "workflow-run-default-branch-schedule")
	mapValue(nested(body, "workflow_run", "head_repository"))["full_name"] = "CyberMonkLabs/Legion"
	if items := workflowRunEnvelopes(body); len(items) != 2 || !strings.HasPrefix(items[0].Topic, "notifications.github.cybermonklabs.legion.default_branch.") {
		t.Fatalf("a run whose head repository is the repository in other capitals published on %q, want its copy first", envelopeTopics(items))
	}
}

//nolint:paralleltest // it reads what the default logger writes (logtest.SetDefault).
func TestGithubEnvelopesDefaultBranchWorkflowCopyPastTheSubjectBoundIsLoggedAndDropped(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	shortest := len(GithubDefaultBranchWorkflowSubject("cybermonklabs", "legion", "", "completed", "schedule"))
	for _, tc := range []struct {
		name    string
		bytes   int
		dropped bool
	}{
		{name: "a copy of exactly SubjectMaxBytes", bytes: SubjectMaxBytes},
		{name: "a copy one byte past SubjectMaxBytes", bytes: SubjectMaxBytes + 1, dropped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := logged.Len()
			file := strings.Repeat("a", tc.bytes-shortest)
			body := githubFixture(t, "workflow-run-default-branch-schedule")
			mapValue(body["workflow_run"])["path"] = ".github/workflows/" + file
			copyTopic := GithubDefaultBranchWorkflowSubject("cybermonklabs", "legion", file, "completed", "schedule")
			workflowTopic := GithubWorkflowSubject("cybermonklabs", "legion", file, "completed")
			if len(copyTopic) != tc.bytes || len(workflowTopic) > SubjectMaxBytes {
				t.Fatalf("the copy's topic is %d bytes and the workflow's %d, want %d and at most %d", len(copyTopic), len(workflowTopic), tc.bytes, SubjectMaxBytes)
			}
			items := workflowRunEnvelopes(body)
			written := logged.String()[before:]
			if !tc.dropped {
				if got, want := envelopeTopics(items), []string{copyTopic, workflowTopic}; !slices.Equal(got, want) {
					t.Fatalf("published on %d topics of %v bytes, want the copy and the workflow envelope", len(got), topicLengths(got))
				}
				if written != "" {
					t.Fatalf("logged %q, want nothing: the copy went out", written)
				}
				return
			}
			if got := envelopeTopics(items); !slices.Equal(got, []string{workflowTopic}) {
				t.Fatalf("published on %d topics of %v bytes, want the workflow envelope alone", len(got), topicLengths(got))
			}
			lines := strings.Split(strings.TrimSpace(written), "\n")
			if written == "" || len(lines) != 1 {
				t.Fatalf("logged %q, want one line naming the run", written)
			}
			for _, want := range []string{"cybermonklabs/legion", "46014564776", "subject"} {
				if !strings.Contains(lines[0], want) {
					t.Errorf("logged %q, want a line naming %q", lines[0], want)
				}
			}
		})
	}
}

func topicLengths(topics []string) []int {
	lengths := make([]int, 0, len(topics))
	for _, topic := range topics {
		lengths = append(lengths, len(topic))
	}
	return lengths
}

func TestGithubEnvelopesDefaultBranchWorkflowRunMissingAFieldHasNoCopy(t *testing.T) {
	t.Parallel()
	const workflowTopic = "notifications.github.cybermonklabs.legion.workflow.e2e_yaml.completed"
	if items := workflowRunEnvelopes(githubFixture(t, "workflow-run-default-branch-schedule")); len(items) != 2 {
		t.Fatalf("the whole body published on %q, want its copy and its workflow envelope", envelopeTopics(items))
	}
	for name, change := range map[string]func(run, repository map[string]any){
		"no event":               func(run, _ map[string]any) { delete(run, "event") },
		"no default_branch":      func(_, repository map[string]any) { delete(repository, "default_branch") },
		"no head_branch":         func(run, _ map[string]any) { delete(run, "head_branch") },
		"no head_repository":     func(run, _ map[string]any) { delete(run, "head_repository") },
		"a null head_repository": func(run, _ map[string]any) { run["head_repository"] = nil },
		"an empty head_branch and default_branch": func(run, repository map[string]any) {
			run["head_branch"], repository["default_branch"] = "", ""
		},
		"no head_repository and no repository full_name": func(run, repository map[string]any) {
			delete(run, "head_repository")
			delete(repository, "full_name")
		},
	} {
		t.Run(name, func(t *testing.T) {
			body := githubFixture(t, "workflow-run-default-branch-schedule")
			change(mapValue(body["workflow_run"]), mapValue(body["repository"]))
			if got := envelopeTopics(workflowRunEnvelopes(body)); !slices.Equal(got, []string{workflowTopic}) {
				t.Fatalf("topics = %q, want %q alone", got, workflowTopic)
			}
		})
	}
}

func githubBodyFixture(event, text string) map[string]any {
	user := map[string]any{"login": "author"}
	pullRequest := map[string]any{"number": float64(42), "title": "A change", "head": map[string]any{"sha": "head-sha"},
		"html_url": "https://github.com/example-org/example-repo/pull/42"}
	body := map[string]any{"repository": map[string]any{"full_name": "example-org/example-repo"}}
	switch event {
	case "pull_request_review":
		body["action"], body["pull_request"] = "submitted", pullRequest
		body["review"] = map[string]any{"id": float64(7), "state": "changes_requested", "body": text, "user": user,
			"commit_id": "head-sha", "submitted_at": "2026-12-22T06:00:00Z",
			"html_url": "https://github.com/example-org/example-repo/pull/42#pullrequestreview-7"}
	case "issue_comment":
		body["action"] = "created"
		body["issue"] = map[string]any{"number": float64(42), "title": "A change", "pull_request": map[string]any{}}
		body["comment"] = map[string]any{"body": text, "user": user,
			"html_url": "https://github.com/example-org/example-repo/pull/42#issuecomment-8"}
	case "pull_request_review_comment":
		body["action"], body["pull_request"] = "created", pullRequest
		body["comment"] = map[string]any{"body": text, "user": user, "path": "main.go", "line": float64(3),
			"html_url": "https://github.com/example-org/example-repo/pull/42#discussion_r9"}
	case "pull_request":
		pullRequest["body"], pullRequest["user"] = text, user
		body["action"], body["pull_request"] = "edited", pullRequest
	case "issues":
		body["action"] = "opened"
		body["issue"] = map[string]any{"number": float64(42), "title": "A change", "body": text, "user": user}
	}
	return body
}

func runesOf(n int) string {
	return strings.Repeat("界", n-len("last line")) + "last line"
}

func TestGithubPayloadCapsEachBodyAtItsKindsCap(t *testing.T) {
	t.Parallel()
	tests := []struct {
		event     string
		runes     int
		wantRunes int
	}{
		{event: "pull_request_review", runes: 3000, wantRunes: 3000},
		{event: "issue_comment", runes: 3000, wantRunes: 3000},
		{event: "pull_request_review_comment", runes: 3000, wantRunes: 3000},
		{event: "pull_request_review", runes: maxEnvelopeBodyRunes, wantRunes: maxEnvelopeBodyRunes},
		{event: "pull_request_review", runes: maxEnvelopeBodyRunes + 1, wantRunes: maxEnvelopeBodyRunes},
		{event: "issue_comment", runes: maxEnvelopeBodyRunes + 1, wantRunes: maxEnvelopeBodyRunes},
		{event: "pull_request_review_comment", runes: maxEnvelopeBodyRunes + 1, wantRunes: maxEnvelopeBodyRunes},
		{event: "pull_request", runes: 3000, wantRunes: maxEnvelopeTextRunes},
		{event: "issues", runes: 3000, wantRunes: maxEnvelopeTextRunes},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s of %d runes", tt.event, tt.runes), func(t *testing.T) {
			t.Parallel()
			text := runesOf(tt.runes)
			payload := decodePayload(t, GithubEnvelope(GithubEnvelopeInput{
				Event: tt.event, Delivery: "d1", EventID: "e1", TraceID: "t1", Body: githubBodyFixture(tt.event, text),
			}).Payload)
			if got := utf8.RuneCountInString(payload["body"]); got != tt.wantRunes {
				t.Fatalf("payload body has %d runes, want %d", got, tt.wantRunes)
			}
			if want := string([]rune(text)[:tt.wantRunes]); payload["body"] != want {
				t.Fatalf("payload body is not the first %d runes of the webhook's: ends %q", tt.wantRunes, payload["body"][len(payload["body"])-12:])
			}
			truncated, found := payload["body_truncated"]
			if cut := tt.wantRunes < tt.runes; cut != found || (cut && truncated != "true") {
				t.Fatalf("body_truncated = %q (present %t), want present %t", truncated, found, cut)
			}
		})
	}
}

var githubEventsNotNormalized = []string{
	"branch_protection_rule", "code_scanning_alert", "commit_comment", "create", "delete",
	"dependabot_alert", "deployment", "deployment_status", "discussion", "discussion_comment",
	"fork", "gollum", "issue_dependencies", "label",
	"member", "meta", "milestone", "package", "page_build", "ping", "project_card",
	"projects_v2_item", "public", "pull_request_review_thread", "registry_package", "release",
	"repository_ruleset", "secret_scanning_alert", "security_advisory", "star",
	"status", "team_add", "watch", "workflow_dispatch", "workflow_job",
}

func TestGithubEnvelopesPublishNoEventTheListenerDoesNotNormalize(t *testing.T) {
	t.Parallel()
	for _, event := range githubEventsNotNormalized {
		t.Run(event, func(t *testing.T) {
			if _, named := githubEventKinds[event]; named {
				t.Fatalf("%s is named in githubEventKinds, so it is normalized and does not belong in this list", event)
			}
			body := map[string]any{
				"action":       "created",
				"number":       float64(5),
				"pull_request": map[string]any{"number": float64(5)},
				"issue":        map[string]any{"number": float64(5), "pull_request": map[string]any{}},
				"comment":      map[string]any{"body": "hey @legion"},
				"sender":       map[string]any{"login": "octocat", "type": "User"},
				"repository": map[string]any{
					"name": "example-repo", "full_name": "example-org/example-repo",
					"owner": map[string]any{"login": "example-org"},
				},
			}
			items := GithubEnvelopes(GithubEnvelopeInput{Event: event, Delivery: "d", EventID: "e", TraceID: "t", Body: body}, "@legion")
			if len(items) != 0 {
				t.Fatalf("%s published %d envelopes, the first on %s with payload %q; want none", event, len(items), items[0].Topic, items[0].Payload)
			}
			if topic := githubTopic("example-org", "example-repo", event, body); topic != "" {
				t.Fatalf("%s has topic %s, want none", event, topic)
			}
		})
	}
}

func TestEveryPublishedGithubEnvelopeCarriesAJSONObjectPayload(t *testing.T) {
	t.Parallel()
	fixture := func(name string) map[string]any {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", name+".json"))
		if err != nil {
			t.Fatalf("read fixture: %v", err)
		}
		body := map[string]any{}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("decode fixture %s: %v", name, err)
		}
		return body
	}
	withBody := func(name, object, text string) map[string]any {
		body := fixture(name)
		mapValue(body[object])["body"] = text
		return body
	}
	withAction := func(name, action string) map[string]any {
		body := fixture(name)
		body["action"] = action
		return body
	}
	long := strings.Repeat("🔥", 70_000) + " @legion"
	notUTF8 := "a \xff\xfe b \xed\xa0\x80 c @legion"
	issue := map[string]any{
		"action": "opened",
		"issue": map[string]any{
			"number": float64(3), "title": "An issue", "body": "its body",
			"user": map[string]any{"login": "octocat"}, "html_url": "https://example.invalid/example-org/example-repo/issues/3",
		},
		"sender": map[string]any{"login": "octocat", "type": "User"},
		"repository": map[string]any{
			"name": "example-repo", "full_name": "example-org/example-repo",
			"owner": map[string]any{"login": "example-org"},
		},
	}
	cases := []struct {
		name     string
		event    string
		body     map[string]any
		none     bool
		mentions bool
	}{
		{name: "pull_request", event: "pull_request", body: fixture("pull-request-opened")},
		{name: "issues", event: "issues", body: issue},
		{name: "sub_issues", event: "sub_issues", body: fixture("sub-issues-added")},
		{name: "push", event: "push", body: fixture("push")},
		{name: "check_run of a finished Actions job", event: "check_run", body: fixture("check-run-actions-job-without-pr")},
		{name: "check_suite", event: "check_suite", body: fixture("check-suite-first"), none: true},
		{name: "workflow_run", event: "workflow_run", body: fixture("workflow-run-without-pr")},
		{name: "issue_comment", event: "issue_comment", body: fixture("issue-comment-created")},
		{name: "issue_comment edited", event: "issue_comment", body: fixture("issue-comment-edited")},
		{name: "issue_comment deleted", event: "issue_comment", body: withAction("issue-comment-created", "deleted")},
		{name: "issue_comment past every cap", event: "issue_comment", body: withBody("issue-comment-pr-created", "comment", long), mentions: true},
		{name: "issue_comment not UTF-8", event: "issue_comment", body: withBody("issue-comment-pr-created", "comment", notUTF8), mentions: true},
		{name: "pull_request_review", event: "pull_request_review", body: fixture("pull-request-review-submitted")},
		{name: "pull_request_review past every cap", event: "pull_request_review", body: withBody("pull-request-review-submitted", "review", long), mentions: true},
		{name: "pull_request_review_comment", event: "pull_request_review_comment", body: fixture("pull-request-review-comment-created")},
		{name: "pull_request_review_comment edited", event: "pull_request_review_comment", body: withAction("pull-request-review-comment-created", "edited")},
		{name: "pull_request_review_comment not UTF-8", event: "pull_request_review_comment", body: withBody("pull-request-review-comment-created", "comment", notUTF8), mentions: true},
		{name: "merge_group", event: "merge_group", body: map[string]any{
			"action":      "checks_requested",
			"merge_group": map[string]any{"head_sha": "2222222222222222222222222222222222222222", "head_ref": "refs/heads/gh-readonly-queue/main/pr-42-1111111111111111111111111111111111111111", "base_sha": "1111111111111111111111111111111111111111", "base_ref": "refs/heads/main"},
			"repository":  map[string]any{"name": "example-repo", "full_name": "example-org/example-repo", "owner": map[string]any{"login": "example-org"}},
		}},
		{name: "repository", event: "repository", body: map[string]any{
			"action":     "privatized",
			"repository": map[string]any{"id": float64(186853002), "name": "example-repo", "full_name": "example-org/example-repo", "owner": map[string]any{"login": "example-org"}},
			"sender":     map[string]any{"id": float64(1), "login": "octocat", "type": "User"},
		}},
		{name: "installation", event: "installation", body: map[string]any{
			"action":       "deleted",
			"installation": map[string]any{"id": float64(2), "account": map[string]any{"login": "octocat"}},
			"repositories": []any{map[string]any{"id": float64(1296269), "full_name": "octocat/Hello-World"}},
		}},
		{name: "installation_repositories", event: "installation_repositories", body: map[string]any{
			"action":               "removed",
			"installation":         map[string]any{"id": float64(2), "account": map[string]any{"login": "octocat"}},
			"repositories_removed": []any{map[string]any{"id": float64(1296269), "full_name": "octocat/Hello-World"}},
		}},
		{name: "github_app_authorization", event: "github_app_authorization", body: map[string]any{
			"action": "revoked",
			"sender": map[string]any{"id": float64(1), "login": "octocat", "type": "User"},
		}},
	}
	published := map[string]bool{}
	for _, tc := range cases {
		published[tc.event] = true
		t.Run(tc.name, func(t *testing.T) {
			items := GithubEnvelopes(GithubEnvelopeInput{Event: tc.event, Delivery: "d", EventID: "e", TraceID: "t", Body: tc.body}, "@legion")
			if tc.none {
				if len(items) != 0 {
					t.Fatalf("published %d envelopes, want none", len(items))
				}
				return
			}
			if len(items) == 0 {
				t.Fatal("published nothing")
			}
			if tc.mentions && len(items) != 3 {
				t.Fatalf("published %d envelopes, want 3: a body that mentions the trigger fans out", len(items))
			}
			for _, item := range items {
				wire, err := json.Marshal(item)
				if err != nil {
					t.Fatal(err)
				}
				var stored struct {
					Payload *string `json:"payload"`
				}
				if err := json.Unmarshal(wire, &stored); err != nil {
					t.Fatal(err)
				}
				if stored.Payload == nil {
					t.Fatalf("the envelope on %s carries no payload: %s", item.Topic, wire)
				}
				var object map[string]any
				if err := json.Unmarshal([]byte(*stored.Payload), &object); err != nil || object == nil {
					t.Fatalf("the envelope on %s carries payload %q, which is no JSON object (%v)", item.Topic, *stored.Payload, err)
				}
			}
		})
	}
	for event := range githubEventKinds {
		if !published[event] {
			t.Errorf("no case publishes %s, which githubEventKinds names", event)
		}
	}
}

func TestGithubSummary(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		event string
		body  map[string]any
		want  string
	}{
		{
			name:  "created issue comment uses its first line",
			event: "issue_comment",
			body: map[string]any{
				"action":     "created",
				"repository": map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
				"issue":      map[string]any{"number": 17},
				"comment":    map[string]any{"body": "Ship it\nwith a follow-up", "user": map[string]any{"login": "commenter"}},
			},
			want: "comment on example-org/example-repo#17 by commenter: Ship it",
		},
		{
			name:  "edited issue comment omits its body",
			event: "issue_comment",
			body: map[string]any{
				"action":     "edited",
				"repository": map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
				"issue":      map[string]any{"number": 17},
				"comment":    map[string]any{"body": "changed", "user": map[string]any{"login": "commenter"}},
			},
			want: "comment edited on example-org/example-repo#17 by commenter",
		},
		{
			name:  "deleted issue comment omits its body",
			event: "issue_comment",
			body: map[string]any{
				"action":     "deleted",
				"repository": map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
				"issue":      map[string]any{"number": 17},
				"comment":    map[string]any{"body": "removed", "user": map[string]any{"login": "commenter"}},
			},
			want: "comment deleted on example-org/example-repo#17 by commenter",
		},
		{
			name:  "review comment includes location and excerpt",
			event: "pull_request_review_comment",
			body: map[string]any{
				"action":       "created",
				"repository":   map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
				"pull_request": map[string]any{"number": 18},
				"comment": map[string]any{
					"body": "Use the existing helper",
					"user": map[string]any{"login": "reviewer"},
					"path": "internal/contracts/normalize.go",
					"line": 42,
				},
			},
			want: "review comment on example-org/example-repo#18 by reviewer (internal/contracts/normalize.go:42): Use the existing helper",
		},
		{
			name:  "edited review comment omits its body",
			event: "pull_request_review_comment",
			body: map[string]any{
				"action":       "edited",
				"repository":   map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
				"pull_request": map[string]any{"number": 18},
				"comment": map[string]any{
					"body": "secret edit body",
					"user": map[string]any{"login": "reviewer"},
					"path": "internal/contracts/normalize.go",
					"line": 42,
				},
			},
			want: "review comment edited on example-org/example-repo#18 by reviewer (internal/contracts/normalize.go:42)",
		},
		{
			name:  "review includes state and nonempty body",
			event: "pull_request_review",
			body: map[string]any{
				"repository":   map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
				"pull_request": map[string]any{"number": 19},
				"review":       map[string]any{"state": "approved", "body": "Looks good", "user": map[string]any{"login": "reviewer"}},
			},
			want: "review approved on example-org/example-repo#19 by reviewer: Looks good",
		},
		{
			name:  "review excludes empty body",
			event: "pull_request_review",
			body: map[string]any{
				"repository":   map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
				"pull_request": map[string]any{"number": 19},
				"review":       map[string]any{"state": "commented", "user": map[string]any{"login": "reviewer"}},
			},
			want: "review commented on example-org/example-repo#19 by reviewer",
		},
		{
			name:  "opened pull request includes title",
			event: "pull_request",
			body: map[string]any{
				"action":       "opened",
				"repository":   map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
				"pull_request": map[string]any{"number": 20, "title": "Improve envelopes"},
			},
			want: "pr opened: example-org/example-repo#20 Improve envelopes",
		},
		{
			name:  "merged pull request includes merger and short SHA",
			event: "pull_request",
			body: map[string]any{
				"action":     "closed",
				"repository": map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
				"pull_request": map[string]any{
					"number":           20,
					"merged":           true,
					"merged_by":        map[string]any{"login": "merger"},
					"merge_commit_sha": "abcdef0123456789",
				},
			},
			want: "pr merged: example-org/example-repo#20 by merger → abcdef0",
		},
		{
			name:  "issue includes title",
			event: "issues",
			body: map[string]any{
				"action":     "opened",
				"repository": map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
				"issue":      map[string]any{"number": 21, "title": "Document the payload"},
			},
			want: "issue opened: example-org/example-repo#21 Document the payload",
		},
		{
			name:  "push includes branch subject short SHA and pusher",
			event: "push",
			body: map[string]any{
				"repository":  map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
				"ref":         "refs/heads/feature/demo",
				"after":       "0123456789abcdef",
				"pusher":      map[string]any{"name": "pusher"},
				"head_commit": map[string]any{"message": "Ship the normalizer\nwith details"},
			},
			want: "push to feature/demo: Ship the normalizer (0123456) by pusher",
		},
		{
			name:  "workflow includes conclusion",
			event: "workflow_run",
			body: map[string]any{
				"repository": map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
				"workflow_run": map[string]any{
					"id":          float64(22),
					"name":        "Checks",
					"head_branch": "main",
					"status":      "completed",
					"conclusion":  "success",
				},
			},
			want: "workflow Checks main run 22 completed/success",
		},
		{
			name:  "workflow omits an empty conclusion separator",
			event: "workflow_run",
			body: map[string]any{
				"repository": map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
				"workflow_run": map[string]any{
					"id":          float64(23),
					"name":        "Checks",
					"head_branch": "main",
					"status":      "in_progress",
				},
			},
			want: "workflow Checks main run 23 in_progress",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := githubSummary(tt.event, tt.body)
			if got != tt.want {
				t.Fatalf("githubSummary(%q) = %q, want %q", tt.event, got, tt.want)
			}
			if len([]rune(got)) > 160 {
				t.Fatalf("summary is %d runes, want at most 160", len([]rune(got)))
			}
			if strings.Contains(got, "\n") {
				t.Fatalf("summary contains a newline: %q", got)
			}
		})
	}
}

func TestGithubPayloadFields(t *testing.T) {
	t.Parallel()
	longBody := strings.Repeat("a", maxEnvelopeBodyRunes+1)
	longBodyWithFooter := strings.Repeat("a", maxEnvelopeBodyRunes+1) + `<!-- legion:{"session":"worker-1"} -->`
	realLongSubject := "fix(agent-secrets): keep the session identity in the exec child, wait for enrollment," +
		" and stop login-status reporting a refused credential (#1589)"
	tests := []struct {
		name        string
		event       string
		body        map[string]any
		want        map[string]string
		omitted     []string
		wantBodyLen int
	}{
		{
			name:  "push carries delivery facts",
			event: "push",
			body: map[string]any{
				"repository":  map[string]any{"full_name": "example-org/example-repo", "id": float64(123), "node_id": "repo-node"},
				"ref":         "refs/heads/main",
				"before":      "1111111111111111",
				"after":       "2222222222222222",
				"pusher":      map[string]any{"name": "pusher"},
				"head_commit": map[string]any{"message": "Add actionable payloads\n\nBody"},
				"commits":     []any{map[string]any{"id": "1"}, map[string]any{"id": "2"}},
				"compare":     "https://example-host/compare",
				"sender":      map[string]any{"login": "sender"},
				"forced":      true,
			},
			want: map[string]string{
				"after": "2222222222222222", "before": "1111111111111111", "pusher": "pusher",
				"head_subject": "Add actionable payloads", "commit_count": "2", "compare_url": "https://example-host/compare",
				"sender": "sender", "repository_id": "123", "repository_node_id": "repo-node", "forced": "true",
			},
		},
		{
			name:  "ordinary push carries false",
			event: "push",
			body:  map[string]any{"repository": map[string]any{"full_name": "example-org/example-repo"}, "ref": "refs/heads/main", "forced": false},
			want:  map[string]string{"forced": "false"},
		},
		{
			name:    "push without a force flag",
			event:   "push",
			body:    map[string]any{"repository": map[string]any{"full_name": "example-org/example-repo"}, "ref": "refs/heads/main"},
			omitted: []string{"forced"},
		},
		{
			name:    "push with a non-boolean force flag",
			event:   "push",
			body:    map[string]any{"repository": map[string]any{"full_name": "example-org/example-repo"}, "ref": "refs/heads/main", "forced": "true"},
			omitted: []string{"forced"},
		},
		{
			name:  "push caps a head commit's first line at the envelope's text cap",
			event: "push",
			body: map[string]any{
				"repository":  map[string]any{"full_name": "example-org/example-repo"},
				"ref":         "refs/heads/main",
				"head_commit": map[string]any{"message": strings.Repeat("s", 3000) + "\n\nBody"},
			},
			want: map[string]string{"head_subject": strings.Repeat("s", 2048) + "…"},
		},
		{
			name:  "push keeps a long real subject line whole",
			event: "push",
			body: map[string]any{
				"repository":  map[string]any{"full_name": "example-org/example-repo"},
				"ref":         "refs/heads/main",
				"head_commit": map[string]any{"message": realLongSubject + "\n\nBody"},
			},
			want: map[string]string{"head_subject": realLongSubject},
		},
		{
			name:  "merged pull request carries merge and ref facts",
			event: "pull_request",
			body: map[string]any{
				"action":     "closed",
				"repository": map[string]any{"full_name": "example-org/example-repo"},
				"pull_request": map[string]any{
					"number": 24,
					"merged": true,
					"head": map[string]any{
						"sha": "head-sha", "ref": "feature/payloads",
						"repo": map[string]any{"full_name": "example-org/example-repo"},
					},
					"base":             map[string]any{"ref": "main", "sha": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
					"merge_commit_sha": "merge-sha",
					"merged_by":        map[string]any{"login": "merger"},
					"updated_at":       "2026-09-07T10:01:00Z",
				},
			},
			want: map[string]string{
				"head_sha": "head-sha", "head_ref": "feature/payloads", "base_ref": "main", "merged": "true",
				"base_sha":         "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				"head_repo":        "example-org/example-repo",
				"merge_commit_sha": "merge-sha", "merged_by": "merger", "updated_at": "2026-09-07T10:01:00Z",
			},
		},
		{
			name:  "a fork's pull request names the fork as its head repository",
			event: "pull_request",
			body: map[string]any{
				"action":     "opened",
				"repository": map[string]any{"full_name": "example-org/example-repo"},
				"pull_request": map[string]any{
					"number": 25,
					"head": map[string]any{
						"sha": "fork-sha", "ref": "patch-1",
						"repo": map[string]any{"full_name": "stranger/example-repo"},
					},
					"base": map[string]any{"ref": "main"},
				},
			},
			want:    map[string]string{"head_repo": "stranger/example-repo", "head_sha": "fork-sha"},
			omitted: []string{"base_sha"},
		},
		{
			name:  "a pull request labeled after it closed unmerged carries its closed state",
			event: "pull_request",
			body: map[string]any{
				"action":     "labeled",
				"repository": map[string]any{"full_name": "example-org/example-repo"},
				"pull_request": map[string]any{
					"number": 27, "state": "closed", "merged": false,
					"head": map[string]any{"sha": "head-sha", "ref": "feature/payloads"},
					"base": map[string]any{"ref": "main"},
				},
			},
			want: map[string]string{"action": "labeled", "state": "closed", "merged": "false"},
		},
		{
			name:  "workflow run carries branch, trigger event and pull request facts",
			event: "workflow_run",
			body: map[string]any{
				"action":     "completed",
				"repository": map[string]any{"full_name": "example-org/example-repo"},
				"workflow_run": map[string]any{
					"id":             float64(25),
					"run_attempt":    float64(2),
					"event":          "pull_request",
					"head_sha":       "workflow-sha",
					"head_branch":    "feature/payloads",
					"pull_requests":  []any{map[string]any{"number": float64(12)}, map[string]any{"number": float64(34)}},
					"run_started_at": "2026-09-07T10:00:00Z",
					"updated_at":     "2026-09-07T10:01:00Z",
				},
			},
			want: map[string]string{
				"run_id": "25", "run_attempt": "2", "event": "pull_request", "head_sha": "workflow-sha", "branch": "feature/payloads",
				"head_branch": "feature/payloads", "pr_numbers": "12,34", "run_started_at": "2026-09-07T10:00:00Z",
				"updated_at": "2026-09-07T10:01:00Z",
			},
		},
		{
			name:  "edited comment signals body change without resending it",
			event: "issue_comment",
			body: map[string]any{
				"action":     "edited",
				"repository": map[string]any{"full_name": "example-org/example-repo"},
				"issue":      map[string]any{"number": 26},
				"comment":    map[string]any{"body": "Do not resend this", "user": map[string]any{"login": "commenter"}},
			},
			want:    map[string]string{"body_changed": "true"},
			omitted: []string{"body"},
		},
		{
			name:  "review comment carries location and head sha",
			event: "pull_request_review_comment",
			body: map[string]any{
				"action":       "created",
				"repository":   map[string]any{"full_name": "example-org/example-repo"},
				"pull_request": map[string]any{"number": 27, "head": map[string]any{"sha": "comment-head-sha"}},
				"comment": map[string]any{
					"body": "Use the helper", "path": "internal/contracts/normalize.go", "original_line": float64(44),
				},
			},
			want: map[string]string{
				"path": "internal/contracts/normalize.go", "line": "44", "head_sha": "comment-head-sha",
			},
		},
		{
			name:  "review carries commit_id, head_sha, and state",
			event: "pull_request_review",
			body: map[string]any{
				"action":       "submitted",
				"repository":   map[string]any{"full_name": "example-org/example-repo"},
				"pull_request": map[string]any{"number": 27, "head": map[string]any{"sha": "review-head-sha"}},
				"review": map[string]any{
					"body": "Ship it", "state": "approved", "commit_id": "review-commit-sha",
					"submitted_at": nil, "user": map[string]any{"login": "reviewer"},
				},
			},
			want: map[string]string{
				"commit_id": "review-commit-sha", "head_sha": "review-head-sha", "state": "approved",
			},
			omitted: []string{"review_id", "submitted_at"},
		},
		{
			name:  "a review carries GitHub's review id and its submission time",
			event: "pull_request_review",
			body: map[string]any{
				"action":       "submitted",
				"repository":   map[string]any{"full_name": "example-org/example-repo"},
				"pull_request": map[string]any{"number": 19, "head": map[string]any{"sha": "head-sha"}},
				"review": map[string]any{"id": float64(5325101010), "state": "approved", "commit_id": "head-sha",
					"submitted_at": "2026-09-26T12:03:00Z", "user": map[string]any{"login": "reviewer"}},
			},
			want: map[string]string{"review_id": "5325101010", "submitted_at": "2026-09-26T12:03:00Z"},
		},
		{
			name:  "long comment body is capped and marked",
			event: "issue_comment",
			body: map[string]any{
				"action":     "created",
				"repository": map[string]any{"full_name": "example-org/example-repo"},
				"issue":      map[string]any{"number": 28},
				"comment":    map[string]any{"body": longBody, "user": map[string]any{"login": "commenter"}},
			},
			want:        map[string]string{"body_truncated": "true"},
			omitted:     []string{"legion_footer"},
			wantBodyLen: maxEnvelopeBodyRunes,
		},
		{
			name:  "legion footer survives truncation of the capped body",
			event: "issue_comment",
			body: map[string]any{
				"action":     "created",
				"repository": map[string]any{"full_name": "example-org/example-repo"},
				"issue":      map[string]any{"number": 29},
				"comment":    map[string]any{"body": longBodyWithFooter, "user": map[string]any{"login": "commenter"}},
			},
			want:        map[string]string{"body_truncated": "true", "legion_footer": "true"},
			wantBodyLen: maxEnvelopeBodyRunes,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload := decodePayload(t, GithubEnvelope(GithubEnvelopeInput{
				Event: tt.event, Delivery: "delivery", EventID: "event", TraceID: "trace", Body: tt.body,
			}).Payload)
			for key, want := range tt.want {
				if got := payload[key]; got != want {
					t.Fatalf("payload[%q] = %q, want %q", key, got, want)
				}
			}
			for _, key := range tt.omitted {
				if _, found := payload[key]; found {
					t.Fatalf("payload unexpectedly contains %q: %q", key, payload[key])
				}
			}
			if tt.wantBodyLen != 0 && len([]rune(payload["body"])) != tt.wantBodyLen {
				t.Fatalf("body has %d runes, want %d", len([]rune(payload["body"])), tt.wantBodyLen)
			}
		})
	}
}

func TestTheEnvelopeCarriesTheMergeTime(t *testing.T) {
	t.Parallel()
	pullRequest := func(action string, merged bool, mergedAt any) map[string]any {
		return map[string]any{
			"action":     action,
			"repository": map[string]any{"full_name": "example-org/example-repo"},
			"pull_request": map[string]any{
				"number": 26, "merged": merged, "merged_at": mergedAt,
				"merge_commit_sha": "3333333333333333333333333333333333333333",
				"head":             map[string]any{"sha": "head-sha", "ref": "feature/payloads"},
				"base":             map[string]any{"ref": "main"},
				"updated_at":       "2026-09-08T10:00:00Z",
			},
		}
	}
	envelope := func(body map[string]any) map[string]string {
		return decodePayload(t, GithubEnvelope(GithubEnvelopeInput{
			Event: "pull_request", Delivery: "delivery", EventID: "event", TraceID: "trace", Body: body,
		}).Payload)
	}
	if got := envelope(pullRequest("closed", true, "2026-09-07T10:00:59Z"))["merged_at"]; got != "2026-09-07T10:00:59Z" {
		t.Fatalf("the merged pull request's payload[merged_at] = %q, want 2026-09-07T10:00:59Z as GitHub sent it", got)
	}
	if got, found := envelope(pullRequest("opened", false, nil))["merged_at"]; found {
		t.Fatalf("the open pull request's payload carries merged_at %q, want no such field", got)
	}
}

func TestEnvelopeTitlesAreCappedAtTheEnvelopeTextCap(t *testing.T) {
	t.Parallel()
	repository := map[string]any{"full_name": "example-org/example-repo"}
	comment := map[string]any{"body": "noted", "user": map[string]any{"login": "commenter"}}
	review := map[string]any{
		"id": float64(7), "state": "approved", "body": "ok", "user": map[string]any{"login": "reviewer"},
		"submitted_at": "2026-09-26T00:00:00Z",
	}
	bodies := map[string]func(title string) map[string]any{
		"issue_comment": func(title string) map[string]any {
			return map[string]any{"action": "created", "repository": repository, "comment": comment,
				"issue": map[string]any{"number": float64(3), "title": title}}
		},
		"issues": func(title string) map[string]any {
			return map[string]any{"action": "opened", "repository": repository,
				"issue": map[string]any{"number": float64(3), "title": title}}
		},
		"pull_request": func(title string) map[string]any {
			return map[string]any{"action": "opened", "repository": repository,
				"pull_request": map[string]any{"number": float64(7), "title": title}}
		},
		"pull_request_review": func(title string) map[string]any {
			return map[string]any{"action": "submitted", "repository": repository, "review": review,
				"pull_request": map[string]any{"number": float64(7), "title": title}}
		},
		"pull_request_review_comment": func(title string) map[string]any {
			return map[string]any{"action": "created", "repository": repository, "comment": comment,
				"pull_request": map[string]any{"number": float64(7), "title": title}}
		},
	}
	longestAllowed := strings.Repeat("t", 256)
	for event, body := range bodies {
		for _, tc := range []struct{ name, title, want string }{
			{"a title past the cap is cut", strings.Repeat("t", 3000), strings.Repeat("t", 2048) + "…"},
			{"GitHub's longest title is kept whole", longestAllowed, longestAllowed},
			{"a title's own whitespace is kept", "  Fix the  listener\t", "  Fix the  listener\t"},
		} {
			t.Run(event+"/"+tc.name, func(t *testing.T) {
				payload := decodePayload(t, GithubEnvelope(GithubEnvelopeInput{
					Event: event, Delivery: "delivery", EventID: "event", TraceID: "trace", Body: body(tc.title),
				}).Payload)
				if got := payload["title"]; got != tc.want {
					t.Fatalf("title has %d runes, want %d (%q...)", len([]rune(got)), len([]rune(tc.want)), first(got, 20))
				}
			})
		}
	}
}

func TestAGithubEnvelopeStaysUnderNATSMaxPayloadWhateverItsFieldsHold(t *testing.T) {
	t.Parallel()
	const natsDefaultMaxPayload = 1 << 20
	grow := strings.Repeat("<", 256<<10)
	var inflate func(value any) any
	inflate = func(value any) any {
		switch v := value.(type) {
		case string:
			return v + grow
		case map[string]any:
			for key, item := range v {
				v[key] = inflate(item)
			}
		case []any:
			for i, item := range v {
				v[i] = inflate(item)
			}
		}
		return value
	}
	for _, fixture := range []struct{ name, event string }{
		{"pull-request-opened", "pull_request"},
		{"pull-request-synchronize", "pull_request"},
		{"pull-request-closed-merged", "pull_request"},
		{"issue-comment-created", "issue_comment"},
		{"issue-comment-edited", "issue_comment"},
		{"issue-comment-pr-created", "issue_comment"},
		{"pull-request-review-submitted", "pull_request_review"},
		{"pull-request-review-comment-created", "pull_request_review_comment"},
		{"push", "push"},
		{"workflow-run-without-pr", "workflow_run"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", fixture.name+".json"))
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("decode fixture: %v", err)
			}
			items := GithubEnvelopes(GithubEnvelopeInput{
				Event: fixture.event, Delivery: "delivery", EventID: "event", TraceID: "trace",
				Body: inflate(body).(map[string]any),
			}, "@legion")
			if len(items) == 0 {
				t.Fatal("the grown fixture produced no envelope")
			}
			for _, item := range items {
				item.Topic = ""
				data, err := json.Marshal(item)
				if err != nil {
					t.Fatalf("encode envelope: %v", err)
				}
				if len(data) > natsDefaultMaxPayload/2 {
					t.Fatalf("the envelope is %d bytes without its topic, past half NATS's default max payload (%d)",
						len(data), natsDefaultMaxPayload/2)
				}
			}
		})
	}
}

func TestACheckRunIsCappedAtTheEnvelopeTextCap(t *testing.T) {
	t.Parallel()
	observe := func(t *testing.T, checkRun map[string]any) CIObservation {
		t.Helper()
		fields := map[string]any{
			"id": float64(7), "name": "build", "head_sha": strings.Repeat("a", 40), "status": "completed",
			"pull_requests": []any{map[string]any{"number": float64(3)}},
		}
		for key, value := range checkRun {
			fields[key] = value
		}
		observations := GithubCIObservations("check_run", map[string]any{
			"repository": map[string]any{"name": "widgets", "owner": map[string]any{"login": "acme"}},
			"check_run":  fields,
		}, "")

		if len(observations) != 1 {
			t.Fatalf("observations = %d, want 1", len(observations))
		}
		return observations[0]
	}
	name := func(t *testing.T, check string) string {
		t.Helper()
		return observe(t, map[string]any{"name": check}).CheckName
	}

	t.Run("a real name is kept whole", func(t *testing.T) {
		if got := name(t, "envoy-go / test (ubuntu-latest)"); got != "envoy-go / test (ubuntu-latest)" {
			t.Fatalf("check name = %q, want it whole", got)
		}
	})
	t.Run("a name past the cap is cut and stays its own", func(t *testing.T) {
		shared := strings.Repeat("c", 3000)
		first, second := name(t, shared+" / lint"), name(t, shared+" / test")
		if first == second {
			t.Fatalf("two names sharing their first %d runes capped to one: %.60q", maxEnvelopeTextRunes, first)
		}
		if again := name(t, shared+" / lint"); again != first {
			t.Fatalf("one name capped two ways: %.60q and %.60q", first, again)
		}
		for _, got := range []string{first, second} {
			if !strings.HasPrefix(got, strings.Repeat("c", 2048)+"…") {
				t.Fatalf("capped name %.60q does not keep the name's first 2,048 runes and an ellipsis", got)
			}
			if runes := len([]rune(got)); runes > 2048+32 {
				t.Fatalf("capped name has %d runes, want at most %d", runes, 2048+32)
			}
		}
	})
	t.Run("every other copied text is capped", func(t *testing.T) {
		long := strings.Repeat("u", 600_000)
		got := observe(t, map[string]any{"html_url": long, "status": long, "conclusion": long, "completed_at": long})
		for field, value := range map[string]string{"URL": got.URL, "Status": got.Status, "Conclusion": got.Conclusion, "ObservedAt": got.ObservedAt} {
			if value != strings.Repeat("u", 2048)+"…" {
				t.Fatalf("%s has %d runes, want the first 2,048 and an ellipsis", field, len([]rune(value)))
			}
		}
	})
}
