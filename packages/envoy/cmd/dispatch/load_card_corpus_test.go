package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// writeLoadPlan writes steps as the plan load-card-corpus reads, one JSON object a line.
func writeLoadPlan(t *testing.T, steps []any) string {
	t.Helper()
	var plan bytes.Buffer
	encoder := json.NewEncoder(&plan)
	for _, step := range steps {
		if err := encoder.Encode(step); err != nil {
			t.Fatalf("encode a plan step: %v", err)
		}
	}
	path := filepath.Join(t.TempDir(), "load-plan.jsonl")
	if err := os.WriteFile(path, plan.Bytes(), 0o600); err != nil {
		t.Fatalf("write the plan: %v", err)
	}
	return path
}

// loadPlanDocument is the plan's statements that make document id under issue CARD-1: its
// project, its issue and its row.
func loadPlanDocument(id string) []any {
	return []any{
		map[string]string{"sql": `insert into projects (key, name, default_assignee) values ('CARD', 'Card', 'card-questions@example.test')`},
		map[string]string{"sql": `insert into issues (key, project_key, number, title, created_by, rank)
			values ('CARD-1', 'CARD', 1, 'The pager', '{"kind":"user","id":"alice"}', 'U')`},
		map[string]string{"sql": `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('` + id + `', 'CARD-1', 'CARD', 'spec-md', 'spec.md', 'doc', false, '{"kind":"user","id":"alice"}')`},
	}
}

// load-card-corpus writes each version a plan names through the accessor (versions.Insert), at
// the plan's number and time, with the schema version its own text needs (pmdoc.DocumentSince of
// the tree it parses to), as the server's own writers record it; and it runs the whole plan in one
// transaction, so a step that fails leaves nothing of the plan behind.
func TestLoadCardCorpusWritesEachVersionThroughTheAccessorInOneTransaction(t *testing.T) {
	// Not parallel: the command installs pmdoc's process-wide block schema from the store.
	pmdoctest.UseBlockSchema(t, decodeSchema(t, pmdoc.SchemaJSON()))
	ctx := context.Background()
	database := storetest.Open(t)
	databaseURL := database.Pool.Config().ConnString()

	const document = "5b0c1a3e-8d4f-4c41-9a51-2f6d3c7e9a10"
	plain := "# Pager\n\nThe night watch hands the pager over.\n"
	required := "# Pager\n\n:::requirement{#r1}\nThe pager is handed over at 06:00.\n:::\n"
	first := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	second := first.Add(90 * time.Minute)
	steps := append(loadPlanDocument(document),
		map[string]any{"version": map[string]any{"artifact_id": document, "number": 3, "markdown": plain, "created_at": first.Format(time.RFC3339Nano)}},
		map[string]any{"version": map[string]any{"artifact_id": document, "number": 7, "markdown": required, "created_at": second.Format(time.RFC3339Nano)}},
	)
	var out, errOut bytes.Buffer
	if code := loadCardCorpus(ctx, []string{writeLoadPlan(t, steps)}, databaseURL, &out, &errOut); code != 0 {
		t.Fatalf("load-card-corpus exited %d, want 0:\n%s%s", code, out.String(), errOut.String())
	}

	want := map[int]int{}
	for number, text := range map[int]string{3: plain, 7: required} {
		tree, err := pmdoc.ParseRendering(text)
		if err != nil {
			t.Fatalf("parse version %d's text: %v", number, err)
		}
		want[number] = pmdoc.DocumentSince(tree)
	}
	if want[3] == want[7] {
		t.Fatalf("both versions' texts need schema version %d, so the check below cannot tell a version's own schema version from another's", want[3])
	}
	rows, err := database.Pool.Query(ctx, `
		select v.number, v.created_at, artifact_version_text(v.artifact_id, v.number), f.schema_version
		  from artifact_versions v
		  left join artifact_version_forms f on f.version_id = v.id
		 where v.artifact_id = $1
		 order by v.number`, document)
	if err != nil {
		t.Fatalf("read the loaded versions: %v", err)
	}
	defer rows.Close()
	type loaded struct {
		number        int
		createdAt     time.Time
		text          *string
		schemaVersion *int
	}
	var got []loaded
	for rows.Next() {
		var row loaded
		if err := rows.Scan(&row.number, &row.createdAt, &row.text, &row.schemaVersion); err != nil {
			t.Fatalf("scan a loaded version: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the loaded versions: %v", err)
	}
	expected := []struct {
		number    int
		createdAt time.Time
		text      string
	}{{3, first, plain}, {7, second, required}}
	if len(got) != len(expected) {
		t.Fatalf("the document holds %d versions, want %d", len(got), len(expected))
	}
	for index, row := range got {
		w := expected[index]
		if row.number != w.number || !row.createdAt.Equal(w.createdAt) {
			t.Errorf("version %d was written at %s, want version %d at %s", row.number, row.createdAt, w.number, w.createdAt)
		}
		if row.text == nil || *row.text != w.text {
			t.Errorf("version %d reads back through artifact_version_text as %s, want %q", row.number, quotedOrNull(row.text), w.text)
		}
		if row.schemaVersion == nil || *row.schemaVersion != want[w.number] {
			shown := "none"
			if row.schemaVersion != nil {
				shown = strconv.Itoa(*row.schemaVersion)
			}
			t.Errorf("version %d's form row records schema version %s, want %d, what its own text needs", row.number, shown, want[w.number])
		}
	}

	const failed = "8c3e2f1a-6b7d-4e59-a0c4-1d2e3f4a5b6c"
	broken := []any{
		map[string]string{"sql": `insert into projects (key, name, default_assignee) values ('GONE', 'Gone', 'card-questions@example.test')`},
		map[string]string{"sql": `insert into artifacts (id, project_key, slug, name, kind, is_primary, created_by)
			values ('` + failed + `', 'GONE', 'notes-md', 'notes.md', 'doc', false, '{"kind":"user","id":"alice"}')`},
		map[string]any{"version": map[string]any{"artifact_id": failed, "number": 1, "markdown": plain, "created_at": first.Format(time.RFC3339Nano)}},
		map[string]string{"sql": `insert into no_such_table values (1)`},
	}
	out.Reset()
	errOut.Reset()
	if code := loadCardCorpus(ctx, []string{writeLoadPlan(t, broken)}, databaseURL, &out, &errOut); code != 1 ||
		!strings.Contains(errOut.String(), "step 4, a statement") {
		t.Fatalf("a plan whose fourth and last step fails exited %d, want 1 naming step 4, after its version was written:\n%s%s", code, out.String(), errOut.String())
	}
	var projects, documents, versions int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from projects where key = 'GONE'),
		       (select count(*) from artifacts where id = $1),
		       (select count(*) from artifact_versions where artifact_id = $1)`, failed).Scan(&projects, &documents, &versions); err != nil {
		t.Fatalf("read what the failed plan left: %v", err)
	}
	if projects != 0 || documents != 0 || versions != 0 {
		t.Errorf("a plan whose last step failed left %d projects, %d documents and %d versions of its own, want none", projects, documents, versions)
	}
}

func quotedOrNull(text *string) string {
	if text == nil {
		return "null"
	}
	return strconv.Quote(*text)
}
