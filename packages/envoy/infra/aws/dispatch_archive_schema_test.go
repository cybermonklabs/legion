//go:build natslive

package aws_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func archiveSchemaDump(t *testing.T, d *dataRig, database string) string {
	t.Helper()
	code, out := d.run(t, []string{"pg_dump", "--schema-only", "--restrict-key=dispatcharchive", "--no-owner", archiveContainerDatabaseURL(t, d, database)}, nil)
	require.Zero(t, code, out)
	return out
}

func archiveSchemaReference(t *testing.T, d *dataRig, source archivePrepared) string {
	t.Helper()
	database := source.database + "_reference"
	archiveBootstrapDatabase(t, d, database)
	name := "/work/" + source.source.role + "-schema.sql"
	code, out := d.run(t, []string{"pg_dump", "--schema-only", "--restrict-key=dispatcharchive", "--no-owner", "--exclude-extension=vector", "--exclude-extension=pg_textsearch", "--file=" + name, archiveContainerDatabaseURL(t, d, source.database)}, nil)
	require.Zero(t, code, out)
	code, out = d.run(t, []string{"psql", archiveContainerDatabaseURL(t, d, database), "-X", "--quiet", "--single-transaction", "--set=ON_ERROR_STOP=1", "--file=" + name}, nil)
	require.Zero(t, code, out)
	archiveRequireOwners(t, d, database)
	t.Logf("schema_reference=%s route=independent_plain_schema_dump_load excluded_extensions=vector,pg_textsearch source_schema_sql_sha256=%s", database, archiveDigest(archiveRead(t, filepath.Join(d.root, "work", source.source.role+"-schema.sql"))))
	return database
}

func archiveSchemaDifference(source, restored string) error {
	if source == restored {
		return nil
	}
	before, after := strings.Split(source, "\n"), strings.Split(restored, "\n")
	for i := range min(len(before), len(after)) {
		if before[i] != after[i] {
			return fmt.Errorf("restored schema differs from the independent source reference at line %d: source %q; restored %q", i+1, before[i], after[i])
		}
	}
	return fmt.Errorf("restored schema has %d lines; independent source reference has %d", len(after), len(before))
}
