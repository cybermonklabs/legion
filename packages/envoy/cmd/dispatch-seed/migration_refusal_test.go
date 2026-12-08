package main

import (
	"bytes"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCountsRefusesUnmigratedSchemasWithoutWriting(t *testing.T) {
	t.Parallel()
	versions := migrationVersionsOf(t, storetest.Open(t))
	newest, older := versions[len(versions)-1], versions[len(versions)-2]
	for _, row := range []struct {
		name, statement string
		versions        []int
		version         int
	}{
		{"no recorded migration", "delete from schema_migrations where version <= $1", []int{newest}, newest},
		{"missing newest file", "delete from schema_migrations where version = $1", []int{older, newest}, newest},
		{"newer version without a file", "insert into schema_migrations (version) values ($1)", []int{newest + 1, newest}, newest + 1},
		{"pending older file", "delete from schema_migrations where version = $1", []int{newest}, older},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			if _, err := database.Pool.Exec(t.Context(), row.statement, row.version); err != nil {
				t.Fatal(err)
			}
			before := migrationVersionsOf(t, database)
			beforeCounts, err := rowCountsOf(database)
			if err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"--database-url", databaseURLOf(t, database), "--counts", emptyCountsPath}, &stdout, &stderr)
			if code != 1 || stderr.Len() == 0 || stdout.Len() != 0 {
				t.Fatalf("exit=%d stdout=%q stderr=%q; want exit=1, no stdout and a refusal", code, stdout.String(), stderr.String())
			}
			for _, version := range row.versions {
				if !strings.Contains(stderr.String(), strconv.Itoa(version)) {
					t.Errorf("refusal %q does not identify migration %d", stderr.String(), version)
				}
			}
			afterCounts, err := rowCountsOf(database)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(beforeCounts, afterCounts) {
				t.Errorf("refusal changed row counts from %v to %v", beforeCounts, afterCounts)
			}
			if after := migrationVersionsOf(t, database); !slices.Equal(before, after) {
				t.Fatalf("refusal changed migrations from %v to %v", before, after)
			}
		})
	}
}
