//go:build testhooks

package issuestest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var AppendWrittenIssueColumns = []string{"last_seq", "last_event_at", "last_event_at_seq", "updated_at"}

func IndexCoveredColumns(t *testing.T, q core.QueryerForTest, index string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select a.attname::text
		  from pg_index x join pg_attribute a on a.attrelid = x.indrelid and a.attnum = any (x.indkey)
		 where x.indexrelid = $1::regclass
		union
		select a.attname::text
		  from pg_depend d join pg_attribute a on a.attrelid = d.refobjid and a.attnum = d.refobjsubid
		 where d.classid = 'pg_class'::regclass and d.objid = $1::regclass
		   and d.refclassid = 'pg_class'::regclass and d.refobjsubid > 0
		 order by 1`, index)
	if err != nil {
		t.Fatalf("read the columns %s covers: %v", index, err)
	}
	covered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the columns %s covers: %v", index, err)
	}
	return covered
}
