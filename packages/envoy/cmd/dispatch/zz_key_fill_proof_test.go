package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const zzMarks = "project_role_holder_marks"

// TestZZAnEarlierBuildsKeyFillPassesOverTheDroppedMarks puts the steps back to production's state, in which each has a row and
// none has begun, runs this tree's migrations, and has a released server run its own fill.
func TestZZAnEarlierBuildsKeyFillPassesOverTheDroppedMarks(t *testing.T) {
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		for _, variant := range []struct{ name, open string }{
			{"its step and the later ones are open", `table_name >= '` + zzMarks + `' and table_name < 'r'`},
			{"every step is open that the migrations do not wait for", `table_name not in ('check_ins', 'embedding_issue_sources', 'search_coverage_issues', 'moved_post_writers', 'direct_posts',
				'artifact_versions', 'artifacts', 'asks', 'answer_agreements', 'decision_keeps')`},
		} {
			t.Run(variant.name, func(t *testing.T) {
				b := unmigratedPair(t, earlier)
				ctx := testwait.Context(t)
				exec := func(statement string, args ...any) {
					t.Helper()
					if _, err := b.database.Pool.Exec(ctx, statement, args...); err != nil {
						t.Fatalf("%s: %v", statement, err)
					}
				}
				text := func(query string, args ...any) string {
					t.Helper()
					var read string
					if err := b.database.Pool.QueryRow(ctx, query, args...).Scan(&read); err != nil {
						t.Fatalf("%s: %v", query, err)
					}
					return read
				}
				settle := func(when string, steps string) string {
					t.Helper()
					began := time.Now()
					for {
						left := text(`select coalesce(string_agg(table_name, ' ' order by table_name), '') from key_fills where done_at is null and table_name = any(string_to_array($1, ' '))`, steps)
						stop := text(`select coalesce(stopped_because, '') from key_fill_control`)
						if left == "" || stop != "" || time.Since(began) > 4*time.Minute {
							t.Logf("%s: after %s the fill has the stop %q and these steps left: %q", when, time.Since(began).Round(time.Millisecond), stop, left)
							return stop + left
						}
						time.Sleep(100 * time.Millisecond)
					}
				}

				first := b.startPrevious(t, nil)
				project := uniqueProjectKey(t, "KF")
				first.createProject(t, project, "Filled by an earlier build")
				waitReadyz(t, first)
				known := text(`select string_agg(table_name, ' ' order by table_name) from key_fills`)
				if !strings.Contains(" "+known+" ", " "+zzMarks+" ") {
					t.Fatalf("the earlier build's fill has no step over %s: %s", zzMarks, known)
				}
				stop(t, first)
				exec(`update key_fills set started_at = now() where table_name = 'asks' and started_at is null`)
				exec(`update key_fill_control set paused = false, duty = 1, wal_bytes_per_second = 1099511627776`)
				filler := b.startPrevious(t, nil)
				waitReadyz(t, filler)
				if left := settle("the earlier build's own fill before the migrations", known); left != "" {
					t.Fatalf("the earlier build's own fill did not end: %s", left)
				}
				stop(t, filler)
				exec(`insert into project_role_holder_marks (project_key, marked_at) values ($1, now())`, project)
				exec(`update key_fills set started_at = null, done_at = null, next_block = 0, stale = 0 where ` + variant.open)
				exec(`update key_fill_control set paused = true, duty = 1`)
				open := text(`select count(*)::text from key_fills where started_at is null and done_at is null`)

				b.migrateLane(t, b.executable)
				if stands := text(`select (to_regclass('public.` + zzMarks + `') is not null)::text`); stands != "false" {
					t.Fatalf("%s stands after the migrations", zzMarks)
				}
				row := func() string {
					return text(`select format('started_at %s, done_at %s, the same time %s', started_at is not null, done_at is not null, coalesce(started_at = done_at, false)) from key_fills where table_name = $1`, zzMarks)
				}
				t.Logf("commit %s, %s open steps; after the migrations the row of %s has %s", earlier.commit, open, zzMarks, row())
				begun := text(`select count(started_at)::text from key_fills where table_name not in ('check_ins', 'embedding_issue_sources', 'project_role_holder_marks', 'search_coverage_issues')`)
				t.Logf("the runbook's query counts %s begun steps", begun)

				exec(`update key_fill_control set paused = false`)
				again := b.startPrevious(t, nil)
				waitReadyz(t, again)
				t.Logf("after that start the fill is paused: %s", text(`select paused::text from key_fill_control`))
				if left := settle("the earlier build's fill after the migrations", known); left != "" {
					t.Errorf("the earlier build's fill did not end: %s", left)
				}
				t.Logf("after the fill the row of %s has %s", zzMarks, row())
				stop(t, again)
				for line := range strings.SplitSeq(again.Output.String(), "\n") {
					if strings.Contains(line, "key fill") && (strings.Contains(line, "ERROR") || strings.Contains(line, "42P01") || strings.Contains(line, "failed")) {
						t.Log(fmt.Sprintf("the log of the earlier build: %.600s", line))
					}
				}
				zzRequireNoMissingRelation(t, "earlier build that ran the fill", again)
			})
		}
	})
}
