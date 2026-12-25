package main

import (
	"bytes"
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMarkBacklinkCountsMarksEveryIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('MRK', 'Marks', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 select 'MRK-' || g, 'MRK', g, 'An issue the backlink count counts ' || g, '{"kind":"user","id":"alice"}', 'A'
		 from generate_series(1, 3) g`,
		`delete from issue_backlink_marks`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the issues with no mark waiting: %v\n%s", err, statement)
		}
	}

	var stdout, stderr bytes.Buffer
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	if code := runSubcommand(ctx, []string{"mark-backlink-counts"}, env, &stdout, &stderr); code != 0 {
		t.Fatalf("mark-backlink-counts exited %d: %s%s", code, stdout.String(), stderr.String())
	}

	var marks int
	var reason string
	var issues []string
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from issue_backlink_marks), coalesce((select op from issue_backlink_marks limit 1), ''),
			array(select k from issue_backlink_marks, unnest(issues) k order by k)
	`).Scan(&marks, &reason, &issues); err != nil {
		t.Fatalf("read the marks the command left: %v", err)
	}
	if want := []string{"MRK-1", "MRK-2", "MRK-3"}; marks != 1 || reason != markBacklinkCountsReason || !slices.Equal(issues, want) {
		t.Errorf("mark-backlink-counts left %d marks, %q of %q, want one, %q of every issue, %q", marks, reason, issues, markBacklinkCountsReason, want)
	}
}
