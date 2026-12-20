package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// After the issue spec cutover an issue's change reaches the term queue from two rows, its own
// (part null) and its spec row's ('spec'), and the step pass composes the issue's old vector from
// the part each row describes (searchTermStatsStep). After each write a step pass's counts equal a
// full rebuild's (assertCountsEqualAFullRebuild): a spec save before the cutover, the cutover and
// the narrowing, a title write, a spec save, both in one pass's window, both in two windows, and an
// issue inserted with a spec after the cutover.
func TestTheTermPassComposesAnIssuesTwoPartsAsAFullRebuildCountsThem(t *testing.T) {
	t.Parallel()
	fixture := newTermFixture(t, "TCMP")
	database := fixture.database
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	var spec string
	if err := database.Pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, $2, 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}') returning id`,
		fixture.issueKey, fixture.project).Scan(&spec); err != nil {
		t.Fatalf("seed the issue's spec: %v", err)
	}
	version := 0
	saveSpec := func(markdown string) {
		t.Helper()
		version++
		exec("save the spec", `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')`,
			spec, version, markdown)
	}
	retitle := func(title string) {
		t.Helper()
		exec("write the title", `update issues set title = $2 where key = $1`, fixture.issueKey, title)
	}
	stepped := func(stage string) {
		t.Helper()
		storetest.WriteOwedIssueSearch(t, database)
		if pass := refreshTermStatsPass(t, database, fixture.project); pass.Mode == searchTermModeFull {
			t.Fatalf("%s: the pass counted the project in full; want it to apply the queue", stage)
		}
		t.Logf("%s: comparing the step pass's counts with a full rebuild's", stage)
		assertCountsEqualAFullRebuild(t, database, fixture.project)
	}

	saveSpec("The zebrafish migrates north.")
	stepped("a spec save before the cutover")

	noEarlier := func(context.Context, store.Queryer) (bool, error) { return false, nil }
	stepUntil := func(what string, done func(store.IssueSpecSearchStep) bool) {
		t.Helper()
		for step := 0; ; step++ {
			got, err := database.StepIssueSpecSearch(ctx, noEarlier)
			if err != nil {
				t.Fatalf("step the issue spec passes to %s: %v", what, err)
			}
			if done(got) {
				return
			}
			if step > 100 {
				t.Fatalf("the issue spec passes never reached %s", what)
			}
		}
	}
	stepUntil("the cutover", func(got store.IssueSpecSearchStep) bool { return got.Cut })
	if pass := refreshTermStatsPass(t, database, fixture.project); pass.Mode != searchTermModeFull {
		t.Fatalf("the first pass after the cutover ran in mode %q; want %q, since the cutover clears the project's snapshot", pass.Mode, searchTermModeFull)
	}
	stepUntil("the narrowing's end", func(got store.IssueSpecSearchStep) bool { return got.Done })
	var narrowed bool
	if err := database.Pool.QueryRow(ctx, `select not issue_search_whole(search) from issues where key = $1`, fixture.issueKey).Scan(&narrowed); err != nil || !narrowed {
		t.Fatalf("after the passes %s's row is narrowed %t (%v); want it narrowed", fixture.issueKey, narrowed, err)
	}
	stepped("the narrowing")

	retitle("Sextant survey")
	stepped("a title write after the cutover")

	saveSpec("The axolotl stays in the lake.")
	stepped("a spec save after the cutover")

	retitle("Quadrant survey")
	saveSpec("The narwhal dives under the ice.")
	stepped("a title write and a spec save in one window")

	retitle("Octant survey")
	stepped("a title write, the first of two windows")
	saveSpec("The okapi hides in the forest.")
	stepped("a spec save, the second of two windows")

	exec("insert an issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ($1 || '-2', $1, 2, 'Theodolite survey', '{"kind":"user","id":"alice"}', 'V')`, fixture.project)
	exec("save the new issue's spec", `with a as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1 || '-2', $1, 'spec-2', 'spec-2.md', 'doc', true, '{"kind":"user","id":"alice"}') returning id)
		insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, 'The pangolin rolls downhill.', '[]' from a`,
		fixture.project)
	stepped("an issue inserted with a spec after the cutover")
}
