package store

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReleasedV34CommitKeyedJoinCheckpointMigration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dsn := emptyDatabase(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	migrateThrough(t, st, legionV34Newest)
	var cutoff int64
	if err := st.Pool().QueryRow(ctx, `select max(version) from schema_version`).Scan(&cutoff); err != nil || cutoff != legionV34Newest {
		t.Fatalf("migration cutoff = %d (%v), want %d", cutoff, err, legionV34Newest)
	}

	const (
		a       = "ce279cd8fa741135db294e30ea2dbce0ab2d2747"
		c       = "67a166b2219c2d2e8e71096eff95b7e00892c024"
		join    = "7925dd4758d77f08a958d85baca5399172dc2cad"
		branch  = "legion/LEGION-208.d"
		payload = `{"task": "d", "heads": {"legion/LEGION-208.d.join": "7925dd4758d77f08a958d85baca5399172dc2cad", "67a166b2219c2d2e8e71096eff95b7e00892c024": "67a166b2219c2d2e8e71096eff95b7e00892c024", "ce279cd8fa741135db294e30ea2dbce0ab2d2747": "ce279cd8fa741135db294e30ea2dbce0ab2d2747"}, "attempt": 1, "generation": 1}`
	)
	cases := []struct {
		name, issue, checkpoint, cHead, outcome string
		want                                    map[string]string
	}{
		{"released-checkpoint", "LEGION-208", payload, c, "archived", map[string]string{"a": a, "c": c}},
		{"forged-value", "LEGION-209", strings.Replace(payload, `: "`+a+`"`, `: "`+c+`"`, 1), c, "missing", nil},
		{"shared-input-commit", "LEGION-210", strings.Replace(payload, `"`+c+`": "`+c+`", `, "", 1), a, "missing", nil},
		{"stray-key", "LEGION-211", strings.Replace(payload, `"heads": {`, `"heads": {"stray": "`+join+`", `, 1), c, "missing", nil},
		{"missing-join-head", "LEGION-212", strings.Replace(payload, `"`+branch+`.join": "`+join+`", `, "", 1), c, "missing", nil},
		{"missing-dependency-head", "LEGION-213", payload, "", "missing", nil},
		{"wrong-archive-generation", "LEGION-214", strings.Replace(payload, `"generation": 1`, `"generation": 2`, 1), c, "missing", nil},
		{"wrong-archive-attempt", "LEGION-215", strings.Replace(payload, `"attempt": 1`, `"attempt": 2`, 1), c, "missing", nil},
		{"wrong-archive-task", "LEGION-216", strings.Replace(payload, `"task": "d"`, `"task": "a"`, 1), c, "missing", nil},
		{"ambiguous-archive", "LEGION-217", payload, c, "missing", nil},
		{"review-checkpoint", "LEGION-218", payload, c, "archived", map[string]string{"a": a, "c": c}},
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, query, args...); err != nil {
			t.Fatalf("seed the released checkpoint store: %v", err)
		}
	}
	queue := func(issue, checkpoint string) {
		t.Helper()
		exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('task_branch', $1, $2::jsonb, 1, now(), 'fixture interrupts after the archived checkpoint')`, issue, checkpoint)
	}
	for _, tc := range cases {
		exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $1, 'LEGION', 'Workflow', 'implementing', 1, 'in_progress', 'A', 1)`, tc.issue)
		exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ($1, 1, 1, 'owner', 'plan-artifact', 'architect', now())`, tc.issue)
		exec(`insert into run_retros (issue, generation, tree, started_at, task_attestations)
			values ($1, 1, $1, now(), true)`, tc.issue)
		exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position,
			step_wait, step_wait_since, join_attempt, branch, needs, passed_head)
			values ($1, 1, 'a', 1, 'Task a.', 'done', 'step', 1, '', null, 1, 'legion/' || $1 || '.a', '{}', $3),
			       ($1, 1, 'c', 1, 'Task c.', 'done', 'step', 1, '', null, 1, 'legion/' || $1 || '.c', '{}', $4),
			       ($1, 1, 'd', 1, 'Task d.', 'running', 'step', 1, 'join', now(), 1, $2, array['a', 'c'], '')`, tc.issue, branch, a, tc.cHead)
		role, stepType := "implementer", "implementation"
		if tc.name == "review-checkpoint" {
			role, stepType = "reviewer", "review"
		}
		exec(`insert into plan_steps (issue, generation, task, position, role, type)
			values ($1, 1, 'a', 1, 'implementer', 'implementation'),
			       ($1, 1, 'c', 1, 'implementer', 'implementation'),
			       ($1, 1, 'd', 1, $2, $3)`, tc.issue, role, stepType)
		queue(tc.issue, tc.checkpoint)
	}
	queue("LEGION-217", payload)

	migrateThrough(t, st, legacyPreparedJoinInputsVersion)
	var kept bool
	if err := st.Pool().QueryRow(ctx, `select payload = $1::jsonb from daemon_task_writes_removed
		where kind = 'task_branch' and issue = 'LEGION-208' and project = 'LEGION'`, payload).Scan(&kept); err != nil || !kept {
		t.Fatalf("the implementation task archive kept the exact released payload = %t (%v)", kept, err)
	}
	if err := st.Pool().QueryRow(ctx, `select payload = $1::jsonb from task_branch_rows_removed
		where kind = 'task_branch' and issue = 'LEGION-218' and project = 'LEGION'`, payload).Scan(&kept); err != nil || !kept {
		t.Fatalf("the review task archive kept the exact released payload = %t (%v)", kept, err)
	}
	for _, tc := range []struct{ issue, want string }{{"LEGION-208", "missing"}, {"LEGION-218", "contradictory"}} {
		var before string
		err := st.Pool().QueryRow(ctx, `select legacy_join_evidence from plan_tasks
			where issue = $1 and generation = 1 and task = 'd'`, tc.issue).Scan(&before)
		if err != nil || before != tc.want {
			t.Fatalf("the shipped migration recorded %s as %q (%v), want %q", tc.issue, before, err, tc.want)
		}
		t.Logf("the shipped migration recorded %s as %q with a byte-exact checkpoint payload", tc.issue, before)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("apply migrations after the shipped join migration: %v", err)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var outcome, wait, joinedHead string
			var attempt int
			var inputs map[string]string
			err := st.Pool().QueryRow(ctx, `select legacy_join_evidence, joined_inputs, step_wait, join_attempt, joined_head
				from plan_tasks where issue = $1 and generation = 1 and task = 'd'`, tc.issue).
				Scan(&outcome, &inputs, &wait, &attempt, &joinedHead)
			if err != nil || outcome != tc.outcome || !maps.Equal(inputs, tc.want) {
				t.Fatalf("archived checkpoint for %s: evidence %q and inputs %v (%v), want %q and %v", tc.issue, outcome, inputs, err, tc.outcome, tc.want)
			}
			if wait != "join" || attempt != 1 || joinedHead != "" {
				t.Fatalf("checkpoint for %s moved its join: wait %q attempt %d joined head %q", tc.issue, wait, attempt, joinedHead)
			}
		})
	}
}

func TestV34CommitKeyedJoinRefusesAConcurrentDependencyChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const (
		version  = 20261229092058
		issue    = "LEGION-208"
		headX    = "ce279cd8fa741135db294e30ea2dbce0ab2d2747"
		headY    = "67a166b2219c2d2e8e71096eff95b7e00892c024"
		newHeadX = "e5e9fa1ba31ecd1ae84f75caaa474f3a663f05f4"
		payload  = `{"task":"d","heads":{"legion/LEGION-208.d.join":"7925dd4758d77f08a958d85baca5399172dc2cad","67a166b2219c2d2e8e71096eff95b7e00892c024":"67a166b2219c2d2e8e71096eff95b7e00892c024","ce279cd8fa741135db294e30ea2dbce0ab2d2747":"ce279cd8fa741135db294e30ea2dbce0ab2d2747"},"attempt":1,"generation":1}`
	)
	dsn := emptyDatabase(t)
	st, err := OpenGated(ctx, dsn, pg.Gate{Project: "OTHER"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	migrateThrough(t, st, legionV34Newest)
	if _, err := st.PG().TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	setup, err := st.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = setup.Rollback(context.Background()) }()
	seed := func(sql string, args ...any) {
		t.Helper()
		if _, err := setup.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed a v34 checkpoint: %v", err)
		}
	}
	seed(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'LEGION', 'Workflow', 'implementing', 1, 'in_progress', 'A', 1)`, issue)
	seed(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 1, 'owner', 'plan-artifact', 'architect', now())`, issue)
	seed(`insert into run_retros (issue, generation, tree, started_at, task_attestations) values ($1, 1, $1, now(), true)`, issue)
	seed(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position,
		step_wait, step_wait_since, join_attempt, branch, needs, passed_head)
		values ($1, 1, 'x', 1, 'Task x.', 'done', 'step', 1, '', null, 1, 'legion/LEGION-208.x', '{}', $2),
		       ($1, 1, 'y', 1, 'Task y.', 'done', 'step', 1, '', null, 1, 'legion/LEGION-208.y', '{}', $3),
		       ($1, 1, 'd', 1, 'Task d.', 'running', 'step', 1, 'join', now(), 1, 'legion/LEGION-208.d', array['x', 'y'], '')`, issue, headX, headY)
	seed(`insert into plan_steps (issue, generation, task, position, role, type)
		values ($1, 1, 'x', 1, 'implementer', 'implementation'), ($1, 1, 'y', 1, 'implementer', 'implementation'),
		       ($1, 1, 'd', 1, 'implementer', 'implementation')`, issue)
	seed(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('task_branch', $1, $2::jsonb, 1, now(), 'fixture interrupts after the archived checkpoint')`, issue, payload)
	if err := setup.Commit(ctx); err != nil {
		t.Fatalf("commit the v34 checkpoint fixture: %v", err)
	}
	migrateThrough(t, st, version-1)
	all := migrationsThrough(t, version)
	migration := all[len(all)-1]
	if migration.Version != version {
		t.Fatalf("last embedded migration at the checkpoint = %d, want %d", migration.Version, version)
	}
	const target = `select legacy_join_evidence, joined_inputs from plan_tasks where issue = $1 and generation = 1 and task = 'd'`
	const archive = `select payload::text, payload = $2::jsonb from daemon_task_writes_removed
		where issue = $1 and project = 'LEGION' and kind = 'task_branch'`
	read := func(sql string, args []any, dest ...any) error {
		return TransactWith(ctx, st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, sql, args...).Scan(dest...)
		})
	}
	var evidence, archiveBefore string
	var inputs map[string]string
	var exact bool
	if err := read(target, []any{issue}, &evidence, &inputs); err != nil || evidence != "missing" || len(inputs) != 0 {
		t.Fatalf("the v34 checkpoint before conversion = %q %v (%v)", evidence, inputs, err)
	}
	if err := read(archive, []any{issue, payload}, &archiveBefore, &exact); err != nil || !exact {
		t.Fatalf("the archived v34 witness before conversion matches = %t (%v)", exact, err)
	}
	other, err := OpenGated(ctx, dsn, pg.Gate{Project: "LEGION"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	if _, err := other.PG().TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	writer, err := other.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	if err := pg.TakeLock(ctx, writer, pg.KeyEngine, "tree/"+issue); err != nil {
		t.Fatal(err)
	}
	var locked string
	if err := writer.QueryRow(ctx, `select task from plan_tasks where issue = $1 and generation = 1 and task = 'd' for update`, issue).Scan(&locked); err != nil || locked != "d" {
		t.Fatalf("lock the waiting task at the conversion write = %q (%v)", locked, err)
	}
	writerPID := int32(writer.Conn().PgConn().PID())
	type result struct {
		ran bool
		err error
	}
	finished := make(chan result, 1)
	go func() {
		ran, err := st.apply(ctx, migration)
		finished <- result{ran, err}
	}()
	var migrationPID int32
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the conversion backend to reach the waiting task's row lock", func() bool {
		select {
		case got := <-finished:
			t.Fatalf("conversion ended before reaching the row barrier: ran %t, %v", got.ran, got.err)
		default:
		}
		err := writer.QueryRow(ctx, `select w.pid from pg_locks w
			where w.locktype = 'transactionid' and not w.granted and $1 = any(pg_blocking_pids(w.pid))
			  and exists (select from pg_locks s where s.pid = w.pid and s.granted and s.locktype = 'advisory'
			    and s.classid = 0 and s.objid = 1208001 and s.objsubid = 1)
			  and exists (select from pg_locks p where p.pid = w.pid and p.granted and p.relation = 'plan_tasks'::regclass)`, writerPID).Scan(&migrationPID)
		if err == pgx.ErrNoRows {
			return false
		}
		if err != nil {
			t.Fatalf("read the conversion's exact lock wait: %v", err)
		}
		return true
	})
	t.Logf("conversion backend %d waits at plan_tasks on live project writer %d before the dependency changes", migrationPID, writerPID)
	if err := record.NewStore().SetPassedHead(ctx, writer, issue, 1, "x", newHeadX); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the conversion after the project writer commits", finished); !got.ran || got.err != nil {
		t.Fatalf("apply the commit-keyed migration: ran %t, %v", got.ran, got.err)
	}
	var passed, archiveAfter string
	if err := read(`select passed_head from plan_tasks where issue = $1 and generation = 1 and task = 'x'`, []any{issue}, &passed); err != nil || passed != newHeadX {
		t.Fatalf("the other project's dependency write persisted = %q (%v), want %q", passed, err, newHeadX)
	}
	if err := read(archive, []any{issue, payload}, &archiveAfter, &exact); err != nil || !exact || archiveAfter != archiveBefore {
		t.Fatalf("the archived v34 witness survived the conversion = %t (%v)", exact && archiveAfter == archiveBefore, err)
	}
	if err := read(target, []any{issue}, &evidence, &inputs); err != nil {
		t.Fatalf("read the waiting task after both commits: %v", err)
	}
	if evidence != "missing" || len(inputs) != 0 {
		t.Fatalf("stale v34 join witness converted: persisted legacy_join_evidence=%q joined_inputs=%v after dependency x advanced to %s", evidence, inputs, passed)
	}
}
