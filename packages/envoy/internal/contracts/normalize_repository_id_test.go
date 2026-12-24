package contracts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func recordedGitHubBody(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded", name+".json"))
	if err != nil {
		t.Fatalf("read the recorded %s: %v", name, err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the recorded %s: %v", name, err)
	}
	return body
}

func TestEveryPublishedGitHubDeliveryCarriesItsRepositorysIDs(t *testing.T) {
	t.Parallel()
	const exampleNode = "MDEwOlJlcG9zaXRvcnkxMjk2MjY5"
	recorded := func(name string) func(*testing.T) map[string]any {
		return func(t *testing.T) map[string]any { t.Helper(); return recordedGitHubBody(t, name) }
	}
	fixture := func(name string) func(*testing.T) map[string]any {
		return func(t *testing.T) map[string]any { t.Helper(); return githubFixture(t, name) }
	}
	cases := []struct {
		name, event string
		body        func(*testing.T) map[string]any
		id, node    string
		envelopes   int
	}{
		{"pull_request opened", "pull_request", recorded("pull_request-opened"), "1000005", "SCRUBBED_NODE_ID_4", 1},
		{"pull_request synchronize", "pull_request", recorded("pull_request-synchronize"), "1000005", "SCRUBBED_NODE_ID_4", 1},
		{"pull_request closed", "pull_request", recorded("pull_request-closed"), "1000005", "SCRUBBED_NODE_ID_4", 1},
		{"pull_request_review submitted", "pull_request_review", recorded("pull_request_review-submitted"), "1000006", "SCRUBBED_NODE_ID_5", 1},
		{"pull_request_review_comment created", "pull_request_review_comment", recorded("pull_request_review_comment-created"), "1000007", "SCRUBBED_NODE_ID_5", 1},
		{"issue_comment on a pull request", "issue_comment", func(t *testing.T) map[string]any {
			t.Helper()
			body := githubFixture(t, "issue-comment-pr-created")
			mapValue(body["comment"])["body"] = "@legion please review the pull request."
			return body
		}, "1296269", exampleNode, 3},
		{"issue_comment on an issue", "issue_comment", recorded("issue_comment-created"), "1000006", "SCRUBBED_NODE_ID_6", 1},
		{"merge_group checks_requested", "merge_group", recorded("merge_group-checks_requested"), "1000001", "SCRUBBED_NODE_ID_1", 1},
		{"check_run of a finished Actions job", "check_run", fixture("check-run-actions-job-without-pr"), "1296269", exampleNode, 1},
		{"workflow_run completed on the default branch", "workflow_run", recorded("workflow_run-completed"), "1000002", "SCRUBBED_NODE_ID_3", 2},
		{"workflow_run completed", "workflow_run", fixture("workflow-run-completed"), "1146927990", "R_kgDORFy7dg", 1},
		{"issues opened", "issues", recorded("issues-opened"), "1000005", "SCRUBBED_NODE_ID_5", 1},
		{"push", "push", recorded("push"), "1000001", "SCRUBBED_NODE_ID_1", 1},
		{"repository renamed", "repository", func(t *testing.T) map[string]any {
			t.Helper()
			return readGitHubEvent(t, "repository.renamed.provider-example.json")
		}, "186853261", "MDEwOlJlcG9zaXRvcnkxODY4NTMyNjE=", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := tc.body(t)
			published := GithubEnvelopes(GithubEnvelopeInput{Event: tc.event, Delivery: "row-76", EventID: "row-76", Body: body}, "@legion")
			if len(published) != tc.envelopes {
				t.Fatalf("the listener published %d envelopes of the %s body, want %d", len(published), tc.event, tc.envelopes)
			}
			for _, envelope := range published {
				payload := decodePayload(t, envelope.Payload)
				if payload["repository_id"] != tc.id || payload["repository_node_id"] != tc.node {
					t.Errorf("the payload on %s carries repository_id %q and repository_node_id %q, want %q and %q: %s",
						envelope.Topic, payload["repository_id"], payload["repository_node_id"], tc.id, tc.node, envelope.Payload)
				}
			}

			repository := mapValue(body["repository"])
			delete(repository, "id")
			delete(repository, "node_id")
			want := tc.envelopes
			if tc.event == GitHubAuthorityKindRepository {
				want = 0
			}
			control := GithubEnvelopes(GithubEnvelopeInput{Event: tc.event, Delivery: "row-76", EventID: "row-76", Body: body}, "@legion")
			if len(control) != want {
				t.Fatalf("control: the listener published %d envelopes of the %s body without the repository's ids, want %d", len(control), tc.event, want)
			}
			for _, envelope := range control {
				payload := decodePayload(t, envelope.Payload)
				for _, key := range []string{"repository_id", "repository_node_id"} {
					if value, ok := payload[key]; ok {
						t.Errorf("control: the payload on %s of a body without the repository's ids carries %s %q", envelope.Topic, key, value)
					}
				}
			}
		})
	}
}

func TestEveryCIMarkerCarriesItsRepositorysIDs(t *testing.T) {
	t.Parallel()
	recorded := func(name string) func(*testing.T) map[string]any {
		return func(t *testing.T) map[string]any { t.Helper(); return recordedGitHubBody(t, name) }
	}
	for _, tc := range []struct {
		name, event string
		body        func(*testing.T) map[string]any
		id, node    string
	}{
		{"check_run rerequested", "check_run", recorded("check_run-rerequested"), "1000005", "SCRUBBED_NODE_ID_3"},
		{"check_run completed", "check_run", recorded("check_run-completed"), "1000004", "SCRUBBED_NODE_ID_5"},
		{"check_suite requested", "check_suite", recorded("check_suite-requested"), "1000004", "SCRUBBED_NODE_ID_4"},
		{"check_suite completed", "check_suite", recorded("check_suite-completed"), "1000003", "SCRUBBED_NODE_ID_4"},
		{"merge_group checks_requested", "merge_group", recorded("merge_group-checks_requested"), "1000001", "SCRUBBED_NODE_ID_1"},
		{"pull_request enqueued", "pull_request", func(t *testing.T) map[string]any {
			t.Helper()
			body := recordedGitHubBody(t, "pull_request-opened")
			body["action"] = "enqueued"
			return body
		}, "1000005", "SCRUBBED_NODE_ID_4"},
		{"workflow_job completed", GithubWorkflowJob, recorded("workflow_job-completed"), "1000005", "SCRUBBED_NODE_ID_2"},
		{"workflow_run completed", GithubWorkflowRun, recorded("workflow_run-completed"), "1000002", "SCRUBBED_NODE_ID_3"},
		{"status", "status", func(t *testing.T) map[string]any { t.Helper(); return githubFixture(t, "status-example") }, "1000002", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := tc.body(t)
			markers := func() []Envelope {
				input := GithubEnvelopeInput{Event: tc.event, Delivery: "row-76", EventID: "row-76", TraceID: "row-76", Body: body}
				copied, ok := GithubCICopy(input, nil)
				if !ok {
					t.Fatalf("GitHub's lane carries no copy of the %s body", tc.event)
				}
				markers := []Envelope{GithubCICopyMarker(copied, input, 2<<20, "too large to publish whole")}
				if IsCILaneEvent(tc.event) {
					markers = append(markers, GithubCIMarkerEnvelope(input, 2<<20, "too large to publish whole"))
				}
				return markers
			}
			for _, marker := range markers() {
				var fields map[string]any
				if err := json.Unmarshal([]byte(marker.Payload), &fields); err != nil || fields["body_omitted"] == nil {
					t.Fatalf("the payload on %s is no marker (%v): %s", marker.Topic, err, marker.Payload)
				}
				for key, want := range map[string]string{"repository_id": tc.id, "repository_node_id": tc.node} {
					if value, ok := fields[key]; (want == "" && ok) || (want != "" && value != want) {
						t.Errorf("the marker on %s carries %s %v, want %q: %s", marker.Topic, key, value, want, marker.Payload)
					}
				}
			}

			repository := mapValue(body["repository"])
			delete(repository, "id")
			delete(repository, "node_id")
			for _, marker := range markers() {
				var fields map[string]any
				if err := json.Unmarshal([]byte(marker.Payload), &fields); err != nil {
					t.Fatalf("control: the payload on %s is no JSON object: %v", marker.Topic, err)
				}
				for _, key := range []string{"repository_id", "repository_node_id"} {
					if value, ok := fields[key]; ok {
						t.Errorf("control: the marker on %s of a body without the repository's ids carries %s %v", marker.Topic, key, value)
					}
				}
			}
		})
	}
}
