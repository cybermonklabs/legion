//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type VersionsAndUpdates struct {
	versions int
	history  string
}

func ReadDocumentWrites(t *testing.T, database *store.Store, artifactID string) VersionsAndUpdates {
	t.Helper()
	var written VersionsAndUpdates
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from artifact_versions where artifact_id = $1),
			(select coalesce(string_agg(version::text || ':' || md5(update), ',' order by version), '') from doc_updates where artifact_id = $1)
	`, artifactID).Scan(&written.versions, &written.history); err != nil {
		t.Fatalf("read the writes of %s: %v", artifactID, err)
	}
	return written
}

func Unwritten(t *testing.T, database *store.Store, artifactID, what string, before VersionsAndUpdates) {
	t.Helper()
	if after := ReadDocumentWrites(t, database, artifactID); after != before {
		t.Errorf("%s left the document %d versions and the live history %q, want the %d versions and the history %q it held: a retired document takes no new text",
			what, after.versions, after.history, before.versions, before.history)
	}
}
