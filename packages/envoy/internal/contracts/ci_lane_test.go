package contracts

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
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
			item := GithubWorkflowJobEnvelope(GithubEnvelopeInput{Event: GithubWorkflowJob, Delivery: ciTestDelivery, Body: body, EventID: "e", TraceID: "t"}, raw)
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
// job and its head commit, how many bytes the body held and why it is left out, and holds no byte
// of the body.
func TestTheMarkerNamesTheDeliveryAndLeavesTheBodyOut(t *testing.T) {
	t.Parallel()
	raw, body := recordedWorkflowJob(t, "completed")
	input := GithubEnvelopeInput{Event: GithubWorkflowJob, Delivery: ciTestDelivery, Body: body, EventID: "e", TraceID: "t"}
	item := GithubCIMarkerEnvelope(input, len(raw), "past the hub's max payload of 1048576 bytes")
	if err := item.Validate(); err != nil {
		t.Fatalf("the marker is not valid: %v", err)
	}
	whole := GithubWorkflowJobEnvelope(input, raw)
	if item.Topic != whole.Topic || item.SourceEventID != ciTestDelivery || item.DedupeKey != whole.DedupeKey || item.Source != "github" {
		t.Errorf("marker topic %q, source_event_id %q, dedupe_key %q, source %q: want the envelope's own", item.Topic, item.SourceEventID, item.DedupeKey, item.Source)
	}
	var marker GithubCIMarker
	if err := json.Unmarshal([]byte(item.Payload), &marker); err != nil {
		t.Fatalf("the marker's payload is no marker: %v", err)
	}
	owner, repo := githubRepo(body)
	want := GithubCIMarker{
		BodyOmitted: "past the hub's max payload of 1048576 bytes",
		BodyBytes:   len(raw),
		Event:       GithubWorkflowJob,
		Action:      "completed",
		Delivery:    ciTestDelivery,
		Repository:  owner + "/" + repo,
		ObjectID:    nestedNumberString(body, "workflow_job", "id"),
		HeadSHA:     nestedString(body, "workflow_job", "head_sha"),
	}
	if marker != want {
		t.Errorf("marker = %+v, want %+v", marker, want)
	}
	if want.ObjectID == "" || want.HeadSHA == "" {
		t.Fatalf("the recorded body names no job id or head commit: %+v", want)
	}
	if strings.Contains(item.Payload, nestedString(body, "workflow_job", "html_url")) {
		t.Errorf("the marker's payload holds part of the body: %s", item.Payload)
	}
	if !strings.Contains(item.PayloadSummary, "body left out") {
		t.Errorf("summary = %q, want it to say the body is left out", item.PayloadSummary)
	}
}
