package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// Every subcommand of envoy-dispatch that writes opens its store through openStore, so its
// connections declare this build's schema version and a refusal of the storage guard writes its
// line. On documents whose read floor is this build's version: restore-answered-asks and
// convert-decisions each write DRY-1's spec and decisions document, and backfill-files moves the
// bytes of a file version, none of them refused by the guard. convert-decisions run while pmdoc
// reads at version 19 (pmdoc.ManifestAsOfForTest), so that openStore declares 19, is refused by
// the guard, writes neither document and writes one dispatch-storage-guard-refused/v1 line naming
// this build: openStore passes store.WithGuardLog with the declaration.
//
// Negative controls: openMigrated's store opened with a bare store.Open fails the row at
// restore-answered-asks, refused by the guard; openStore without store.WithGuardLog fails it at
// convert-decisions at version 19, which then writes no line.
//
//nolint:paralleltest // each command installs pmdoc's process-wide block schema (openMigrated), the row installs one at version 19 itself, and it swaps the logger of the lines c-daemons-first reads (daemonsFirstLines) for one it reads.
func TestEachWritingSubcommandDeclaresTheSchemaVersion(t *testing.T) {
	ctx := context.Background()
	version := pmdoc.SchemaVersion()
	floored := func(t *testing.T, database *store.Store, documents ...string) {
		t.Helper()
		for _, document := range documents {
			if _, err := database.Pool.Exec(ctx, `insert into document_read_floors (artifact_id, read_version) values ($1, $2)`, document, version); err != nil {
				t.Fatalf("give document %s its read floor %d: %v", document, version, err)
			}
		}
	}
	updates := func(t *testing.T, database *store.Store, documents []string) int {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = any($1::uuid[])`, documents).Scan(&rows); err != nil {
			t.Fatalf("count the documents' stored updates: %v", err)
		}
		return rows
	}

	for _, command := range []string{"restore-answered-asks", "convert-decisions"} {
		database := storetest.Open(t)
		documents := seedDryRunIssue(t, database)
		floored(t, database, documents...)
		before := updates(t, database, documents)
		code, stdout, stderr := decisionsStepCommand(t, database)(command, "--project", "DRY")
		touched := command + ": issue=DRY-1 restored=1 moved=1 "
		if code != 0 || !strings.Contains(stdout, touched) {
			t.Fatalf("%s --project DRY over documents whose read floor is %d exited %d and printed %q (stderr %q); want exit 0 and a line starting %q",
				command, version, code, stdout, stderr, touched)
		}
		if after := updates(t, database, documents); after <= before {
			t.Errorf("%s --project DRY left DRY-1's documents at %d stored updates, from %d; want it to have written them", command, after, before)
		}
	}

	database := storetest.Open(t)
	const bucket = "example-files-bucket"
	fake := filestest.NewS3Server(t, bucket)
	seedBackfillFile(t, database)
	var file string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where slug = 'notes-bin'`).Scan(&file); err != nil {
		t.Fatalf("read the file's id: %v", err)
	}
	floored(t, database, file)
	if code, out := runBackfillFilesWithS3(database, fake, bucket); code != 0 || rowHoldsBytes(t, database, 1) {
		t.Fatalf("backfill-files over a file whose read floor is %d exited %d with the row holding its bytes %t, want exit 0 with the row cleared:\n%s",
			version, code, rowHoldsBytes(t, database, 1), out)
	}
	if _, stored, held := fake.Object(files.Key(files.SHA256([]byte("an uploaded file")))); !held || len(stored) == 0 {
		t.Errorf("the bucket holds no object of the file after backfill-files")
	}

	database = storetest.Open(t)
	documents := seedDryRunIssue(t, database)
	floored(t, database, documents...)
	before := updates(t, database, documents)
	manifest, err := pmdoc.ManifestAsOfForTest(19)
	if err != nil {
		t.Fatalf("build the block schema as of version 19: %v", err)
	}
	restore, err := pmdoc.UseManifestForTest(manifest)
	if err != nil {
		t.Fatalf("install the block schema as of version 19: %v", err)
	}
	t.Cleanup(restore)
	// openStore writes the guard's line to daemonsFirstLines, one JSON object a line as the
	// deployment's log takes it, so the row reads it there.
	written := &logtest.Buffer{}
	previous := daemonsFirstLines
	daemonsFirstLines = slog.New(slog.NewJSONHandler(written, nil))
	t.Cleanup(func() { daemonsFirstLines = previous })
	code, stdout, stderr := decisionsStepCommand(t, database)("convert-decisions", "--project", "DRY")
	if code == 0 {
		t.Errorf("convert-decisions --project DRY declaring 19 over documents whose read floor is %d exited 0 and printed %q (stderr %q); want a failure",
			version, stdout, stderr)
	}
	if after := updates(t, database, documents); after != before {
		t.Errorf("convert-decisions declaring 19 left DRY-1's documents at %d stored updates, from %d; want none written", after, before)
	}
	var lines []map[string]any
	for _, line := range logtest.JSONLines(t, written.String()) {
		if line["schema"] == store.GuardRefusedSchema {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("convert-decisions declaring 19 wrote %d %s lines, want one: %v", len(lines), store.GuardRefusedSchema, lines)
	}
	if table, _ := lines[0]["table"].(string); table == "" || lines[0]["revision"] != storeRevision() || lines[0]["at"] == nil {
		t.Errorf("convert-decisions declaring 19 wrote %v, want schema %s, a guarded table, revision %q and at", lines[0], store.GuardRefusedSchema, storeRevision())
	}
}
