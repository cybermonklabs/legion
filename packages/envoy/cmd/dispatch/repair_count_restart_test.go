package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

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
	second.awaitLinesQueuedSoFar(t)

	runs := []struct {
		name    string
		process *dispatchProcess
	}{{"first", first}, {"second", second}}
	for _, kind := range []struct {
		message, name string
	}{{replacementLine, "replacement"}, {repairLine, "repair"}} {
		var lines []dispatchlog.Line
		for _, run := range runs {
			lines = append(lines, run.process.linesMatching(logLine(kind.message))...)
		}
		if len(lines) != 1 || !logLine(kind.message, "kind", kind.name, "artifact", notes, "document", key+"/notes-md").holds(lines[0]) {
			t.Errorf("the two runs logged %q, want one line naming kind=%s, artifact=%s and document=%s/notes-md", rawLines(lines), kind.name, notes, key)
		}
	}
}
