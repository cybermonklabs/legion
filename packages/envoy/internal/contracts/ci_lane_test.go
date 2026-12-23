package contracts

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func recordedWorkflowJob(t *testing.T, action string) ([]byte, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded", "workflow_job-"+action+".json"))
	if err != nil {
		t.Fatalf("read the recorded workflow_job %s: %v", action, err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the recorded workflow_job %s: %v", action, err)
	}
	return raw, body
}

const ciTestDelivery = "72d3162e-cc78-11e3-81ab-4c9367dc0958"

func TestTheWorkflowJobEnvelopeCarriesTheBodyByteForByte(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"queued", "waiting", "in_progress", "completed"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			raw, body := recordedWorkflowJob(t, action)
			item := GithubCIEnvelope(GithubEnvelopeInput{Event: GithubWorkflowJob, Delivery: ciTestDelivery, Body: body, EventID: "e", TraceID: "t"}, raw)
			if err := item.Validate(); err != nil {
				t.Fatalf("the envelope is not valid: %v", err)
			}
			owner, repo := githubRepo(body)
			if want := "notifications.ci." + owner + "." + repo + ".workflow_job"; item.Topic != want {
				t.Errorf("topic = %q, want %q", item.Topic, want)
			}
			if item.Source != "github" || item.SourceEventID != ciTestDelivery || item.DedupeKey != "github."+ciTestDelivery {
				t.Errorf("source %q, source_event_id %q, dedupe_key %q: want github, the delivery and github.<delivery>", item.Source, item.SourceEventID, item.DedupeKey)
			}
			if !strings.HasPrefix(item.PayloadSummary, "workflow_job "+action+" "+owner+"/"+repo+": ") {
				t.Errorf("summary = %q, want it to name the action and the repository", item.PayloadSummary)
			}
			encoded, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			var read Envelope
			if err := json.Unmarshal(encoded, &read); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal([]byte(read.Payload), raw) {
				t.Errorf("the decoded payload differs from the body GitHub sent")
			}
		})
	}
}

func TestTheCISubjectKeepsEachNameOneToken(t *testing.T) {
	t.Parallel()
	if got, want := GithubCISubject("acme", "site.io", GithubWorkflowJob), "notifications.ci.acme.site_io.workflow_job"; got != want {
		t.Errorf("subject = %q, want %q", got, want)
	}
}

func TestTheMarkerNamesTheDeliveryAndLeavesTheBodyOut(t *testing.T) {
	t.Parallel()
	raw, body := recordedWorkflowJob(t, "completed")
	input := GithubEnvelopeInput{Event: GithubWorkflowJob, Delivery: ciTestDelivery, Body: body, EventID: "e", TraceID: "t"}
	item := GithubCIMarkerEnvelope(input, len(raw), "past the hub's max payload of 1048576 bytes")
	if err := item.Validate(); err != nil {
		t.Fatalf("the marker is not valid: %v", err)
	}
	whole := GithubCIEnvelope(input, raw)
	if item.Topic != whole.Topic || item.SourceEventID != ciTestDelivery || item.DedupeKey != whole.DedupeKey || item.Source != "github" {
		t.Errorf("marker topic %q, source_event_id %q, dedupe_key %q, source %q: want the envelope's own", item.Topic, item.SourceEventID, item.DedupeKey, item.Source)
	}
	var marker map[string]any
	if err := json.Unmarshal([]byte(item.Payload), &marker); err != nil {
		t.Fatalf("the marker's payload is no JSON object: %v", err)
	}
	want := map[string]any{
		"body_omitted":       "past the hub's max payload of 1048576 bytes",
		"body_bytes":         float64(len(raw)),
		"event":              "workflow_job",
		"action":             "completed",
		"delivery":           ciTestDelivery,
		"repository":         "scrubbed-login-2/Hello-World",
		"repository_id":      "1000005",
		"repository_node_id": "SCRUBBED_NODE_ID_2",
		"object_id":          "1000001",
		"run_attempt":        "1",
		"head_sha":           "3484a3fb816e0859fd6e1cea078d76385ff50625",
	}
	if !maps.Equal(marker, want) {
		t.Errorf("marker = %v, want %v", marker, want)
	}
	if strings.Contains(item.Payload, nestedString(body, "workflow_job", "html_url")) {
		t.Errorf("the marker's payload holds part of the body: %s", item.Payload)
	}
	if !strings.Contains(item.PayloadSummary, "body left out") {
		t.Errorf("summary = %q, want it to say the body is left out", item.PayloadSummary)
	}
}

func recordedWorkflowRun(t *testing.T, action string) ([]byte, map[string]any) {
	t.Helper()
	name := action
	if action == "in_progress" {
		name = "requested"
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded", "workflow_run-"+name+".json"))
	if err != nil {
		t.Fatalf("read the recorded workflow_run %s: %v", name, err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the recorded workflow_run %s: %v", name, err)
	}
	if action == "in_progress" {
		body["action"] = action
		body["workflow_run"].(map[string]any)["status"] = action
		if raw, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
	}
	return raw, body
}

func TestTheWorkflowRunEnvelopeCarriesTheBodyByteForByte(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		action, name, summary string
	}{
		{"requested", "", "workflow_run requested scrubbed-login-1/octo-repo:  run 1000006 attempt 1 repository_dispatch queued"},
		{"in_progress", "", "workflow_run in_progress scrubbed-login-1/octo-repo:  run 1000006 attempt 1 repository_dispatch in_progress"},
		{"completed", "", "workflow_run completed scrubbed-login-1/octo-repo:  run 1000006 attempt 1 repository_dispatch completed/success"},
		{"completed", strings.Repeat("ø", 100), string([]rune("workflow_run completed scrubbed-login-1/octo-repo: " + strings.Repeat("ø", 90) + "… run 1000006 attempt 1 repository_dispatch completed/success")[:159]) + "…"},
	} {
		t.Run(row.action+"/"+strconv.Itoa(len([]rune(row.name)))+"-rune name", func(t *testing.T) {
			t.Parallel()
			raw, body := recordedWorkflowRun(t, row.action)
			if row.name != "" {
				body["workflow_run"].(map[string]any)["name"] = row.name
			}
			item := GithubCIEnvelope(GithubEnvelopeInput{Event: GithubWorkflowRun, Delivery: ciTestDelivery, Body: body, EventID: "e", TraceID: "t"}, raw)
			if err := item.Validate(); err != nil {
				t.Fatalf("the envelope is not valid: %v", err)
			}
			if want := "notifications.ci.scrubbed-login-1.octo-repo.workflow_run"; item.Topic != want {
				t.Errorf("topic = %q, want %q", item.Topic, want)
			}
			if item.Source != "github" || item.SourceEventID != ciTestDelivery || item.DedupeKey != "github."+ciTestDelivery {
				t.Errorf("source %q, source_event_id %q, dedupe_key %q: want github, the delivery and github.<delivery>", item.Source, item.SourceEventID, item.DedupeKey)
			}
			if item.PayloadSummary != row.summary {
				t.Errorf("summary = %q, want %q", item.PayloadSummary, row.summary)
			}
			if item.Payload != string(raw) {
				t.Errorf("the payload differs from the body GitHub sent")
			}
		})
	}
}

func TestARunMarkerNamesTheRunAndLeavesTheBodyOut(t *testing.T) {
	t.Parallel()
	raw, body := recordedWorkflowRun(t, "completed")
	body["workflow_run"].(map[string]any)["run_attempt"] = float64(3)
	input := GithubEnvelopeInput{Event: GithubWorkflowRun, Delivery: ciTestDelivery, Body: body, EventID: "e", TraceID: "t"}
	item := GithubCIMarkerEnvelope(input, len(raw), "past the hub's max payload of 1048576 bytes")
	if err := item.Validate(); err != nil {
		t.Fatalf("the marker is not valid: %v", err)
	}
	if whole := GithubCIEnvelope(input, raw); item.Topic != whole.Topic || item.DedupeKey != whole.DedupeKey || !strings.HasSuffix(item.Topic, ".workflow_run") {
		t.Errorf("marker topic %q and dedupe_key %q: want the run envelope's own, on its workflow_run subject", item.Topic, item.DedupeKey)
	}
	var marker map[string]any
	if err := json.Unmarshal([]byte(item.Payload), &marker); err != nil {
		t.Fatalf("the marker's payload is no JSON object: %v", err)
	}
	want := map[string]any{
		"body_omitted":       "past the hub's max payload of 1048576 bytes",
		"body_bytes":         float64(len(raw)),
		"event":              "workflow_run",
		"action":             "completed",
		"delivery":           ciTestDelivery,
		"repository":         "scrubbed-login-1/octo-repo",
		"repository_id":      "1000002",
		"repository_node_id": "SCRUBBED_NODE_ID_3",
		"object_id":          "1000006",
		"run_attempt":        "3",
		"head_sha":           "3484a3fb816e0859fd6e1cea078d76385ff50625",
	}
	if !maps.Equal(marker, want) {
		t.Errorf("marker = %v, want %v", marker, want)
	}
	if summary := item.PayloadSummary; !strings.HasPrefix(summary, "workflow_run completed scrubbed-login-1/octo-repo: ") ||
		!strings.Contains(summary, " run 1000006 attempt 3 ") || !strings.Contains(summary, "; body left out, ") {
		t.Errorf("summary = %q, want it to begin with the event, the action and the repository, name the run and its attempt, and say the body is left out", summary)
	}
}

func TestTheCILaneCarriesWorkflowJobAndWorkflowRunAlone(t *testing.T) {
	t.Parallel()
	for event, want := range map[string]bool{"workflow_job": true, "workflow_run": true, "check_run": false, "check_suite": false, "status": false, "": false} {
		if got := IsCILaneEvent(event); got != want {
			t.Errorf("IsCILaneEvent(%q) = %t, want %t", event, got, want)
		}
	}
}
