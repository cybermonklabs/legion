package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestTheServersLinesHoldNoSlugOfADocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	server := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{SettleDelay: time.Hour})
	server.waitHealthy(t)
	key, _ := server.createIssue(t)
	write := func(path string, body map[string]any) (id string) {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the body of POST %s: %v", path, err)
		}
		var written struct {
			ID       string `json:"id"`
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		answer := server.call(t, http.MethodPost, path, string(encoded), http.StatusCreated)
		if err := json.Unmarshal(answer, &written); err != nil {
			t.Fatalf("POST %s answered %s: %v", path, answer, err)
		}
		return written.ID + written.Artifact.ID
	}
	upload := func(markdown string) string {
		t.Helper()
		artifacts := "/api/v1/issues/" + key + "/artifacts"
		body := map[string]any{"name": "quillwort-plan.md", "content": markdown}
		if base := server.uploadBase(t, artifacts, "quillwort-plan.md"); base != nil {
			body["precondition"] = base
		}
		return write(artifacts, body)
	}
	const kept = ":::requirement{#cut}\nIt holds.\n:::\n\n:::decision{#unread}\nWe keep one.\n:::\n"
	document := upload(":::requirement{#gone}\nIt goes.\n:::\n\n" + kept)

	stored := key + "/quillwort-plan-md#"
	state := func(tuple ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('block', $1, $2, $3, $4, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true)
		`, tuple...); err != nil {
			t.Fatalf("state %v: %v", tuple, err)
		}
	}
	state(stored+"gone", "constrained_by", "constraint", "5d1c1f1e-7c55-4c31-9d1c-0c1a2b3c4d5e")
	upload(kept)
	state(stored+"unread", "uncertainty", "value", "none of the three")
	server.call(t, http.MethodGet, "/api/v1/issues/"+key+"/decisions", "", http.StatusOK)

	server.call(t, http.MethodPost, "/api/v1/artifacts/"+document+"/_test/block-cut",
		`{"block_id":"cut","excerpt":"- [x] <!-- -->","text_gone":true}`, http.StatusOK)
	comment := write("/api/v1/issues/"+key+"/comments", map[string]any{"body": "See dispatch://" + key + "/artifact/quillwort-plan-md#b-cut"})
	read := asUser(dispatchTestLogin)
	read.Set("Dispatch-Trees", "1")
	from := url.Values{"from": {"dispatch://" + key + "/comment/" + comment}}
	if answer := server.send(t, http.MethodGet, "/api/v1/references?"+from.Encode(), "", read); answer.status != http.StatusOK {
		t.Fatalf("the references of the comment answered %s", answer)
	}
	server.awaitLinesQueuedSoFar(t)

	shown := key + "/{slug}#"
	var ofTheIssue []string
	for _, line := range server.serverLines() {
		if strings.Contains(line.Raw, "quillwort") {
			t.Errorf("a line holds the document's slug: %s", line.Raw)
		}
		if strings.Contains(line.Raw, shown) {
			ofTheIssue = append(ofTheIssue, line.Raw)
		}
	}
	for _, want := range []lineWant{
		logLine("dispatch: a block the version no longer holds takes its pointers with it", "block", shown+"gone"),
		logLine("dispatch: a decision whose stored value does not parse is left out of the read", "node", shown+"unread"),
		logLine("dispatch: a graph excerpt's cut holds the task form's empty comment", "node", shown+"cut"),
		logLine("dispatch: a graph excerpt keeps the task form's empty comment with no whole text to decide it", "node", shown+"cut"),
	} {
		if len(server.linesMatching(want)) == 0 {
			t.Errorf("the server logged no line of %s. Its lines on the issue:\n%s", want, strings.Join(ofTheIssue, "\n"))
		}
	}
}

//nolint:paralleltest // it replaces the process's default logger (setDefaultLogger).
func TestTheDefaultLoggerAndTheCIReconcilersWriteNoSlugOfADocument(t *testing.T) {
	logtest.Keep(t)
	var logged logtest.Buffer
	setDefaultLogger(&logged)
	slog.Warn("read ACME-1/quillwort", "error", "read dispatch://ACME-1/artifact/quillwort: timeout")
	ciReconcileLogger().Warn("read ACME-1/quillwort", slog.String("error", "read dispatch://ACME-1/artifact/quillwort: timeout"))
	const start = `"severity":"WARNING","message":"read ACME-1/{slug}"`
	if got := strings.Count(logged.String(), start); got != 2 || strings.Contains(logged.String(), "quillwort") {
		t.Errorf("%d lines hold %s, want 2 and no slug:\n%s", got, start, logged.String())
	}
}
