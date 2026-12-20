package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// envoy-dispatch issue-search-widen, run as the binary runs it, after the issue spec cutover and
// the narrowing: it exits 0 having rebuilt the narrowed issue's whole vector and swapped it in, so a
// build that reads issues.search alone finds it by its spec's word, and a second run finds nothing
// to do.
func TestIssueSearchWidenWritesEveryNarrowedIssueWholeAndCanRunAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('WIDE', 'Wide', 'alice')`); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		with i as (
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('WIDE-1', 'WIDE', 1, 'Plan', '{"kind":"user","id":"alice"}', '1') returning key
		),
		a as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select key, 'WIDE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from i returning id
		)
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select id, 1, 'The zebrafish migrates north.', '[]' from a`); err != nil {
		t.Fatalf("seed an issue with a spec: %v", err)
	}
	storetest.WriteOwedIssueSearch(t, database)
	for step := 0; ; step++ {
		got, err := database.StepIssueSpecSearch(ctx, processes.EarlierIssueSpecSearch)
		if err != nil {
			t.Fatalf("step the issue spec passes: %v", err)
		}
		if got.Done {
			break
		}
		if step > 100 {
			t.Fatal("the issue spec passes never finished")
		}
	}
	matched := func() bool {
		t.Helper()
		var found bool
		if err := database.Pool.QueryRow(ctx, `select search @@ to_tsquery('english', 'zebrafish') from issues where key = 'WIDE-1'`).Scan(&found); err != nil {
			t.Fatalf("match WIDE-1's spec word: %v", err)
		}
		return found
	}
	if matched() {
		t.Fatal("after the narrowing WIDE-1's row still holds its spec's word")
	}
	run := func() (int, string) {
		t.Helper()
		env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
		var stdout, stderr bytes.Buffer
		code := runSubcommand(t.Context(), []string{"issue-search-widen"}, env, &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}
	if code, out := run(); code != 0 || !strings.Contains(out, "issue-search-widen: rebuilt=1 swapped=true\n") {
		t.Fatalf("issue-search-widen after the narrowing: exit %d, want exit 0 having rebuilt WIDE-1 and swapped:\n%s", code, out)
	}
	if !matched() {
		t.Error("after issue-search-widen WIDE-1's row does not hold its spec's word, which a build that reads issues.search alone reads")
	}
	if code, out := run(); code != 0 || !strings.Contains(out, "issue-search-widen: rebuilt=0 swapped=false\n") {
		t.Fatalf("issue-search-widen run again: exit %d, want exit 0 doing nothing:\n%s", code, out)
	}
}
