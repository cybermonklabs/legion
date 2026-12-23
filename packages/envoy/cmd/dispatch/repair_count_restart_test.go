package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// Production reads the count of unguarded replacements, and the count of repairs apart from it,
// across a restart: as the counters a scrape of /metrics reads, and as the log lines
// each count writes. So each counter's sample line is on /metrics from the process's start, at 0,
// and a process started again on the same database reads 0 again: a reader of the increase over a
// window that holds the restart counts the second process's first repair, which a series that
// appeared only at its first increment would lose. The first process counts one replacement of a
// readable document that names no token; the second, once the test hook has put that document
// outside the Proof schema, counts its repair, which names no token by design, as a repair and not
// as a replacement. The log lines of the two runs hold one line of each kind, each naming the
// document. Each process settles past the run (SettleDelay), so no settlement fails the room the
// hook corrupted before the repair's upload reaches it. The names and lines are written out here,
// not taken from the code under test.
func TestTheReplacementAndRepairCountsReadAcrossARestart(t *testing.T) {
	t.Parallel()
	const (
		replacements    = "envoy_dispatch_document_replacements_unguarded_total"
		repairs         = "envoy_dispatch_document_repairs_total"
		replacementLine = "dispatch: an upload replaced a document naming no token for the version it replaces; taken unchecked until every client sends one (INFRA-4980)"
		repairLine      = "dispatch: an upload repaired a document outside the Proof schema; a repair names no token (INFRA-4980)"
	)
	database := storetest.Open(t)
	databaseURL := database.Pool.Config().ConnString()
	options := dispatchOptions{SettleDelay: time.Hour}
	// counted requires the sample lines of the two counters on the process's /metrics to read
	// wantReplacements and wantRepairs.
	counted := func(process *dispatchProcess, after string, wantReplacements, wantRepairs int) {
		t.Helper()
		answer := process.send(t, http.MethodGet, "/metrics", "", nil)
		if answer.status != http.StatusOK {
			t.Fatalf("GET /metrics after %s: %s", after, answer)
		}
		for _, counter := range []struct {
			name string
			want int
		}{{replacements, wantReplacements}, {repairs, wantRepairs}} {
			sample := ""
			for line := range strings.Lines(string(answer.body)) {
				if strings.HasPrefix(line, counter.name+" ") {
					sample = strings.TrimSpace(line)
				}
			}
			if want := fmt.Sprintf("%s %d", counter.name, counter.want); sample != want {
				t.Errorf("after %s the sample line of %s reads %q, want %q", after, counter.name, sample, want)
			}
		}
	}
	// upload stores content under notes.md on the issue, naming no token, and answers the
	// document's id.
	upload := func(process *dispatchProcess, key, content string) string {
		t.Helper()
		body, err := json.Marshal(map[string]string{"name": "notes.md", "content": content})
		if err != nil {
			t.Fatalf("encode the upload: %v", err)
		}
		var uploaded struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		answer := process.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", string(body), http.StatusCreated)
		if err := json.Unmarshal(answer, &uploaded); err != nil || uploaded.Artifact.ID == "" {
			t.Fatalf("upload notes.md: %s (%v), want the document's id", answer, err)
		}
		return uploaded.Artifact.ID
	}

	first := startDispatchProcessWith(t, databaseURL, options)
	first.waitHealthy(t)
	counted(first, "the first process's start", 0, 0)
	key, _ := first.createIssue(t)
	notes := upload(first, key, "# Notes\n\nbefore\n")
	counted(first, "the document's creation", 0, 0)
	if replaced := upload(first, key, "# Notes\n\nreplaced\n"); replaced != notes {
		t.Fatalf("the replacement wrote artifact %s, want the document %s", replaced, notes)
	}
	counted(first, "a replacement naming no token", 1, 0)
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")

	second := startDispatchProcessWith(t, databaseURL, options)
	second.waitHealthy(t)
	counted(second, "the restart", 0, 0)
	second.call(t, http.MethodPost, "/api/v1/artifacts/"+notes+"/_test/outside-schema", "", http.StatusNoContent)
	if repaired := upload(second, key, "repaired\n"); repaired != notes {
		t.Fatalf("the repair wrote artifact %s, want the document %s", repaired, notes)
	}
	counted(second, "a repair", 0, 1)
	if text := second.call(t, http.MethodGet, "/api/v1/artifacts/"+notes+"/text", "", http.StatusOK); !strings.Contains(string(text), `"markdown":"repaired\n"`) {
		t.Errorf("the repaired document reads %s, want the markdown repaired", text)
	}

	runs := []struct {
		name    string
		process *dispatchProcess
	}{{"first", first}, {"second", second}}
	for _, kind := range []struct {
		message, name string
	}{{replacementLine, "replacement"}, {repairLine, "repair"}} {
		var lines []logtest.Line
		for _, run := range runs {
			lines = append(lines, run.process.logLines(logLine(kind.message))...)
		}
		if len(lines) != 1 || !logLine(kind.message, "kind", kind.name, "artifact", notes, "document", key+"/notes-md").holds(lines[0]) {
			t.Errorf("the two runs logged %q, want one line naming kind=%s, artifact=%s and document=%s/notes-md", rawLines(lines), kind.name, notes, key)
		}
	}
}
