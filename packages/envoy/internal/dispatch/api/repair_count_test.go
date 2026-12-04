package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// counterSampleLine is the sample line of the counter name, which carries no label, in registry's
// /metrics body, "" when the body holds none: a HELP or TYPE line alone is no sample.
func counterSampleLine(t *testing.T, registry *metrics.Registry, name string) string {
	t.Helper()
	for line := range strings.Lines(scrape(t, registry)) {
		if strings.HasPrefix(line, name+" ") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// envoy_dispatch_document_replacements_unguarded_total is the signal for bringing back the refusal
// of a replacement that names no token, so it counts only those: a replacement of a document this
// build reads, stored with no token, adds one to it and logs its line with kind=replacement. A
// repair of a document outside the Proof schema, which has no token to name, adds nothing there:
// it adds one to envoy_dispatch_document_repairs_total and logs a line of its own with
// kind=repair, naming the document. Both series write a sample line at 0 from the server's start,
// before any write. A replacement naming the live token, one naming a stale token (refused), an
// upload over newer content (refused), a replacement and a repair whose write rolls back, a
// document's creation and a role file's conversion add nothing to either, and the file counter
// reads as it did. The names and lines are written out here, not taken from the code under test.
func TestAnUnguardedReplacementIsCountedApartFromARepair(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	const (
		replacements    = "envoy_dispatch_document_replacements_unguarded_total"
		repairs         = "envoy_dispatch_document_repairs_total"
		replacementLine = "dispatch: an upload replaced a document naming no token for the version it replaces; taken unchecked until every client sends one (INFRA-4980)"
		repairLine      = "dispatch: an upload repaired a document outside the Proof schema; a repair names no token (INFRA-4980)"
	)
	registry := metrics.New()
	// settle: past the run, so no settlement of a document the test corrupts runs between the
	// corruption and the upload and fails its room, which would answer the upload 503.
	handler, database, deps := newTestServer(t, testServerOptions{files: filestest.NewMemory(), metrics: registry, settle: pastTheRun})
	logged := captureLog(t)
	fileSample := unguardedFileReplacementSample(t, registry)
	counted := func(after string, wantReplacements, wantRepairs int) {
		t.Helper()
		for _, counter := range []struct {
			name string
			want int
		}{{replacements, wantReplacements}, {repairs, wantRepairs}} {
			if sample, want := counterSampleLine(t, registry, counter.name), fmt.Sprintf("%s %d", counter.name, counter.want); sample != want {
				t.Errorf("after %s the sample line of %s reads %q, want %q", after, counter.name, sample, want)
			}
		}
		if sample := unguardedFileReplacementSample(t, registry); sample != fileSample {
			t.Errorf("after %s the file counter reads %q, want %q as before any write", after, sample, fileSample)
		}
		for _, kind := range []struct {
			message, attribute string
			want               int
		}{{replacementLine, "kind=replacement", wantReplacements}, {repairLine, "kind=repair", wantRepairs}} {
			var lines []string
			for line := range strings.Lines(logged.String()) {
				if strings.Contains(line, kind.message) {
					lines = append(lines, line)
				}
			}
			if len(lines) != kind.want {
				t.Errorf("after %s the log holds %d lines %q, want %d: %q", after, len(lines), kind.message, kind.want, lines)
			}
			for _, line := range lines {
				if !strings.Contains(line, kind.attribute) {
					t.Errorf("after %s the line %q lacks %s", after, line, kind.attribute)
				}
			}
		}
	}

	counted("the server's start", 0, 0)
	issue := createInteractionIssue(t, handler, "COUNT", "Replacements and repairs", roleDocumentSpec)
	counted("an issue's creation", 0, 0)
	// upload stores content under name on the issue, naming the token precondition holds (none
	// where it is nil), and requires the answer's status and, where code is not empty, its code.
	upload := func(what, name, content string, precondition map[string]string, status int, code string) {
		t.Helper()
		body := map[string]any{"name": name, "content": content}
		if precondition != nil {
			body["precondition"] = precondition
		}
		answer := postUpload(t, handler, issue.Key, body)
		if answer.Code != status {
			t.Fatalf("%s: status=%d body=%s; want %d", what, answer.Code, answer.Body.String(), status)
		}
		if got := decodeBody[struct {
			Code string `json:"code"`
		}](t, answer).Code; code != "" && got != code {
			t.Fatalf("%s: code %q, want %q: %s", what, got, code, answer.Body.String())
		}
	}
	notes := seedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	counted("a document's creation", 0, 0)

	stale := uploadBase(t, handler, notes)
	upload("a replacement naming no token", "notes.md", "# Notes\n\nreplaced\n", nil, http.StatusCreated, "")
	counted("a replacement naming no token", 1, 0)
	upload("a replacement naming the live token", "notes.md", "# Notes\n\nguarded\n", uploadBase(t, handler, notes), http.StatusCreated, "")
	counted("a replacement naming the live token", 1, 0)
	upload("a replacement naming a stale token", "notes.md", "# Notes\n\nstale\n", stale, http.StatusConflict, "PRECONDITION_FAILED")
	counted("a replacement naming a stale token", 1, 0)

	newer := seedUploadedDocument(t, handler, issue.Key, "newer.md", "before\n")
	if err := deps.Docs.(*docs.Service).InjectUnknownElementForTest(context.Background(), newer); err != nil {
		t.Fatalf("write an element this build does not know: %v", err)
	}
	upload("an upload over newer content", "newer.md", "replaced\n", nil, http.StatusConflict, "DOC_NEWER_CONTENT")
	counted("an upload over newer content", 1, 0)

	// The first stored tree outside the schema the document service lists, the one its reader
	// refuses.
	corrupt := docs.OutsideSchemaCorruptionsForTest[0].Corrupt
	rolled := seedUploadedDocument(t, handler, issue.Key, "rolled.md", "before\n")
	rolledRepair := seedUploadedDocument(t, handler, issue.Key, "rolled-repair.md", "before\n")
	corruptDocument(t, database, deps, rolledRepair, corrupt)
	seedExec(t, database, "a trigger that refuses the versions of rolled.md and rolled-repair.md", fmt.Sprintf(`
		create function dispatch_test_refuse_version() returns trigger language plpgsql as $$
		begin raise exception 'the version is refused, so its upload rolls back'; end $$;
		create trigger dispatch_test_refuse_version before insert on artifact_versions for each row
			when (new.artifact_id in ('%s', '%s')) execute function dispatch_test_refuse_version()`, rolled, rolledRepair))
	upload("a replacement whose write rolls back", "rolled.md", "replaced\n", nil, http.StatusInternalServerError, "")
	counted("a replacement whose write rolls back", 1, 0)
	upload("a repair whose write rolls back", "rolled-repair.md", "repaired\n", nil, http.StatusInternalServerError, "")
	counted("a repair whose write rolls back", 1, 0)

	repaired := seedUploadedDocument(t, handler, issue.Key, "repair.md", "before\n")
	corruptDocument(t, database, deps, repaired, corrupt)
	upload("a repair", "repair.md", "repaired\n", nil, http.StatusCreated, "")
	counted("a repair", 1, 1)
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, repairLine) && (!strings.Contains(line, "artifact="+repaired) || !strings.Contains(line, "document="+issue.Key+"/repair-md")) {
			t.Errorf("the repair's line %q does not name artifact %s and document %s/repair-md", line, repaired, issue.Key)
		}
	}

	seedRoleDocumentAsFile(t, database, issue.Key, "plan.md", "file", "text/plain; charset=utf-8", []byte("The plan.\n"))
	upload("the conversion of plan.md, stored as a file, into the plan", "plan.md",
		"# Plan\n\n"+planTaskServing("t1", "dispatch://"+issue.Key+"/spec#b-r1"), nil, http.StatusCreated, "")
	counted("a role file's conversion", 1, 1)
}
