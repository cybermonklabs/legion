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

func TestTheRepairCountReadsAcrossARestart(t *testing.T) {
	t.Parallel()
	const (
		refusedLogin = "bob"
		repairs      = "envoy_dispatch_document_repairs_total"
		refusalLine  = "dispatch: refused an upload that names no version of the document it replaces"
		repairLine   = "dispatch: an upload repaired a document outside the Proof schema; a repair names no token"
	)
	database := storetest.Open(t)
	databaseURL := database.Pool.Config().ConnString()
	options := dispatchOptions{SettleDelay: time.Hour}
	counted := func(process *dispatchProcess, after string, wantRepairs int) {
		t.Helper()
		answer := process.send(t, http.MethodGet, "/metrics", "", nil)
		if answer.status != http.StatusOK {
			t.Fatalf("GET /metrics after %s: %s", after, answer)
		}
		sample := ""
		for line := range strings.Lines(string(answer.body)) {
			if strings.HasPrefix(line, repairs+" ") {
				sample = strings.TrimSpace(line)
			}
		}
		if want := fmt.Sprintf("%s %d", repairs, wantRepairs); sample != want {
			t.Errorf("after %s the sample line of %s reads %q, want %q", after, repairs, sample, want)
		}
	}
	send := func(process *dispatchProcess, login, key, content string, status int) []byte {
		t.Helper()
		body, err := json.Marshal(map[string]string{"name": "notes.md", "content": content})
		if err != nil {
			t.Fatalf("encode the upload: %v", err)
		}
		answer := process.send(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", string(body), asUser(login))
		if answer.status != status {
			t.Fatalf("upload notes.md as %s: %s, want %d", login, answer, status)
		}
		return answer.body
	}
	upload := func(process *dispatchProcess, key, content string) string {
		t.Helper()
		var uploaded struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		answer := send(process, dispatchTestLogin, key, content, http.StatusCreated)
		if err := json.Unmarshal(answer, &uploaded); err != nil || uploaded.Artifact.ID == "" {
			t.Fatalf("upload notes.md: %s (%v), want the document's id", answer, err)
		}
		return uploaded.Artifact.ID
	}

	first := startDispatchProcessWith(t, databaseURL, options)
	first.waitHealthy(t)
	counted(first, "the first process's start", 0)
	key, _ := first.createIssue(t)
	notes := upload(first, key, "# Notes\n\nbefore\n")
	counted(first, "the document's creation", 0)
	if refused := send(first, refusedLogin, key, "# Notes\n\nreplaced\n", http.StatusBadRequest); !strings.Contains(string(refused), `"code":"PRECONDITION_REQUIRED"`) {
		t.Fatalf("a replacement naming no version answered %s, want the code PRECONDITION_REQUIRED", refused)
	}
	counted(first, "the refused replacement", 0)
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")

	second := startDispatchProcessWith(t, databaseURL, options)
	second.waitHealthy(t)
	counted(second, "the restart", 0)
	second.call(t, http.MethodPost, "/api/v1/artifacts/"+notes+"/_test/outside-schema", "", http.StatusNoContent)
	if repaired := upload(second, key, "repaired\n"); repaired != notes {
		t.Fatalf("the repair wrote artifact %s, want the document %s", repaired, notes)
	}
	counted(second, "a repair", 1)
	if text := second.call(t, http.MethodGet, "/api/v1/artifacts/"+notes+"/text", "", http.StatusOK); !strings.Contains(string(text), `"markdown":"repaired\n"`) {
		t.Errorf("the repaired document reads %s, want the markdown repaired", text)
	}
	second.awaitLinesQueuedSoFar(t)

	runs := []struct {
		name    string
		process *dispatchProcess
	}{{"first", first}, {"second", second}}
	for _, logged := range []struct {
		message string
		fields  []string
	}{
		{refusalLine, []string{"caller_kind", "user", "caller", refusedLogin}},
		{repairLine, []string{"kind", "repair"}},
	} {
		var lines []dispatchlog.Line
		for _, run := range runs {
			lines = append(lines, run.process.linesMatching(logLine(logged.message))...)
		}
		want := append([]string{"artifact", notes}, logged.fields...)
		if len(lines) != 1 || !logLine(logged.message, want...).holds(lines[0]) {
			t.Errorf("the two runs logged %q, want one line %q with %q", rawLines(lines), logged.message, want)
		}
	}
}
