//go:build testhooks

package apitest

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func SeedIssueWriteProjects(t *testing.T, database *store.Store) {
	t.Helper()
	SeedPeople(t, database, "alice", "bob")
	SeedExec(t, database, "make both callers full members", `update people set member_kind = 'full' where email in ('alice', 'bob')`)
	for _, project := range []string{"PUB", "PRIV"} {
		SeedExec(t, database, "seed issue write project", `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
	}
}

func SeedIssueWriteRow(t *testing.T, database *store.Store, key, parent, status, rank string, priority *int) {
	t.Helper()
	project, _, _ := strings.Cut(key, "-")
	SeedIssueWriteRowIn(t, database, project, key, parent, status, rank, priority)
}

func SeedIssueWriteRowIn(t *testing.T, database *store.Store, project, key, parent, status, rank string, priority *int) {
	t.Helper()
	SeedExec(t, database, "seed issue write row", `insert into issues
		(key, project_key, number, title, parent_key, status, closed_at, priority, rank, created_by)
		values ($1, $2, substring($1 from '[0-9]+$')::integer, $1, nullif($3, ''), $4,
			case when $4 = 'done' then now() end, $5, $6, '{"kind":"user","id":"alice"}')`,
		key, project, parent, status, priority, rank)
}
