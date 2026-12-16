package contracts

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// recordedWorkflowJobs are the four recorded workflow_job examples
// (scripts/fixtures/github/recorded/SOURCES.md), one for each action GitHub sends.
var recordedWorkflowJobs = []string{"queued", "waiting", "in_progress", "completed"}

// recordedWorkflowJob is the recorded workflow_job example of action, compacted as GitHub sends a
// body (the recorded files are indented), and the same body decoded as the webhook route decodes it.
func recordedWorkflowJob(t *testing.T, action string) ([]byte, map[string]any) {
	t.Helper()
	indented, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded", "workflow_job-"+action+".json"))
	if err != nil {
		t.Fatalf("read the recorded workflow_job %s: %v", action, err)
	}
	var raw bytes.Buffer
	if err := json.Compact(&raw, indented); err != nil {
		t.Fatalf("compact the recorded workflow_job %s: %v", action, err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(raw.Bytes(), &body); err != nil {
		t.Fatalf("decode the recorded workflow_job %s: %v", action, err)
	}
	return raw.Bytes(), body
}

// Each recorded workflow_job makes one valid envelope on its repository's CI-lane subject, keyed
// on its delivery, whose payload is the body byte for byte: a reader that decodes the envelope and
// then its payload reads every field GitHub sent. The repository is the one the body names, as
// every GitHub envelope resolves it (githubRepo): the scrubbed fixtures disagree between
// full_name and owner.login, so naming either field here would test the resolver's choice, which
// its own tests pin, rather than the envelope.
func TestTheWorkflowJobEnvelopeCarriesTheBodyWhole(t *testing.T) {
	t.Parallel()
	for _, action := range recordedWorkflowJobs {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			raw, body := recordedWorkflowJob(t, action)
			item := GithubWorkflowJobEnvelope(GithubEnvelopeInput{Event: GithubWorkflowJob, Delivery: "72d3162e-cc78-11e3-81ab-4c9367dc0958", Body: body, EventID: "e", TraceID: "t"}, raw)
			if err := item.Validate(); err != nil {
				t.Fatalf("the envelope is not valid: %v", err)
			}
			owner, repo := githubRepo(body)
			if owner == "unknown" || repo == "unknown" {
				t.Fatalf("the recorded body names no repository: %v", body["repository"])
			}
			if want := "notifications.ci." + owner + "." + repo + ".workflow_job"; item.Topic != want {
				t.Errorf("topic = %q, want %q", item.Topic, want)
			}
			if item.Source != "github" || item.SourceEventID != "72d3162e-cc78-11e3-81ab-4c9367dc0958" || item.DedupeKey != "github.72d3162e-cc78-11e3-81ab-4c9367dc0958" {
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
			if read.Payload != string(raw) {
				t.Errorf("the decoded payload differs from the body GitHub sent")
			}
		})
	}
}

// The subject makes the owner and the repository one token each, as the GitHub lane does, so a
// dotted repository name stays inside its own token, and the stream's one subject captures it.
func TestTheCISubjectKeepsEachNameOneToken(t *testing.T) {
	t.Parallel()
	if got, want := GithubCISubject("acme", "site.io", GithubWorkflowJob), "notifications.ci.acme.site_io.workflow_job"; got != want {
		t.Errorf("subject = %q, want %q", got, want)
	}
}
