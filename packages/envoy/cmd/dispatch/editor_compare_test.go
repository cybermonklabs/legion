package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestABuildWithoutTheEditorsCodeComparesNothing(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"compare-editor-code"}, envGetter(nil), &stdout, &stderr); code != 1 ||
		stdout.Len() > 0 || !strings.Contains(stderr.String(), "does not hold the document editor's code") {
		t.Errorf("exit %d, %q and %q; want 1, no report and the reason", code, stdout.String(), stderr.String())
	}
}

func TestAFlagThatItRefusesPrintsNoPassword(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--nothing"}, {"--seed", "7", "--after", "documents:9223372036854775808"}, {"--help"}, {"words"}} {
		var stdout, stderr bytes.Buffer
		code := compareCopies(t.Context(), doctexttest.Renumbered(doctext.EditorWriter), args, "postgres://zebra:quokka@localhost/zoo", &stdout, &stderr)
		if said := stdout.String() + stderr.String(); code != 2 || said == "" || strings.Contains(said, "quokka") {
			t.Errorf("%q: exit %d and %q, want 2, a reason and no password", args, code, said)
		}
	}
}

func TestTheCommandComparesADatabaseThroughALoginThatOnlyReads(t *testing.T) {
	t.Parallel()
	database := storetest.OpenWithReadRole(t)
	seedDocumentToRead(t, database)
	login := repackReaderURL(t, database, map[string]string{"default_transaction_read_only": "on"})
	allow := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	allow("grant dispatch_reader to " + login.User.Username())
	allow("alter role " + login.User.Username() + " connection limit 1")
	var stdout, stderr bytes.Buffer
	editor := doctexttest.Renumbered(doctext.EditorWriter)
	asked := []string{"--database-url", login.String(), "--limit", "1", "--seed", "7"}
	if code := compareCopies(t.Context(), editor, asked, "", &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "hold the role") || strings.Contains(stdout.String(), "documents") {
		t.Errorf("a login that row policies hold: exit %d, %q and %q; want 1, the reason and no count", code, stderr.String(), stdout.String())
	}
	allow("alter role " + login.User.Username() + " bypassrls")
	stdout.Reset()
	stderr.Reset()
	code := compareCopies(t.Context(), editor, asked, "", &stdout, &stderr)
	parts := map[string]map[string]any{}
	for lines := json.NewDecoder(&stdout); lines.More(); {
		var line struct {
			Part  string `json:"part"`
			Found any    `json:"found"`
		}
		if err := lines.Decode(&line); err != nil {
			t.Fatal(err)
		}
		if found, ok := line.Found.(map[string]any); ok {
			parts[line.Part] = found
		}
	}
	if code != 1 || stderr.Len() > 0 || parts["result"]["passed"] != false {
		t.Errorf("a database with no comment: exit %d, %q and the result %v; want 1 and a report that did not pass", code, stderr.String(), parts["result"])
	}
	if parts["asked"]["seed"] != 7.0 || parts["documents"]["texts"] != 1.0 || parts["documents"]["written"] != 1.0 {
		t.Errorf("the report: %v, want the seed 7 and one document that both copies wrote", parts)
	}
	stdout.Reset()
	stopped, stop := context.WithCancel(t.Context())
	stop()
	if code := compareCopies(stopped, editor, nil, login.String(), &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "did not read everything") {
		t.Errorf("a stopped run: exit %d and %q, want 1 and that it did not read everything", code, stderr.String())
	}
	stderr.Reset()
	if code := compareCopies(t.Context(), editor, []string{"--after", "documents:7"}, login.String(), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "--seed") {
		t.Errorf("a position without the seed that it is of: exit %d and %q, want 2 and that the seed is missing", code, stderr.String())
	}
}
