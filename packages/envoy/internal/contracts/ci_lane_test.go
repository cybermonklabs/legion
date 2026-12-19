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

// recordedWorkflowJob is GitHub's documented workflow_job example of action
// (scripts/fixtures/github/recorded/SOURCES.md) as the file holds it, and the same body decoded as
// the webhook route decodes it.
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

// A recorded workflow_job makes one valid envelope on its repository's CI-lane subject, keyed on
// its delivery, whose payload is the body as GitHub sent it, every byte of it, its indentation
// included: a reader that decodes the envelope and then its payload reads every field GitHub sent.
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

// The subject makes the owner and the repository one token each, as the GitHub lane does, so a
// dotted repository name stays inside its own token and the stream's one subject captures it.
func TestTheCISubjectKeepsEachNameOneToken(t *testing.T) {
	t.Parallel()
	if got, want := GithubCISubject("acme", "site.io", GithubWorkflowJob), "notifications.ci.acme.site_io.workflow_job"; got != want {
		t.Errorf("subject = %q, want %q", got, want)
	}
}

// A marker stands for a delivery whose envelope is past the hub's max payload: on the delivery's
// own subject and key, its payload names the event, the action, the delivery, the repository, the
// job, its run's attempt and its head commit, how many bytes the body held and why it is left out,
// and holds no byte of the body.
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
		"body_omitted": "past the hub's max payload of 1048576 bytes",
		"body_bytes":   float64(len(raw)),
		"event":        "workflow_job",
		"action":       "completed",
		"delivery":     ciTestDelivery,
		"repository":   "scrubbed-login-2/Hello-World",
		"object_id":    "1000001",
		"run_attempt":  "1",
		"head_sha":     "3484a3fb816e0859fd6e1cea078d76385ff50625",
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

// recordedWorkflowRun is a workflow_run delivery of action as GitHub sends it, and the same body
// decoded: GitHub's documented example of requested or completed as the file holds it, and for
// in_progress the requested example with its action and its run's status in_progress, as GitHub
// documents no in_progress example.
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

// A workflow_run of each action makes one valid envelope on its repository's workflow_run subject,
// keyed on its delivery, whose payload is the body as GitHub sent it, every byte of it, and whose
// summary names the action, the repository, the run's name, its id, its attempt, its event and its
// status with its conclusion. A name past 90 runes is cut there, and the summary itself at the 160
// runes every summary is held to (OneLineSummary), so one long name cannot fill it.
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

// A run's marker names the run and leaves its body out: its payload names the event workflow_run,
// the run as the object, the run's attempt as the body gives it and the run's head commit, on the
// run's own workflow_run subject and key, and its summary begins with the event's name.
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
		"body_omitted": "past the hub's max payload of 1048576 bytes",
		"body_bytes":   float64(len(raw)),
		"event":        "workflow_run",
		"action":       "completed",
		"delivery":     ciTestDelivery,
		"repository":   "scrubbed-login-1/octo-repo",
		"object_id":    "1000006",
		"run_attempt":  "3",
		"head_sha":     "3484a3fb816e0859fd6e1cea078d76385ff50625",
	}
	if !maps.Equal(marker, want) {
		t.Errorf("marker = %v, want %v", marker, want)
	}
	if !strings.HasPrefix(item.PayloadSummary, "workflow_run completed scrubbed-login-1/octo-repo: body left out") {
		t.Errorf("summary = %q, want it to begin with the event, the action and the repository and say the body is left out", item.PayloadSummary)
	}
}

// IsCILaneEvent takes the three events the CI lane carries and no other.
func TestTheCILaneCarriesWorkflowJobWorkflowRunAndCheckRunAlone(t *testing.T) {
	t.Parallel()
	for event, want := range map[string]bool{"workflow_job": true, "workflow_run": true, "check_run": true, "check_suite": false, "status": false, "repair": false, "": false} {
		if got := IsCILaneEvent(event); got != want {
			t.Errorf("IsCILaneEvent(%q) = %t, want %t", event, got, want)
		}
	}
}

// recordedCheckRun is GitHub's documented check_run example of action as the file holds it, and
// the same body decoded as the webhook route decodes it.
func recordedCheckRun(t *testing.T, action string) ([]byte, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded", "check_run-"+action+".json"))
	if err != nil {
		t.Fatalf("read the recorded check_run %s: %v", action, err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the recorded check_run %s: %v", action, err)
	}
	return raw, body
}

// A check_run of each action GitHub documents makes one valid envelope on its repository's
// check_run subject, keyed on its delivery, whose payload is the body as GitHub sent it, every byte
// of it, and whose summary names the action, the repository, the check run's name, its id and its
// status with its conclusion. A name past 90 runes is cut there, and the summary at its 160 runes.
func TestTheCheckRunEnvelopeCarriesTheBodyByteForByte(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		action, name, topic, summary string
	}{
		{"created", "", "notifications.ci.scrubbed-login-2.Hello-World.check_run",
			"check_run created scrubbed-login-2/Hello-World: Octocoders-linter check run 1000001 queued"},
		{"completed", "", "notifications.ci.scrubbed-login-2.Hello-World.check_run",
			"check_run completed scrubbed-login-2/Hello-World: Octocoders-linter check run 1000001 completed/success"},
		{"rerequested", "", "notifications.ci.scrubbed-login-1.hello-world.check_run",
			"check_run rerequested scrubbed-login-1/hello-world: randscape check run 1000001 completed/neutral"},
		{"completed", strings.Repeat("x", 100), "notifications.ci.scrubbed-login-2.Hello-World.check_run",
			string([]rune("check_run completed scrubbed-login-2/Hello-World: " + strings.Repeat("x", 90) + "… check run 1000001 completed/success")[:159]) + "…"},
	} {
		t.Run(row.action+"/"+strconv.Itoa(len(row.name))+"-rune name", func(t *testing.T) {
			t.Parallel()
			raw, body := recordedCheckRun(t, row.action)
			if row.name != "" {
				body["check_run"].(map[string]any)["name"] = row.name
			}
			item := GithubCIEnvelope(GithubEnvelopeInput{Event: GithubCheckRun, Delivery: ciTestDelivery, Body: body, EventID: "e", TraceID: "t"}, raw)
			if err := item.Validate(); err != nil {
				t.Fatalf("the envelope is not valid: %v", err)
			}
			if item.Topic != row.topic {
				t.Errorf("topic = %q, want %q", item.Topic, row.topic)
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

// A check run's marker names the check run and leaves its body out: its payload names the event
// check_run, the check run's id as the object and its head commit, and no attempt, which a check
// run's body does not carry, on the check run's own subject and key.
func TestACheckRunMarkerNamesTheCheckRunAndLeavesTheBodyOut(t *testing.T) {
	t.Parallel()
	raw, body := recordedCheckRun(t, "completed")
	input := GithubEnvelopeInput{Event: GithubCheckRun, Delivery: ciTestDelivery, Body: body, EventID: "e", TraceID: "t"}
	item := GithubCIMarkerEnvelope(input, len(raw), "past the hub's max payload of 1048576 bytes")
	if err := item.Validate(); err != nil {
		t.Fatalf("the marker is not valid: %v", err)
	}
	if whole := GithubCIEnvelope(input, raw); item.Topic != whole.Topic || item.DedupeKey != whole.DedupeKey || !strings.HasSuffix(item.Topic, ".check_run") {
		t.Errorf("marker topic %q and dedupe_key %q: want the check run envelope's own, on its check_run subject", item.Topic, item.DedupeKey)
	}
	var marker map[string]any
	if err := json.Unmarshal([]byte(item.Payload), &marker); err != nil {
		t.Fatalf("the marker's payload is no JSON object: %v", err)
	}
	want := map[string]any{
		"body_omitted": "past the hub's max payload of 1048576 bytes",
		"body_bytes":   float64(len(raw)),
		"event":        "check_run",
		"action":       "completed",
		"delivery":     ciTestDelivery,
		"repository":   "scrubbed-login-2/Hello-World",
		"object_id":    "1000001",
		"run_attempt":  "",
		"head_sha":     "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
	}
	if !maps.Equal(marker, want) {
		t.Errorf("marker = %v, want %v", marker, want)
	}
	if strings.Contains(item.Payload, nestedString(body, "check_run", "html_url")) {
		t.Errorf("the marker's payload holds part of the body: %s", item.Payload)
	}
	if !strings.HasPrefix(item.PayloadSummary, "check_run completed scrubbed-login-2/Hello-World: body left out") {
		t.Errorf("summary = %q, want it to begin with the event, the action and the repository and say the body is left out", item.PayloadSummary)
	}
}
