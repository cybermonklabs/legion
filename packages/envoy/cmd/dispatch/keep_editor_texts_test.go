package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/editortexts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestABuildWithoutTheEditorsCodeKeepsNoTexts(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"keep-editor-texts"}, envGetter(nil), &stdout, &stderr); code != 1 ||
		stdout.Len() > 0 || !strings.Contains(stderr.String(), "does not hold the document editor's code") {
		t.Errorf("exit %d, %q and %q; want 1, no count and the reason", code, stdout.String(), stderr.String())
	}
}

//nolint:paralleltest // it installs pmdoc's process-wide block schema (the command's openMigrated).
func TestKeepEditorTextsKeepsTheLongTextsAndPrintsNoText(t *testing.T) {
	database := storetest.Open(t)
	url := database.Pool.Config().ConnString()
	long := strings.Repeat("quokka ", 1000) + "end.\n"
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('WID', 'Widgets', 'olga@example.com');
		insert into artifacts (id, project_key, slug, name, kind, created_by) values
			('00000000-0000-0000-0000-000000000001', 'WID', 'one', 'one.md', 'doc', '{"kind":"user","id":"olga@example.com"}'),
			('00000000-0000-0000-0000-000000000002', 'WID', 'two', 'two.md', 'doc', '{"kind":"user","id":"olga@example.com"}');
	`); err != nil {
		t.Fatalf("seed two documents: %v", err)
	}
	for _, id := range []string{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"} {
		if _, err := database.Pool.Exec(t.Context(), `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, $2)`, id, long); err != nil {
			t.Fatalf("seed a version: %v", err)
		}
	}
	editor := doctexttest.Renumbered(doctext.EditorWriter)
	for _, args := range [][]string{{"more"}, {"--limit", "-1"}, {"--rest", "0"}, {"--after", "one"}} {
		var stdout, stderr bytes.Buffer
		if code := keepTextsOf(t.Context(), editor, args, url, &stdout, &stderr); code != 2 || stdout.Len() > 0 {
			t.Errorf("%q: exit %d and %q, want 2 and no count", args, code, stdout.String())
		}
	}
	var stdout, stderr bytes.Buffer
	if code := keepTextsOf(t.Context(), editor, []string{"--after", "00000000-0000-0000-0000-000000000001"}, url, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, stdout.String(), stderr.String())
	}
	var filled editortexts.Filled
	if err := json.Unmarshal(stdout.Bytes(), &filled); err != nil {
		t.Fatalf("%q: %v", stdout.String(), err)
	}
	if want := (editortexts.Filled{Documents: 1, Long: 1, Texts: 1, Kept: 1, After: "00000000-0000-0000-0000-000000000002"}); filled != want || strings.Contains(stdout.String()+stderr.String(), "quokka") {
		t.Errorf("it prints %q and %q, want %+v and no text", stdout.String(), stderr.String(), want)
	}
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from document_editor_texts`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d documents have a row (%v), want the second one alone", rows, err)
	}
}
