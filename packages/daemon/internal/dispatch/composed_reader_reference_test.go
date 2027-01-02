package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

const (
	composedReaderArtifactID = "0c560bea-bd0d-4247-aeec-c1fc3c22a02d"
	composedReaderIssueKey   = "ACME-1"
	composedReaderChildRef   = "dispatch://ACME-2"
	composedReaderMarkdown   = ":::plan_task{#child steps=\"implementer\" issue=\"dispatch://ACME-2\"}\nBuild the parser.\n:::\n"
)

func composedReadersCapture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "composed-workflows", "readers", name))
	if err != nil {
		t.Fatalf("read the recorded reader capture %s: %v", name, err)
	}
	return body
}

func composedReaderStdout(t *testing.T, name string) string {
	t.Helper()
	var capture struct {
		Exit   int    `json:"exit"`
		Stdout string `json:"stdout"`
	}
	if err := json.Unmarshal(composedReadersCapture(t, name), &capture); err != nil {
		t.Fatalf("decode the recorded reader capture %s: %v", name, err)
	}
	if capture.Exit != 0 {
		t.Fatalf("the recorded reader capture %s exited %d, want a read that succeeded", name, capture.Exit)
	}
	return capture.Stdout
}

func servingComposedVersion(t *testing.T, status int, body []byte) *httptest.Server {
	t.Helper()
	version := "/api/v2/artifacts/" + composedReaderArtifactID + "/versions/1?include=blocks&task-identities=true"
	artifact := "/api/v2/artifacts/" + composedReaderArtifactID + "?"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		switch r.URL.Path + "?" + r.URL.RawQuery {
		case version:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write(body)
		case artifact:
			writeJSON(t, w, map[string]any{"id": composedReaderArtifactID, "issue_key": composedReaderIssueKey, "slug": "binding-md"})
		default:
			t.Fatalf("request = %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// TestThePlanReaderAndTheRecordedEarlierReadersKeepTheSameChildReference proves that the daemon's
// current plan reader, given the answer a current Dispatch gave for version 1 of binding.md, keeps
// the task's issue reference dispatch://ACME-2 whole and binds the task to it, and that it reads
// that one answer exactly as the earlier readers the repository records read it: the previous
// release's daemon client, and the previous release's dispatch command line, plain and with blocks.
func TestThePlanReaderAndTheRecordedEarlierReadersKeepTheSameChildReference(t *testing.T) {
	t.Parallel()
	var served struct {
		Body   json.RawMessage `json:"body"`
		Path   string          `json:"path"`
		Status int             `json:"status"`
	}
	if err := json.Unmarshal(composedReadersCapture(t, "readers-version-blocks.json"), &served); err != nil {
		t.Fatalf("decode the recorded version read: %v", err)
	}
	wantPath := "/api/v1/artifacts/" + composedReaderArtifactID + "/versions/1?blocks=true"
	if served.Status != http.StatusOK || served.Path != wantPath {
		t.Fatalf("the recorded version read is %d %s, want 200 of %s", served.Status, served.Path, wantPath)
	}
	var answer struct {
		Markdown string `json:"markdown"`
		Number   int    `json:"number"`
	}
	if err := json.Unmarshal(served.Body, &answer); err != nil {
		t.Fatalf("decode the recorded answer: %v", err)
	}
	if answer.Number != 1 || answer.Markdown != composedReaderMarkdown {
		t.Fatalf("the recorded answer holds version %d as %q, want version 1 holding %q", answer.Number, answer.Markdown, composedReaderMarkdown)
	}

	read, err := New(servingComposedVersion(t, http.StatusOK, served.Body).URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).
		PlanDocument(context.Background(), composedReaderArtifactID, 1)
	if err != nil {
		t.Fatalf("read version 1 of binding.md with the current plan reader: %v", err)
	}
	want := DocumentVersion{
		ArtifactID: composedReaderArtifactID,
		IssueKey:   composedReaderIssueKey,
		Version:    1,
		Blocks: []DocumentBlock{{
			ID:         "child",
			Type:       "plan_task",
			Attributes: map[string]string{"issue": composedReaderChildRef, "steps": "implementer"},
			Text:       "Build the parser.",
		}},
	}
	if !reflect.DeepEqual(read, want) {
		t.Fatalf("the current plan reader read %+v, want the child task bound to %s: %+v", read, composedReaderChildRef, want)
	}

	blocks := make([]plan.Block, len(read.Blocks))
	for i, block := range read.Blocks {
		blocks[i] = plan.Block(block)
	}
	bound, err := plan.FromBlocks(composedReaderArtifactID, DocumentRef(read.IssueKey, false, "binding-md"), read.Version, blocks)
	if err != nil {
		t.Fatalf("read the plan from the blocks the current reader decoded: %v", err)
	}
	if len(bound.Tasks) != 1 || bound.Tasks[0].ID != "child" || bound.Tasks[0].IssueRef != composedReaderChildRef {
		t.Fatalf("the plan the current reader delivers holds %+v, want task child bound to %s", bound.Tasks, composedReaderChildRef)
	}

	var earlier struct {
		Read DocumentVersion `json:"read"`
	}
	if err := json.Unmarshal(composedReadersCapture(t, "readers-previous-daemon-client-current-server.json"), &earlier); err != nil {
		t.Fatalf("decode the recorded earlier daemon client read: %v", err)
	}
	if !reflect.DeepEqual(earlier.Read, want) {
		t.Fatalf("the recorded earlier daemon client read %+v, want the child task bound to %s: %+v", earlier.Read, composedReaderChildRef, want)
	}
	if !reflect.DeepEqual(read, earlier.Read) {
		t.Fatalf("the current plan reader read the same answer apart from the earlier daemon client: current %+v, earlier %+v", read, earlier.Read)
	}

	plainCLI := composedReaderStdout(t, "readers-previous-cli-current-server.json")
	if !strings.HasPrefix(plainCLI, composedReaderMarkdown) {
		t.Fatalf("the recorded earlier command-line read is %q, want it to open with %q", plainCLI, composedReaderMarkdown)
	}
	blocksCLI := composedReaderStdout(t, "readers-previous-cli-blocks-current-server.json")
	if !strings.Contains(blocksCLI, "\nchild plan_task (") || !strings.Contains(blocksCLI, "\nDocument version: 1") {
		t.Fatalf("the recorded earlier command-line block read is %q, want the child plan_task of version 1", blocksCLI)
	}
	currentCLI := composedReaderStdout(t, "readers-cli.json")
	if !strings.Contains(currentCLI, "\n  issue: "+composedReaderChildRef) {
		t.Fatalf("the recorded current command-line block read is %q, want it to name the issue %s", currentCLI, composedReaderChildRef)
	}
}

// TestAnEarlierBuildsRefusalOfTheNewerIssueReachesThePlanReader proves that where an earlier
// Dispatch build cannot read the issue attribute of the version it is asked for, the daemon's plan
// reader answers that build's own 409 DOC_NEWER_CONTENT, and delivers no document and no reference
// in its place.
func TestAnEarlierBuildsRefusalOfTheNewerIssueReachesThePlanReader(t *testing.T) {
	t.Parallel()
	body := versionBlocksFixture(t, "older-build-issue-newer-content.json")
	var refused struct{ Code, Error string }
	if err := json.Unmarshal(body, &refused); err != nil {
		t.Fatalf("decode the earlier build's refusal: %v", err)
	}
	const names = `typed block "plan_task" does not declare attribute "issue"`
	if refused.Code != "DOC_NEWER_CONTENT" || !strings.Contains(refused.Error, names) {
		t.Fatalf("the earlier build's recorded refusal is %s %q, want DOC_NEWER_CONTENT naming %s", refused.Code, refused.Error, names)
	}

	read, err := New(servingComposedVersion(t, http.StatusConflict, body).URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).
		PlanDocument(context.Background(), composedReaderArtifactID, 1)
	var refusal *Error
	if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != "DOC_NEWER_CONTENT" || refusal.Message != refused.Error {
		t.Fatalf("the plan reader answered %v, want the earlier build's 409 DOC_NEWER_CONTENT with its message %q", err, refused.Error)
	}
	if !reflect.DeepEqual(read, DocumentVersion{}) {
		t.Fatalf("the refused read delivered %+v, want no document and no reference", read)
	}
}
