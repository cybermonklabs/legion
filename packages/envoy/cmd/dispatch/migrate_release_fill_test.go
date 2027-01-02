package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seedReleaseFill(t *testing.T, db *store.Store, documents int) {
	t.Helper()
	migrateSQL(t, db, migrateProject)
	migrateSQL(t, db, `with seeded as (
			insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			select ('00000000-0000-0000-0000-' || lpad(n::text, 12, '0'))::uuid,
			'REL-1', 'REL', 'doc-' || n, 'doc-' || n || '.md', 'doc', false, '{"kind":"session","id":"old"}'
			from generate_series(1, $1::int) n returning id
		)
		insert into artifact_versions (artifact_id, number, created_at, markdown)
		select id, 1, '2026-10-01 UTC', 'The document' from seeded`, documents)
}
