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

// loadPlanDocument is the plan's statements that make document id under issue <project>-1: its
// project, its issue and its row.
func loadPlanDocument(project, id string) []any {
	return []any{
		map[string]string{"sql": `insert into projects (key, name, default_assignee) values ('` + project + `', 'Card', 'card-questions@example.test')`},
		map[string]string{"sql": `insert into issues (key, project_key, number, title, created_by, rank)
			values ('` + project + `-1', '` + project + `', 1, 'The pager', '{"kind":"user","id":"alice"}', 'U')`},
		map[string]string{"sql": `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('` + id + `', '` + project + `-1', '` + project + `', 'spec-md', 'spec.md', 'doc', false, '{"kind":"user","id":"alice"}')`},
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
	steps := append(loadPlanDocument("CARD", document),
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

// load-card-corpus runs each statement of the plan as one insert, update or delete inside the
// plan's transaction, and only its version steps write a version: a step of two commands, a step
// of another kind and a statement that writes a version table are refused with nothing of the plan
// written; a step that ends the transaction, and a commit whose answer is an error, exit 3, since
// the database may then hold part of the plan; and a statement that only names a version table in
// a string literal, as a production document's text may, loads.
func TestLoadCardCorpusRefusesAStatementThatIsNotOneCommandOfThePlansTransaction(t *testing.T) {
	// Not parallel: the command installs pmdoc's process-wide block schema from the store.
	pmdoctest.UseBlockSchema(t, decodeSchema(t, pmdoc.SchemaJSON()))
	ctx := context.Background()
	database := storetest.Open(t)
	databaseURL := database.Pool.Config().ConnString()
	// A plan step of DDL is refused, so the deferred constraint the commit-error row's insert breaks
	// at commit is the database's before the plan runs.
	if _, err := database.Pool.Exec(ctx, `create table load_deferred (x int unique deferrable initially deferred)`); err != nil {
		t.Fatalf("make the table whose constraint is checked at commit: %v", err)
	}
	text := "# Pager\n\nThe night watch hands the pager over.\n"
	version := func(id string, number int) any {
		return map[string]any{"version": map[string]any{"artifact_id": id, "number": number, "markdown": text,
			"created_at": "2026-12-19T10:00:00Z"}}
	}
	sql := func(statement string) any { return map[string]string{"sql": statement} }
	for _, row := range []struct {
		name, project, document string
		steps                   []any
		code                    int
		says                    string
		// kept is how many of the plan's projects, documents and versions the database holds after it.
		kept [3]int
	}{
		{
			name: "two commands in one step", project: "TWO", document: "1a3e5c7d-0b2f-4d6a-8c1e-3f5a7b9d1e20",
			steps: []any{sql(`insert into projects (key, name, default_assignee) values ('TWO', 'Two', 'a@example.test'); ` +
				`insert into projects (key, name, default_assignee) values ('TWOB', 'Two', 'a@example.test')`)},
			code: 1, says: "step 1, a statement: ERROR: cannot insert multiple commands into a prepared statement",
		},
		{
			name: "a commit step", project: "CMT", document: "2b4f6d8e-1c3a-4e7b-9d2f-4a6b8c0e2f31",
			steps: append(loadPlanDocument("CMT", "2b4f6d8e-1c3a-4e7b-9d2f-4a6b8c0e2f31"),
				version("2b4f6d8e-1c3a-4e7b-9d2f-4a6b8c0e2f31", 1), sql(`commit`), version("2b4f6d8e-1c3a-4e7b-9d2f-4a6b8c0e2f31", 2)),
			code: 3, says: "step 5, a statement: COMMIT ended the plan's transaction: the database may hold part or all of the plan",
			kept: [3]int{1, 1, 1},
		},
		{
			name: "a commit and chain step", project: "CHN", document: "8b0f2d4e-7c9a-4e3b-9d8f-0a2b4c6e8f97",
			steps: append(loadPlanDocument("CHN", "8b0f2d4e-7c9a-4e3b-9d8f-0a2b4c6e8f97"),
				version("8b0f2d4e-7c9a-4e3b-9d8f-0a2b4c6e8f97", 1), sql(`commit and chain`), version("8b0f2d4e-7c9a-4e3b-9d8f-0a2b4c6e8f97", 2)),
			code: 3, says: "step 5, a statement: COMMIT ended the plan's transaction: the database may hold part or all of the plan",
			kept: [3]int{1, 1, 1},
		},
		{
			name: "a rollback and chain step", project: "RCH", document: "1e3c5a7b-0f2d-4b6e-9a1c-3d5e7f9b1c20",
			steps: append(loadPlanDocument("RCH", "1e3c5a7b-0f2d-4b6e-9a1c-3d5e7f9b1c20"),
				version("1e3c5a7b-0f2d-4b6e-9a1c-3d5e7f9b1c20", 1), sql(`rollback and chain`), version("1e3c5a7b-0f2d-4b6e-9a1c-3d5e7f9b1c20", 2)),
			code: 3, says: "step 5, a statement: ROLLBACK ended the plan's transaction: the database may hold part or all of the plan",
		},
		{
			name: "a rollback step", project: "RBK", document: "9c1a3e5f-8d0b-4f4c-8e9a-1b3c5d7f9a08",
			steps: append(loadPlanDocument("RBK", "9c1a3e5f-8d0b-4f4c-8e9a-1b3c5d7f9a08"),
				version("9c1a3e5f-8d0b-4f4c-8e9a-1b3c5d7f9a08", 1), sql(`rollback`)),
			code: 3, says: "step 5, a statement: ROLLBACK ended the plan's transaction: the database may hold part or all of the plan",
		},
		{
			name: "a savepoint step", project: "SVP", document: "3c5a7e9f-2d4b-4f8c-8e3a-5b7c9d1f3a42",
			steps: append(loadPlanDocument("SVP", "3c5a7e9f-2d4b-4f8c-8e3a-5b7c9d1f3a42"),
				version("3c5a7e9f-2d4b-4f8c-8e3a-5b7c9d1f3a42", 1), sql(`savepoint after_the_document`)),
			code: 1, says: "step 5, a statement: SAVEPOINT is not an insert, an update or a delete; nothing of the plan is written",
		},
		{
			// The truncate takes the version's form row and resets the transaction's count of the
			// table, so the forged row the next step inserts would read as the version's own.
			name: "a truncate step", project: "TRN", document: "0d2b4f6a-9e1c-4a5d-8f0b-2c4d6e8a0b19",
			steps: append(loadPlanDocument("TRN", "0d2b4f6a-9e1c-4a5d-8f0b-2c4d6e8a0b19"),
				version("0d2b4f6a-9e1c-4a5d-8f0b-2c4d6e8a0b19", 1), sql(`truncate artifact_version_forms`),
				sql(`insert into artifact_version_forms (version_id, schema_version)
					select id, 99 from artifact_versions where artifact_id = '0d2b4f6a-9e1c-4a5d-8f0b-2c4d6e8a0b19'`)),
			code: 1, says: "step 5, a statement: TRUNCATE TABLE is not an insert, an update or a delete; nothing of the plan is written",
		},
		{
			name: "a statement that inserts a version", project: "VER", document: "4d6b8f0a-3e5c-4a9d-9f4b-6c8d0e2a4b53",
			steps: append(loadPlanDocument("VER", "4d6b8f0a-3e5c-4a9d-9f4b-6c8d0e2a4b53"),
				sql(`insert into artifact_versions (artifact_id, number, markdown) values ('4d6b8f0a-3e5c-4a9d-9f4b-6c8d0e2a4b53', 1, 'Whole, with no form row')`)),
			code: 1, says: "artifact_versions was written outside the plan's versions: the load's counts there are 1 inserted, 0 updated and 0 deleted, where its 0 versions insert 0 and nothing else",
		},
		{
			name: "a statement that updates a form row", project: "FRM", document: "5e7c9a1b-4f6d-4b0e-8a5c-7d9e1f3b5c64",
			steps: append(loadPlanDocument("FRM", "5e7c9a1b-4f6d-4b0e-8a5c-7d9e1f3b5c64"), version("5e7c9a1b-4f6d-4b0e-8a5c-7d9e1f3b5c64", 1),
				sql(`update artifact_version_forms set schema_version = schema_version + 1
					where version_id in (select id from artifact_versions where artifact_id = '5e7c9a1b-4f6d-4b0e-8a5c-7d9e1f3b5c64')`)),
			code: 1, says: "artifact_version_forms was written outside the plan's versions: the load's counts there are 1 inserted, 1 updated and 0 deleted, where its 1 versions insert 1 and nothing else",
		},
		{
			name: "a commit whose answer is an error", project: "DFR", document: "6f8d0b2c-5a7e-4c1f-9b6d-8e0f2a4c6d75",
			steps: append(loadPlanDocument("DFR", "6f8d0b2c-5a7e-4c1f-9b6d-8e0f2a4c6d75"),
				sql(`insert into load_deferred values (1), (1)`)),
			code: 3, says: "commit the load: ERROR: duplicate key value violates unique constraint",
		},
		{
			name: "a version table named only in a string literal", project: "LIT", document: "7a9e1c3d-6b8f-4d2a-8c7e-9f1a3b5d7e86",
			steps: append(loadPlanDocument("LIT", "7a9e1c3d-6b8f-4d2a-8c7e-9f1a3b5d7e86"),
				sql(`update issues set title = 'Where artifact_versions and artifact_version_forms keep each version' where key = 'LIT-1'`),
				version("7a9e1c3d-6b8f-4d2a-8c7e-9f1a3b5d7e86", 1)),
			code: 0, says: "load-card-corpus: statements=4 versions=1, in one transaction",
			kept: [3]int{1, 1, 1},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := loadCardCorpus(ctx, []string{writeLoadPlan(t, row.steps)}, databaseURL, &out, &errOut)
			said := out.String() + errOut.String()
			if code != row.code || !strings.Contains(said, row.says) {
				t.Fatalf("load-card-corpus exited %d, want %d saying %q:\n%s", code, row.code, row.says, said)
			}
			var kept [3]int
			if err := database.Pool.QueryRow(ctx, `
				select (select count(*) from projects where key = $1),
				       (select count(*) from artifacts where id = $2),
				       (select count(*) from artifact_versions where artifact_id = $2)`, row.project, row.document).Scan(&kept[0], &kept[1], &kept[2]); err != nil {
				t.Fatalf("read what the plan left: %v", err)
			}
			if kept != row.kept {
				t.Errorf("the plan left %v of its projects, documents and versions, want %v", kept, row.kept)
			}
		})
	}
}

func quotedOrNull(text *string) string {
	if text == nil {
		return "null"
	}
	return strconv.Quote(*text)
}
