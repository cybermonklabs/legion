//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const DeclaredNewerElement = "\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"

type DeclaredVariant struct {
	Name     string
	Unknown  bool
	Declares int
	Newer    bool
}

func StoreDeclaredVersion(t *testing.T, database *store.Store, artifactID string, number int, v DeclaredVariant) string {
	t.Helper()
	AddVersionFormTable(t, database)
	stored := VersionText(t, database, artifactID, number)
	if v.Unknown {
		stored += DeclaredNewerElement
	}
	var declared *int
	if v.Declares > 0 {
		declared = &v.Declares
	}
	var written int64
	if err := database.Pool.QueryRow(context.Background(), `
		with version as (
			update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2
			returning id
		), form as (
			insert into artifact_version_forms (version_id, schema_version)
			select id, $4::integer from version
			on conflict (version_id) do update set schema_version = excluded.schema_version
		)
		select count(*) from version`,
		artifactID, number, stored, declared).Scan(&written); err != nil || written != 1 {
		t.Fatalf("store version %d of %s as %s: %v (%d rows)", number, artifactID, v.Name, err, written)
	}
	return stored
}
