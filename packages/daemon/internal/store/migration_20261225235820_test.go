package store

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const githubReadRowsVersion = 20261225235820

const githubReadRowsRelease = "the release whose daemon reads no GitHub to decide its workflow"

var githubReadRowsQueued = []string{
	`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('merge_queue_read', 'LEGION-1', '{"number":42,"head":"c0de"}', 0, now(), ''),
		('merge_queue_removal', 'LEGION-1', '{"number":42,"head":"c0de"}', 0, now(), ''),
		('conflict_confirm', 'LEGION-1', '{"number":42,"head":"c0de"}', 0, now(), ''),
		('close_read', 'LEGION-1', '{"generation":1}', 0, now(), ''),
		('close_wait_publish', 'LEGION-1', '{"generation":1}', 0, now(), ''),
		('merge_read', 'LEGION-1', '{"issue":"LEGION-1"}', 0, now(), ''),
		('forward_merge_read', 'LEGION-1', '{"id":"obs-1"}', 0, now(), ''),
		('task_attestation_read', 'LEGION-1', '{"generation":1,"task":"a"}', 0, now(), ''),
		('pull_request_link_read', 'LEGION-1', '{"repo":"acme/widgets","number":7}', 0, now(), ''),
		('pull_request_branch_read', 'LEGION-1', '{"generation":1}', 0, now(), ''),
		('notice', 'LEGION-1', '{"kind":"pr-merged"}', 0, now(), ''),
		('check_look', 'LEGION-1', '{"look":1}', 0, now(), '')`,
}

var githubReadRowsKept = []string{"check_look", "notice"}

const githubReadRowsKinds = `select kind from outbox order by kind`

const githubReadRowsShape = `select coalesce(to_regclass('review_assignments')::text, '-') || ' ' ||
	coalesce(to_regclass('submitted_reviews')::text, '-') || ' ' ||
	coalesce(to_regclass('blocker_merge_reads')::text, '-') || ' ' ||
	coalesce(to_regclass('blocker_merge_acceptances')::text, '-') || ' ' ||
	(select count(*) from information_schema.columns
		where table_schema = current_schema() and table_name = 'pull_requests' and column_name = 'forward_read')::text`

const githubReadRowsIndex = `select indexdef from pg_indexes where indexname = 'outbox_project_kind_due'`

func TestTheGitHubReadRowsAndTablesLeaveTheStore(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, githubReadRowsVersion-1)

	before := rowsAsText(t, store, githubReadRowsShape)
	if !reflect.DeepEqual(before, []string{"review_assignments submitted_reviews blocker_merge_reads blocker_merge_acceptances 1"}) {
		t.Fatalf("the four tables and the forward read before the migration = %q, want all of them; this test would pass while dropping none", before)
	}
	indexBefore := rowsAsText(t, store, githubReadRowsIndex)
	if len(indexBefore) != 1 || !slices.ContainsFunc(indexBefore, func(def string) bool { return strings.Contains(def, "task_attestation_read") }) {
		t.Fatalf("the due index before the migration = %q, want one naming task_attestation_read", indexBefore)
	}
	execAll(t, store, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'verifying', 1, 'testing', 'U', 1)`)
	execAll(t, store, githubReadRowsQueued...)
	if got := rowsAsText(t, store, githubReadRowsKinds); len(got) != 12 {
		t.Fatalf("the outbox before the migration holds %d rows (%q), want the twelve seeded", len(got), got)
	}

	if applied := migrateThrough(t, store, githubReadRowsVersion); applied != 1 {
		t.Fatalf("migrate through the GitHub read rows applied %d migrations, want this one", applied)
	}
	if got := rowsAsText(t, store, githubReadRowsKinds); !reflect.DeepEqual(got, githubReadRowsKept) {
		t.Errorf("the outbox after the migration = %q, want %q: the ten deleted kinds go and the rest stay", got, githubReadRowsKept)
	}
	if got := rowsAsText(t, store, `select concat_ws(' ', phase, status, generation, last_dispatch_seq)
		from issues where key = 'LEGION-1'`); !slices.Equal(got, []string{"verifying testing 1 1"}) {
		t.Errorf("retiring the queued close read changed or lost the verifying issue: %q", got)
	}
	if got := rowsAsText(t, store, githubReadRowsShape); !reflect.DeepEqual(got, []string{"review_assignments submitted_reviews - - 0"}) {
		t.Errorf("the tables and the forward read after the migration = %q, want the two review tables alone", got)
	}
	indexAfter := rowsAsText(t, store, githubReadRowsIndex)
	if len(indexAfter) != 1 || strings.Contains(indexAfter[0], "task_attestation_read") || strings.Contains(indexAfter[0], "issue_release") {
		t.Errorf("the due index after the migration = %q, want neither retired task_attestation_read nor issue_release", indexAfter)
	}
}

func TestTheGitHubReadMigrationPreservesAnOpenReviewersAssignment(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, githubReadRowsVersion-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		 values ('LEGION-1', 'LEGION-1', 'LEGION', 'Review', 'reviewing', 1, 'needs_review', 'U', 1)`,
		`insert into step_starts (issue,generation,task,kind,attempt,claim,started_at,run,entry,branch,role,pr_repo,pr_number,start_commit)
		 values ('LEGION-1',1,'default','step',row(4,1)::retained_attempt,'legion-legion-legion-1-reviewer',now(),'open',7,'legion/LEGION-1','reviewer','acme/widgets',42,repeat('1',40))`,
		`insert into review_assignments (issue,generation,tree_generation,own_pull_request,repo,number,head,assigned_by,assigned_at)
		 select key,generation,tree_generation,42,'acme/widgets',77,repeat('2',40),'legion-legion-legion-1-architect',now() from issues where key='LEGION-1'`)
	ctx := t.Context()
	before := func() string {
		return rowsAsText(t, st, `select concat_ws(' ',issue,generation,task,(attempt).place,(attempt).starts,entry,run,pr_number,start_commit)
		 from step_starts where issue='LEGION-1'`)[0]
	}
	const wantRun = "LEGION-1 1 default 4 1 7 open 42 1111111111111111111111111111111111111111"
	if run := before(); run != wantRun {
		t.Fatalf("predecessor reviewer = %q, want %q", run, wantRun)
	}
	const pending = `select concat_ws(' ',own_pull_request,number,head) from review_assignments where issue='LEGION-1'`
	const wantAssignment = "42 77 2222222222222222222222222222222222222222"
	if assigned := rowsAsText(t, st, pending); !slices.Equal(assigned, []string{wantAssignment}) {
		t.Fatalf("predecessor assignment = %v, want %q", assigned, wantAssignment)
	}
	if count := rowsAsText(t, st, `select count(*)::text from submitted_reviews`); !slices.Equal(count, []string{"0"}) {
		t.Fatalf("predecessor submissions = %v, want 0", count)
	}
	t.Logf("before migration: %s; assignment %s; zero submitted reviews", wantRun, wantAssignment)
	if applied := migrateThrough(t, st, githubReadRowsVersion); applied != 1 {
		t.Fatalf("applied %d migrations, want this one", applied)
	}
	if run := before(); run != wantRun {
		t.Fatalf("upgraded reviewer = %q, want the original %q", run, wantRun)
	}
	t.Logf("after migration: %s", wantRun)
	var assignment string
	if err := st.Pool().QueryRow(ctx, pending).Scan(&assignment); err != nil {
		t.Fatalf("the open reviewer's original assignment cannot be completed: %v", err)
	}
	if assignment != wantAssignment {
		t.Fatalf("upgraded assignment = %q, want the original %q", assignment, wantAssignment)
	}
	t.Logf("after migration: assignment %s", assignment)
}

func TestTheGitHubReadRowsWayBackRestoresTheReleaseBefore(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, githubReadRowsVersion-1)
	fresh := schemaShape(t, store)
	t.Run("detect_missing_triggers", func(t *testing.T) {
		control := emptyStore(t)
		migrateThrough(t, control, githubReadRowsVersion-1)
		before := fresh
		for _, table := range githubReviewTables {
			for _, suffix := range []string{"_tree_fence", "_truncate_fence"} {
				name := table.name + suffix
				execAll(t, control, "drop trigger "+name+" on "+table.name)
				after := schemaShape(t, control)
				extra, missing := shapeDiff(after, before)
				if len(extra) != 0 || len(missing) != 1 || !strings.HasPrefix(missing[0], "trigger CREATE TRIGGER "+name+" ") {
					t.Errorf("after dropping %s the schema comparison reported extra %q and missing %q", name, extra, missing)
				}
				before = after
			}
		}
	})
	if applied := migrateThrough(t, store, githubReadRowsVersion); applied != 1 {
		t.Fatalf("migrate through the GitHub read rows applied %d migrations, want this one", applied)
	}

	conn := openWayBackConn(t, store)
	block := wayBackOf(t, githubReadRowsVersion, githubReadRowsRelease)
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		if got := timesRecorded(t, store, githubReadRowsVersion); got != 0 {
			t.Fatalf("after run %d of the way back schema_version holds %d rows of this migration, want none", run, got)
		}
		if got := schemaShape(t, store); !slices.Equal(got, fresh) {
			extra, missing := shapeDiff(got, fresh)
			t.Errorf("run %d of the way back changed the schema: extra %q, missing %q", run, extra, missing)
		}
	}
	assertGitHubReviewWrites(t, store, true, true)

	if applied := migrateThrough(t, store, githubReadRowsVersion); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, want this one again", applied)
	}
	if got := rowsAsText(t, store, githubReadRowsShape); !reflect.DeepEqual(got, []string{"review_assignments submitted_reviews - - 0"}) {
		t.Errorf("the tables and the forward read after the roll forward = %q, want the two review tables alone", got)
	}
}

func TestTheGitHubReadRowsWayBackAcrossReleaseSchemas(t *testing.T) {
	t.Parallel()
	const versions = `select version::text from schema_version order by applied_at desc, version desc`
	for _, release := range []struct {
		name   string
		below  int
		fenced bool
	}{
		{"v34_1_0_hotfix", 0, true},
		{"before_review_head_widening", reviewHeadsSHA256Version - 1, true},
		{"before_tree_fence", treeFenceVersion - 1, false},
	} {
		t.Run(release.name, func(t *testing.T) {
			t.Parallel()
			store := emptyStore(t)
			if release.below == 0 {
				migrateHotfixStore(t, store.Pool().Config().ConnString())
			} else {
				migrateThrough(t, store, release.below)
			}
			held := rowsAsText(t, store, versions)
			want := githubReviewFenceShape(t, store)
			if release.fenced && len(want) != 4 || !release.fenced && len(want) != 0 {
				t.Fatalf("review fences in the starting schema with fenced=%t: %q", release.fenced, want)
			}
			t.Run("before_upgrade", func(t *testing.T) {
				assertGitHubReviewWrites(t, store, release.fenced, release.below == 0)
			})

			migrateThrough(t, store, githubReadRowsVersion)
			assertMigrationRecords(t, store, "after upgrade", 1, githubReadRowsVersion, treeFenceVersion, reviewHeadsSHA256Version)
			chain, err := migrations.WaysBackAbove(0)
			if err != nil {
				t.Fatalf("load ways back: %v", err)
			}
			blocks := make(map[string]migrations.MigrationWayBack, len(chain))
			for _, wayBack := range chain {
				blocks[strconv.Itoa(wayBack.Version)] = wayBack
			}
			conn := openWayBackConn(t, store)
			for _, version := range rowsAsText(t, store, versions) {
				if wayBack, ok := blocks[version]; ok && !slices.Contains(held, version) {
					if _, err := conn.run(t, wayBack.Block, "LEGION"); err != nil {
						t.Fatalf("run the way back of %s: %v", wayBack.Name, err)
					}
				}
			}
			assertMigrationRecords(t, store, "after rollback", 0, githubReadRowsVersion)
			assertMigrationRecords(t, store, "after rollback", 1, reviewHeadsSHA256Version)
			wantTreeFence := 0
			if release.fenced {
				wantTreeFence = 1
			}
			assertMigrationRecords(t, store, "after rollback", wantTreeFence, treeFenceVersion)
			if got := githubReviewFenceShape(t, store); !slices.Equal(got, want) {
				extra, missing := shapeDiff(got, want)
				t.Errorf("the review fences after rollback differ: extra %q, missing %q", extra, missing)
			}
			t.Run("after_rollback", func(t *testing.T) {
				assertGitHubReviewWrites(t, store, release.fenced, true)
			})
		})
	}
}

var githubReviewTables = []struct {
	name   string
	insert string
}{
	{"review_assignments", `insert into review_assignments
		(issue, generation, tree_generation, own_pull_request, repo, number, head, assigned_by, assigned_at)
		values ('%s', 1, 1, 7, 'acme/widgets', 8, repeat('a', %d), 'architect', now())`},
	{"submitted_reviews", `insert into submitted_reviews
		(request, issue, repo, number, head, event, claim, session, entry, recorded_at)
		values (repeat('1', 64), '%s', 'acme/widgets', 8, repeat('a', %d), 'approve', 'reviewer', 'session', 1, now())`},
}

func githubReviewFenceShape(t *testing.T, store *Store) []string {
	t.Helper()
	return slices.DeleteFunc(schemaShape(t, store), func(def string) bool {
		for _, table := range githubReviewTables {
			if strings.HasPrefix(def, "trigger CREATE TRIGGER "+table.name+"_") {
				return false
			}
		}
		return true
	})
}

func assertGitHubReviewWrites(t *testing.T, store *Store, fenced, wideHeads bool) {
	t.Helper()
	const issues = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'held root', 'admitted', 1, 'todo', 'A', 1),
		('LEGION-2', 'LEGION-1', 'LEGION', 'held child', 'admitted', 1, 'todo', 'B', 1),
		('LEGION-3', 'LEGION-3', 'LEGION', 'foreign root', 'admitted', 1, 'todo', 'C', 1),
		('LEGION-4', 'LEGION-3', 'LEGION', 'foreign child', 'admitted', 1, 'todo', 'D', 1)`
	fenceCode, headCode := "", ""
	if fenced {
		fenceCode = "LGT01"
	}
	if !wideHeads {
		headCode = "23514"
	}
	for _, table := range githubReviewTables {
		t.Run(table.name, func(t *testing.T) {
			held := fmt.Sprintf(table.insert, "LEGION-2", 40)
			foreign := fmt.Sprintf(table.insert, "LEGION-4", 40)
			truncate := "truncate table " + table.name
			for _, check := range []struct {
				name, seed, statement, code string
				exclusive                   bool
				rows                        int64
			}{
				{"insert_held_tree", "", held, "", false, 1},
				{"insert_held_tree_64_digit_head", "", fmt.Sprintf(table.insert, "LEGION-2", 64), headCode, false, 1},
				{"update_held_tree", held, "update " + table.name + " set issue = 'LEGION-1' where issue = 'LEGION-2'", "", false, 1},
				{"delete_held_tree", held, "delete from " + table.name + " where issue = 'LEGION-2'", "", false, 1},
				{"insert_foreign_tree_under_exclusive_barrier", "", foreign, "", true, 1},
				{"truncate_under_exclusive_barrier", foreign, truncate, "", true, 0},
				{"insert_foreign_tree", "", foreign, fenceCode, false, 1},
				{"move_out_of_held_tree", held, "update " + table.name + " set issue = 'LEGION-4' where issue = 'LEGION-2'", fenceCode, false, 1},
				{"move_into_held_tree", foreign, "update " + table.name + " set issue = 'LEGION-2' where issue = 'LEGION-4'", fenceCode, false, 1},
				{"delete_foreign_tree", foreign, "delete from " + table.name + " where issue = 'LEGION-4'", fenceCode, false, 1},
				{"truncate_under_tree_scope", foreign, truncate, fenceCode, false, 0},
			} {
				t.Run(check.name, func(t *testing.T) {
					ctx := t.Context()
					tx, err := store.Pool().BeginTx(ctx, pgx.TxOptions{})
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = tx.Rollback(ctx) }()
					if _, err := tx.Exec(ctx, issues); err != nil {
						t.Fatalf("seed the two issue trees: %v", err)
					}
					if check.seed != "" {
						if tag, err := tx.Exec(ctx, check.seed); err != nil || tag.RowsAffected() != 1 {
							t.Fatalf("seed one review: %s, %v", tag, err)
						}
					}
					if check.exclusive {
						if _, err := tx.Exec(ctx, `select legion_take_exclusive('LEGION')`); err != nil {
							t.Fatalf("take the exclusive barrier: %v", err)
						}
					} else {
						var trees []string
						err := tx.QueryRow(ctx, `select legion_take_trees('LEGION', array['LEGION-2'], '{}', '{}', '{}', '{}', '{}')`).Scan(&trees)
						if err != nil || !slices.Equal(trees, []string{"LEGION-1"}) {
							t.Fatalf("take the held child's tree: %q, %v", trees, err)
						}
					}
					tag, err := tx.Exec(ctx, check.statement)
					if check.code != "" {
						var refusal *pgconn.PgError
						if !errors.As(err, &refusal) || refusal.Code != check.code {
							t.Fatalf("%s on %s: %s, %v, want SQLSTATE %s", check.name, table.name, tag, err, check.code)
						}
						if check.code == "LGT01" && !strings.Contains(refusal.Message, " on "+table.name+" ") ||
							check.code == "23514" && refusal.ConstraintName != table.name+"_head_check" {
							t.Fatalf("%s on %s was refused by an unexpected check: %v", check.name, table.name, refusal)
						}
						return
					}
					if err != nil || tag.RowsAffected() != check.rows {
						t.Fatalf("%s on %s: %s, %v, want %d rows affected", check.name, table.name, tag, err, check.rows)
					}
					if check.statement == truncate {
						var remaining int
						err := tx.QueryRow(ctx, "select count(*) from "+table.name).Scan(&remaining)
						if err != nil || remaining != 0 {
							t.Fatalf("after TRUNCATE on %s: %d rows, %v, want the seeded row gone", table.name, remaining, err)
						}
					}
				})
			}
		})
	}
}
