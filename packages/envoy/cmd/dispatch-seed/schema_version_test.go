package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// TestTheSeedRecordsTheSchemaVersionOfEachVersion holds the seed's version rows to the record
// every writer of a document version keeps: each records the schema version that reads its text,
// pmdoc.DocumentSince of its markdown read back (pmdoc.ParseRendering), and never the manifest's
// own version. The seed writes its versions by COPY (writeDocument), through no server writer, so
// no test of those writers holds its rows: a data set whose versions recorded nothing, or another
// number, is not one the server writes.
//
// The test reads the record by SQL, in each version's form row, and makes the table of the
// versions' forms where the database lacks it, which changes nothing on this release's schema.
func TestTheSeedRecordsTheSchemaVersionOfEachVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		create table if not exists artifact_version_forms (
		  version_id uuid primary key,
		  text_form smallint,
		  delta_base integer,
		  delta jsonb,
		  text_sha256 bytea,
		  text_length integer,
		  schema_version integer
		)`); err != nil {
		t.Fatalf("make the table of the versions' forms the database lacks: %v", err)
	}
	seedAtOnce(t, minScale, database)

	rows, err := database.Pool.Query(ctx, `
		select v.artifact_id::text, v.number, v.markdown, f.schema_version
		  from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		 where v.markdown is not null order by v.artifact_id, v.number`)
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
