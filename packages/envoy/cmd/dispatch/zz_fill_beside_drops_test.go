//go:build twobuild

package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	zzPastMessages = `select not exists (select from key_fills where table_name = any(` + zzFeeds + `) and done_at is null)`

	zzGone  = `array['component_facts', 'spec_sources', 'event_write_ids', 'project_privacy_acks', 'embedding_window_states', 'comment_fallback_copies', 'doc_conditional_edit_queue']`
	zzFeeds = `array['artifact_versions', 'artifacts', 'asks', 'comments', 'messages']`
	zzMoved = `'answer_agreements', 'decision_keeps'`
	zzStop  = `select coalesce(stopped_because, case when paused then 'paused without a reason' else '' end) from key_fill_control`
	zzLeft  = `select coalesce(string_agg(table_name, ' ' order by table_name), '') from key_fills where done_at is null`
)

func zzPace(t *testing.T, b *twoBuilds, duty float64) {
	t.Helper()
	migrateSQL(t, b.database, `update key_fill_control set duty = $1, wal_bytes_per_second = $2`, duty, int64(1)<<40)
}

func zzSteps(t *testing.T, b *twoBuilds, which string) string {
	t.Helper()
	return migrateRead[string](t, b.database, `select coalesce(string_agg(table_name || ' ' || case when done_at is not null then 'ended' when started_at is not null then 'begun' else 'waits' end, ', ' order by table_name), '') from key_fills where table_name = any(`+which+`)`)
}

func TestZZTheDropsBesideARunningFill(t *testing.T) {
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		for _, c := range []struct {
			name, closed, reached string
			restart, control      bool
		}{
			{name: "past messages", closed: zzMoved, reached: zzPastMessages},
			{name: "past messages, and the older server starts again", closed: zzMoved, reached: zzPastMessages, restart: true},
			{name: "control, before comments has ended", closed: `'artifact_versions', 'artifacts', 'asks', ` + zzMoved, reached: `select exists (select from key_fills where done_at > started_at and table_name not in ('artifact_versions', 'artifacts', 'asks', ` + zzMoved + `))`, control: true},
		} {
			t.Run(c.name, func(t *testing.T) {
				b := unmigratedPair(t, earlier)
				quick := map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s"}
				older := b.startPrevious(t, quick)
				older.createProject(t, "ZZD", "Filled beside the deletions")
				issue := createLegionIssue(t, older, "ZZD", "An issue with a document and comments")
				for n := range 3 {
					older.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", fmt.Sprintf(`{"body":"Comment %d"}`, n), http.StatusCreated)
				}
				testwait.Eventually(t, "the older build to name its steps", func() bool {
					return migrateRead[int64](t, b.database, `select count(*) from key_fills where table_name = any(`+zzGone+`)`) == 7
				})
				stop(t, older)
				migrateSQL(t, b.database, `update key_fill_control set paused = true`)
				var emptied, kept []string
				for _, statement := range []string{
					`insert into event_write_ids (write_id, event_id, issue_key) select gen_random_uuid(), id, issue_key from events where issue_key is not null on conflict do nothing`,
					`insert into project_privacy_acks (project_key, revision, store, held, acked_at) select 'ZZD', n, 'store', 'none', now() from generate_series(1, 20) n`,
					`insert into embedding_window_states (kind, owner_key, block_state) select 'comment_block', 'comment/' || id, 'state' from comments on conflict do nothing`,
					`insert into embedding_window_states (kind, owner_key, block_state) select 'document_block', id::text, 'state' from artifacts on conflict do nothing`,
					`insert into comment_fallback_copies (comment_id, destination, event_id, session_id) select c.id, 'session/' || n, n, 'session-' || n from comments c, generate_series(1, 500) n`,
					`insert into doc_conditional_edit_queue (artifact_id, process_id, queued) select a.id, gen_random_uuid(), 1 from artifacts a, generate_series(1, 200) n`,
					`update artifacts set subject_project = null, owner = null, parties = null`,
					`update artifact_versions set project_key = null`,
					`update comments set project_key = null`,
					`update events set subject_project = null`,
					`update document_blocks set project_key = null`,
					`update comment_blocks set project_key = null`,
					`update search_items set subject_project = null`,
				} {
					if err := pgx.BeginFunc(t.Context(), b.database.Pool, func(tx pgx.Tx) error {
						if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
							return err
						}
						_, err := tx.Exec(t.Context(), statement)
						return err
					}); err != nil {
						if strings.HasPrefix(statement, "insert") {
							t.Fatalf("%s: %v", statement, err)
						}
						kept = append(kept, strings.Fields(statement)[1])
						continue
					}
					emptied = append(emptied, strings.Fields(strings.TrimPrefix(statement, "insert "))[1])
				}
				t.Logf("ZZ rows without keys in %s; keys stay in %s", strings.Join(emptied, ", "), strings.Join(kept, ", "))
				migrateSQL(t, b.database, `update key_fills set started_at = now(), done_at = now() where table_name in (`+c.closed+`)`)
				migrateSQL(t, b.database, `update key_fills set started_at = null, done_at = null, next_block = 0, stale = 0, filled = 0, unsourced = null where table_name not in (`+c.closed+`) and table_name <> all(array(select table_name from key_fills where done_at is not null and to_regclass('public.' || table_name) is null and table_name in ('embedding_issue_sources', 'search_coverage_issues')))`)
				migrateSQL(t, b.database, `update key_fill_control set duty = $1, wal_bytes_per_second = $2, stopped_because = null`, map[bool]float64{false: 0.3, true: 0.01}[c.control], int64(1)<<40)
				older = b.startPrevious(t, quick)
				migrateSQL(t, b.database, `update key_fill_control set paused = false`)
				reached := false
				for end := time.Now().Add(4 * time.Minute); !reached && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
					if stop := migrateRead[string](t, b.database, zzStop); stop != "" {
						t.Fatalf("the fill stands before the migration: %s", stop)
					}
					reached = migrateRead[bool](t, b.database, c.reached)
				}
				zzPace(t, b, map[bool]float64{false: 0.001, true: 0.005}[c.control])
				if !reached {
					t.Fatalf("the fill did not come to where the case needs it: %s", zzSteps(t, b, zzFeeds))
				}
				if c.control && migrateRead[bool](t, b.database, `select done_at is not null from key_fills where table_name = 'comments'`) {
					t.Fatal("the step of comments has ended, so the control shows nothing")
				}
				t.Logf("ZZ before the migrations: %s; %s; open steps %d", zzSteps(t, b, zzFeeds), zzSteps(t, b, zzGone), migrateRead[int64](t, b.database, `select count(*) from key_fills where done_at is null`))
				mark := len(older.Output.String())
				b.migrateLane(t, b.executable)
				if stands := migrateRead[string](t, b.database, `select coalesce(string_agg(name, ' '), '') from unnest(`+zzGone+`) name where to_regclass('public.' || name) is not null`); stands != "" {
					t.Fatalf("these tables still stand: %s", stands)
				}
				t.Logf("ZZ after the migrations: %s; open steps %d; the stop %q", zzSteps(t, b, zzGone), migrateRead[int64](t, b.database, `select count(*) from key_fills where done_at is null`), migrateRead[string](t, b.database, zzStop))
				if c.restart {
					stop(t, older)
					older, mark = b.startPrevious(t, quick), 0
					migrateSQL(t, b.database, `update key_fill_control set paused = false where stopped_because is null`)
				}
				zzPace(t, b, 1)
				began, left, stopped := time.Now(), "?", ""
				for time.Since(began) < 4*time.Minute {
					left, stopped = migrateRead[string](t, b.database, zzLeft), migrateRead[string](t, b.database, zzStop)
					if left == "" || stopped != "" {
						break
					}
					time.Sleep(100 * time.Millisecond)
				}
				time.Sleep(3 * time.Second)
				var said []string
				for line := range strings.SplitSeq(older.Output.String()[mark:], "\n") {
					for _, word := range []string{"42P01", "does not exist", "the key fill failed", "the key fill goes on without", "level=ERROR", " ERROR ", `"level":"ERROR"`} {
						if strings.Contains(line, word) {
							said = append(said, line[:min(len(line), 400)])
							break
						}
					}
				}
				t.Logf("ZZ %s, commit %.10s: after %s the steps left are %.300q, the stop %q, without a count: %s; %d lines: %s", c.name, earlier.commit, time.Since(began).Round(time.Second), left, stopped,
					migrateRead[string](t, b.database, `select coalesce(string_agg(table_name, ' ' order by table_name), 'none') from key_fills where unsourced is null and done_at is not null`), len(said), strings.Join(said[:min(5, len(said))], " || "))
				if c.control {
					if stopped == "" {
						t.Error("the fill ends although comments was open, so the control shows nothing")
					}
					return
				}
				if left != "" || stopped != "" || len(said) != 0 {
					t.Error("the older release's fill does not reach its end cleanly")
				}
			})
		}
	})
}
