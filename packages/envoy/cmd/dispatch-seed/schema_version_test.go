package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheSeedRecordsTheSchemaVersionOfEachVersion holds the seed's version rows to the record
// every writer of a document version keeps (INFRA-7476, plan S3 and decision D3): each records
// the schema version that reads its text, pmdoc.DocumentSince of its markdown read back
// (pmdoc.ParseRendering), and never the manifest's own version. The seed writes its versions by
// COPY (writeDocument), through no server writer, so no test of those writers holds its rows: a
// data set whose versions recorded nothing, or another number, is not one the server writes.
//
// The test reads the record by SQL and adds the column where the database lacks it, which
// changes nothing on this release's schema; on a schema with no such column the seed names its
// own columns and leaves the record null, and the test fails there.
func TestTheSeedRecordsTheSchemaVersionOfEachVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx,
		`alter table artifact_versions add column if not exists schema_version integer`); err != nil {
		t.Fatalf("add the schema_version column the database lacks: %v", err)
	}
	seedAtOnce(t, testScale, database)

	rows, err := database.Pool.Query(ctx, `
		select artifact_id::text, number, markdown, schema_version from artifact_versions
		 where markdown is not null order by artifact_id, number`)
	if err != nil {
		t.Fatalf("read the seeded document versions: %v", err)
	}
	defer rows.Close()
	var read, wrong int
	for rows.Next() {
		var artifactID, markdown string
		var number int
		var recorded *int
		if err := rows.Scan(&artifactID, &number, &markdown, &recorded); err != nil {
			t.Fatalf("read a seeded document version: %v", err)
		}
		read++
		tree, err := pmdoc.ParseRendering(markdown)
		if err != nil {
			t.Fatalf("read version %d of %s back: %v", number, artifactID, err)
		}
		want := pmdoc.DocumentSince(tree)
		if want < 1 || want >= pmdoc.SchemaVersion() {
			t.Fatalf("version %d of %s reads as schema version %d, want one from 1 to below this build's manifest (%d), which tells its record from the manifest's own version",
				number, artifactID, want, pmdoc.SchemaVersion())
		}
		if recorded != nil && *recorded == want {
			continue
		}
		wrong++
		if wrong <= 5 {
			got := "null"
			if recorded != nil {
				got = fmt.Sprint(*recorded)
			}
			t.Errorf("version %d of %s records schema version %s, want %d, pmdoc.DocumentSince of its markdown", number, artifactID, got, want)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the seeded document versions: %v", err)
	}
	if read == 0 {
		t.Fatal("the seed wrote no document version, so this test examined nothing")
	}
	if wrong != 0 {
		t.Errorf("%d of the %d seeded document versions record a schema version other than DocumentSince of their markdown", wrong, read)
	}
}
