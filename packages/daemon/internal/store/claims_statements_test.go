package store

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const planSeed = `update issues set generation = 1 where key in ('LEGION-5', 'LEGION-9', 'LEGION-41');
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
	('LEGION-44', 'LEGION-5', 'legion', 'a child that left the workflow done', 'done', 1, 'done', '000044', 0),
	('LEGION-45', 'LEGION-5', 'legion', 'a child whose pod is released', 'implementing', 1, 'in_progress', '000045', 0),
	('LEGION-46', 'LEGION-9', 'legion', 'a second child that left the workflow done', 'done', 1, 'done', '000046', 0),
	('LEGION-47', 'LEGION-9', 'legion', 'a second child whose claims stopped', 'implementing', 1, 'in_progress', '000047', 0);
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
	('legion-legion-legion-44-implementer', 'legion', 'LEGION-5', 'LEGION-44', 'implementer', 1, 'ses-44a', '', 'queued', 0, 0, 0, 0),
	('legion-legion-legion-44-tester', 'legion', 'LEGION-5', 'LEGION-44', 'tester', 1, 'ses-44b', '', 'queued', 0, 0, 0, 0),
	('legion-legion-legion-45-implementer', 'legion', 'LEGION-5', 'LEGION-45', 'implementer', 1, 'ses-45a', '', 'queued', 0, 0, 0, 0),
	('legion-legion-legion-45-reviewer', 'legion', 'LEGION-5', 'LEGION-45', 'reviewer', 1, 'ses-45b', '', 'queued', 0, 0, 0, 0),
	('legion-legion-legion-46-implementer', 'legion', 'LEGION-9', 'LEGION-46', 'implementer', 1, 'ses-46a', '', 'queued', 0, 0, 0, 0),
	('legion-legion-legion-47-implementer', 'legion', 'LEGION-9', 'LEGION-47', 'implementer', 1, 'ses-47a', '', 'failed', 0, 0, 0, 0);
with paused as (insert into project_pauses (project, began_at, by_kind, reason)
	values ('LEGION', now(), 'operator', 'the plan rows') returning id, project, began_at)
insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as)
	select paused.id, paused.project, c.token, c.issue, c.role, paused.began_at, paused.began_at, 'stopped'
	from paused join claims c on c.issue = 'LEGION-45' and c.project = lower(paused.project);
insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, confirmed_at) values
	('legion-legion-legion-7-implementer', 'delivery-kept', 'the task', now(), now());
insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values
	('LEGION-41', 1, 1, 'owner', 'doc-legion-41', 'legion-legion-legion-41-architect', now());
insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, progress, step_wait, step_wait_since) values
	('LEGION-41', 1, 'a', 1, 'Build the part.', 'running', 'step', row(1, '{}'::integer[], 0), '', null),
	('LEGION-41', 1, 'b', 1, 'Test the part.', 'running', 'step', row(1, '{}'::integer[], 0), 'agent', now()),
	('LEGION-41', 1, 'c', 1, 'Ship the part.', 'running', 'step', row(1, '{}'::integer[], 0), '', null);
insert into retained_task_roles (issue, generation, task, member, role, type, agent_key, agent) values
	('LEGION-41', 1, 'a', row(1, false), 'implementer', 'implementation', 'impl', 'implementer'),
	('LEGION-41', 1, 'a', row(2, false), 'acceptance', 'review', 'owner', ''),
	('LEGION-41', 1, 'b', row(1, false), 'implementer', 'implementation', 'impl', 'implementer'),
	('LEGION-41', 1, 'b', row(2, false), 'acceptance', 'review', 'owner', ''),
	('LEGION-41', 1, 'c', row(1, false), 'implementer', 'implementation', '', 'implementer-2'),
	('LEGION-41', 1, 'c', row(2, false), 'acceptance', 'review', 'owner', '');
insert into plan_key_names (issue, name, agent_key, generation) values ('LEGION-41', 'implementer', 'impl', 1);
insert into step_starts (issue, generation, task, kind, attempt.place, attempt.starts, claim, started_at, run, record, entry, branch, role)
	select 'LEGION-41', 1, r.task, 'step', 1, 1, 'legion-legion-legion-41-' || r.agent, timestamptz '2026-12-09T10:00:00Z', 'open',
		jsonb_build_object('task', r.task, 'kind', 'step', 'step', 1, 'generation', 1), 0, 'legion/LEGION-41',
		step_run_role('LEGION-41', 1, r.task, 'step', 1)
	from (values ('a', 'implementer'), ('c', 'implementer-2')) r (task, agent);
analyze claims;
analyze issues;
analyze issue_plans;
analyze plan_tasks;
analyze retained_task_roles`

const (
	planLive       = pgplan.FixtureLive + 3
	planTreeLive   = 22
	planTreeClaims = planTreeLive + 2
	planProbed     = 210
)

const (
	planToken = claim.Token("legion-legion-legion-7-implementer")
	planIssue = "LEGION-7"
	planTree  = "LEGION-5"
)

type planFixture struct {
	st    *Store
	meter *pgplan.Meter
}

func seedDatabase(t *testing.T, dsn string, seeds ...string) {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("open the database to seed: %v", err)
	}
	defer pool.Close()
	for _, seed := range seeds {
		if _, err := pool.Exec(ctx, seed); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
}

func meteredStore(t *testing.T, dsn string, tracer pgx.QueryTracer) *Store {
	t.Helper()
	config, err := pg.PoolConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns, config.MinConns = 1, 0
	config.ConnConfig.Tracer = tracer
	raw, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(raw.Close)
	metered := &Store{pool: NewPool(raw)}
	metered.pool.UseProject(testProject)
	return metered
}

func newPlanFixture(t *testing.T, seeds ...string) *planFixture {
	t.Helper()
	dsn := migratedStoreTemplate.Clone(t, "legion_store_plan")
	seedDatabase(t, dsn, seeds...)
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	pgplan.Seal(t, pool, "claims")
	pool.Close()
	meter := pgplan.New(t, "claims")
	return &planFixture{st: meteredStore(t, dsn, meter), meter: meter}
}

func newWriteFixture(t *testing.T, seeds ...string) *planFixture {
	t.Helper()
	template := migratedStoreTemplate.Clone(t, "legion_store_plan_writes")
	seedDatabase(t, template, seeds...)
	roomy(t, template)
	return onCopiesOf(t, template)
}

func newRetireFixture(t *testing.T) *planFixture {
	t.Helper()
	template := migratedStoreTemplate.Clone(t, "legion_store_plan_writes")
	seedDatabase(t, template, pgplan.ClaimsFixture)
	holdTransaction(t, emptyDatabase(t), "select pg_current_xact_id()")
	release := holdTransaction(t, template, "select pg_current_snapshot()")
	seedDatabase(t, template, retireSeed)
	roomy(t, template)
	if kept, rewritten := keptClaimVersions(t, template); rewritten == 0 || kept != rewritten {
		t.Fatalf("the template keeps %d replaced versions of claims after Roomy, and LEGION-7 has %d claims; want one replaced version "+
			"of each of LEGION-7's claims, and at least one claim: the held transactions did not keep what retireSeed replaced", kept, rewritten)
	}
	release()
	return onCopiesOf(t, template)
}

func roomy(t *testing.T, template string) {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), template)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	pgplan.Roomy(t, pool, "claims")
}

func holdTransaction(t *testing.T, dsn, statement string) func() {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		pool.Close()
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() {
		_ = tx.Rollback(ctx)
		pool.Close()
	})
	t.Cleanup(release)
	if _, err := tx.Exec(ctx, statement); err != nil {
		t.Fatalf("%s in the held transaction: %v", statement, err)
	}
	return release
}

func keptClaimVersions(t *testing.T, dsn string) (kept, rewritten int64) {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := pool.QueryRow(context.Background(), `select pg_stat_get_dead_tuples('claims'::regclass),
		(select count(*) from claims where issue = 'LEGION-7')`).Scan(&kept, &rewritten); err != nil {
		t.Fatalf("read the dead versions of claims: %v", err)
	}
	return kept, rewritten
}

func onCopiesOf(t *testing.T, template string) *planFixture {
	t.Helper()
	meter := pgplan.New(t, "claims", writesOnCopiesOf(template))
	return &planFixture{st: meteredStore(t, vacuumedCopy(t, template), meter), meter: meter}
}

func writesOnCopiesOf(template string) pgplan.Option {
	return pgplan.WritesOn(func(tb testing.TB) *pgxpool.Pool {
		config, err := pg.PoolConfig(vacuumedCopy(tb, template))
		if err != nil {
			tb.Fatal(err)
		}
		pool, err := pgxpool.NewWithConfig(context.Background(), config)
		if err != nil {
			tb.Fatal(err)
		}
		tb.Cleanup(pool.Close)
		return pool
	})
}

func vacuumedCopy(tb testing.TB, template string) string {
	tb.Helper()
	copied := pgplan.Copy(tb, template)
	pool, err := pgxpool.New(context.Background(), copied)
	if err != nil {
		tb.Fatal(err)
	}
	defer pool.Close()
	ctx := testwait.Context(tb)
	var kept int64
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
		if _, err := pool.Exec(ctx, "vacuum (index_cleanup on) claims"); err != nil {
			tb.Fatalf("vacuum claims in the copy of the template: %v", err)
		}
		if err := pool.QueryRow(ctx, "select pg_stat_get_dead_tuples('claims'::regclass)").Scan(&kept); err != nil {
			tb.Fatalf("read the replaced versions of claims that the vacuum kept: %v", err)
		}
		return kept == 0
	}) {
		tb.Fatalf("the copy of the template keeps %d replaced versions of claims after 30 s of vacuums", kept)
	}
	return copied
}

func (f *planFixture) inTx(ctx context.Context, body func(ctx context.Context, tx pgx.Tx) error) error {
	return Transact(ctx, f.st.pool, body)
}

type planBound struct {
	pgplan.Bound
	claimsMayBePruned     bool
	independentScanBounds bool
}

type planRow struct {
	keys   []string
	call   func(ctx context.Context, f *planFixture) error
	bounds []planBound
}

func one(key string, bound pgplan.Bound, call func(ctx context.Context, f *planFixture) error) planRow {
	return planRow{keys: []string{key}, call: call, bounds: []planBound{{Bound: bound}}}
}

func scans(s ...pgplan.Scan) pgplan.Bound { return pgplan.Bound{Scans: s} }
func byTokenScan() pgplan.Scan {
	return pgplan.Scan{Index: "claims_pkey", Key: []string{"token"}, Rows: 1}
}
func byIssueScan(rows int64) pgplan.Scan {
	return pgplan.Scan{Index: "claims_issue", Key: []string{"issue", "project"}, Rows: rows}
}

func byTreeScan(rows int64) pgplan.Scan {
	return pgplan.Scan{Index: "claims_tree", Key: []string{"tree"}, Rows: rows}
}
func byToken() pgplan.Bound           { return scans(byTokenScan()) }
func byIssue(rows int64) pgplan.Bound { return scans(byIssueScan(rows)) }

func byAgentTokens(n int64) pgplan.Bound {
	scan := byTokenScan()
	scan.Rows = n
	return scans(scan)
}

func liveOf(rows int64) pgplan.Bound {
	return scans(pgplan.Scan{Index: "claims_live", Key: []string{"project"}, Rows: rows})
}
func bySession(rows int64) pgplan.Scan {
	return pgplan.Scan{Index: "claims_session", Key: []string{"md5(session)"}, Rows: rows}
}
func byProject(rows int64) pgplan.Bound {
	return scans(pgplan.Scan{Index: "claims_project", Key: []string{"project"}, Rows: rows})
}

func runPlanRows(t *testing.T, f *planFixture, rows []planRow) []string {
	t.Helper()
	var keys []string
	for _, row := range rows {
		keys = append(keys, row.keys...)
		t.Run(strings.Join(row.keys, ", "), func(t *testing.T) {
			ctx := context.Background()
			f.meter.Reset()
			if err := row.call(ctx, f); err != nil {
				t.Fatalf("the store call: %v", err)
			}
			statements := f.meter.Statements()
			if len(statements) != len(row.bounds) {
				var sent []string
				for _, s := range statements {
					sent = append(sent, s.SQL)
				}
				t.Fatalf("the call sent %d statements that read claims, want %d (%v):\n%s",
					len(statements), len(row.bounds), row.keys, strings.Join(sent, "\n---\n"))
			}
			for i, statement := range statements {
				key := row.keys[min(i, len(row.keys)-1)]
				pgplan.Require(t, key, statement, "claims", row.bounds[i].Bound)
				if row.bounds[i].independentScanBounds {
					for _, measured := range statement.Measured {
						requireIndependentClaimScans(t, key, measured, row.bounds[i].Scans)
					}
				}
				if row.bounds[i].SeqRows == 0 && len(row.bounds[i].Scans) > 0 {
					for _, measured := range statement.Measured {
						if len(pgplan.IndexScans(t, measured.Plan, "claims")) == 0 {
							if row.bounds[i].claimsMayBePruned &&
								!slices.ContainsFunc(pgplan.Nodes(t, measured.Plan), func(node pgplan.Node) bool {
									return node.Relation == "claims"
								}) {
								t.Logf("%s: %s plan eliminates the claims subquery", key, measured.Form)
								continue
							}
							t.Errorf("%s: %s plan has no claims index scan", key, measured.Form)
						}
					}
				}
			}
		})
	}
	return keys
}

func requireIndependentClaimScans(t *testing.T, key string, measured pgplan.Measurement, bounds []pgplan.Scan) {
	t.Helper()
	scans := pgplan.IndexScans(t, measured.Plan, "claims")
	for _, bound := range bounds {
		var read float64
		var found bool
		for _, scan := range scans {
			if scan.Index == bound.Index && scan.Loops > 0 {
				found = true
				read += scan.Loops * (scan.Rows + scan.RowsRemovedByFilter + scan.RowsRemovedByIndexRecheck)
			}
		}
		if !found || read > float64(bound.Rows) {
			t.Errorf("%s: %s plan read %g rows through %s (present: %t); want that scan present and at most %d rows\n%s",
				key, measured.Form, read, bound.Index, found, bound.Rows, pgplan.Outline(t, measured.Plan))
		}
	}
}

type inventoryLine struct {
	key  string
	kind string
}

func readInventory(t *testing.T) []inventoryLine {
	t.Helper()
	file, err := os.Open("testdata/claims-statements.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var lines []inventoryLine
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) != 4 {
			t.Fatalf("invalid claims plan row %q", scanner.Text())
		}
		lines = append(lines, inventoryLine{key: strings.Join(fields[:3], " "), kind: fields[3]})
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

func storeInventory(t *testing.T) []string {
	t.Helper()
	var keys []string
	for _, line := range readInventory(t) {
		if strings.HasPrefix(line.key, "internal/store ") && line.kind != "migration" && line.kind != "index-build" {
			keys = append(keys, line.key)
		}
	}
	return keys
}

func TestEveryStoreStatementThatReadsClaimsUsesItsIndex(t *testing.T) {
	t.Parallel()
	var keys []string
	t.Run("the fixture", func(t *testing.T) {
		keys = append(keys, runPlanRows(t, newPlanFixture(t, pgplan.ClaimsFixture, planSeed), fixtureRows())...)
	})
	t.Run("the project fixture", func(t *testing.T) {
		keys = append(keys, runPlanRows(t, newPlanFixture(t, pgplan.ProjectFixture), projectRows())...)
	})
	t.Run("the writes", func(t *testing.T) {
		keys = append(keys, runPlanRows(t, newWriteFixture(t, pgplan.ClaimsFixture, planSeed), writeRows())...)
	})
	t.Run("the launches", func(t *testing.T) {
		keys = append(keys, runPlanRows(t, newPlanFixture(t, pgplan.ClaimsFixture, planSeed, launchSeed), launchReplayRows())...)
	})
	// The close needs a seed of its own: planSeed pauses the project, and a paused project's bundles retire nothing.
	t.Run("the boot's retirement", func(t *testing.T) {
		keys = append(keys, runPlanRows(t, newRetireFixture(t), retireRows())...)
	})
	t.Run("the boot's move of task claims", func(t *testing.T) {
		keys = append(keys, runPlanRows(t, newWriteFixture(t, pgplan.ClaimsFixture, taskTreeSeed), taskTreeRows())...)
	})
	if t.Failed() {
		return
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	if want := storeInventory(t); !slices.Equal(keys, want) {
		t.Errorf("the plan rows hold the lines\n%v\nwant the inventory's internal/store lines\n%v", keys, want)
	}
}

type afterEachQuery struct {
	*pgplan.Meter
	after func(ctx context.Context, conn *pgx.Conn, sql string)
}

type afterEachQueryKey struct{}

// meterExplain tells whether sql is one of the meter's EXPLAINs of a statement's custom form: its plan-only EXPLAIN,
// which fills the plan cache, or one of its measured runs, an EXPLAIN ANALYZE.
func meterExplain(sql string) (plan, run bool) {
	if !strings.HasPrefix(sql, "explain ") || !strings.HasSuffix(sql, "_custom") {
		return false, false
	}
	run = strings.HasPrefix(sql, "explain (analyze")
	return !run, run
}

func (a afterEachQuery) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(a.Meter.TraceQueryStart(ctx, conn, data), afterEachQueryKey{}, data.SQL)
}

func (a afterEachQuery) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	a.Meter.TraceQueryEnd(ctx, conn, data)
	if sql, ok := ctx.Value(afterEachQueryKey{}).(string); ok && data.Err == nil {
		a.after(ctx, conn, sql)
	}
}

// Autovacuum's vacuum of issues, which the fixture fills, can end between the meter's plan of a statement and that
// statement's measured run, and PostgreSQL then plans the statement again inside the run. The test ends a vacuum of
// issues at that point, and turns autovacuum off on issues so that no other vacuum of issues lands elsewhere in it.
func TestTheClaimsIndexCheckMeasuresAgainARunThatAVacuumMadePlanAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := migratedStoreTemplate.Clone(t, "legion_store_plan")
	seedDatabase(t, dsn, pgplan.ClaimsFixture, planSeed, "alter table issues set (autovacuum_enabled = false)")
	sealer, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	pgplan.Seal(t, sealer, "claims")
	sealer.Close()
	meter := pgplan.New(t, "claims")
	vacuumed, measuredRuns := false, 0
	st := meteredStore(t, dsn, afterEachQuery{Meter: meter, after: func(ctx context.Context, _ *pgx.Conn, sql string) {
		plan, run := meterExplain(sql)
		switch {
		case run:
			measuredRuns++
		case plan && !vacuumed:
			vacuumed = true
			other, err := pgxpool.New(ctx, dsn)
			if err != nil {
				t.Errorf("open the vacuum's connection: %v", err)
				return
			}
			defer other.Close()
			if _, err := other.Exec(ctx, "vacuum issues"); err != nil {
				t.Errorf("vacuum issues: %v", err)
			}
		}
	}})
	if _, err := st.LeftPods(ctx, "legion", "legion", []string{"done"}); err != nil {
		t.Fatal(err)
	}
	if !vacuumed {
		t.Fatal("the meter sent no plan of a custom form, so nothing vacuumed issues")
	}
	statements := meter.Statements()
	if len(statements) != 1 {
		t.Fatalf("LeftPods sent %d statements that read claims, want one", len(statements))
	}
	pgplan.Require(t, "internal/store Store.LeftPods 1", statements[0], "claims", byIssue(planProbed))
	if measuredRuns != 2 {
		t.Errorf("the meter ran the custom form's measured run %d times, want 2: one that the vacuum made plan again, then one of the plan that it cached",
			measuredRuns)
	}
}

// measureAfterAPlanDrop sends queueLeftIssues, on a fresh copy of template, and returns the meter's measurement of its
// custom form with the number of measured runs that the meter sent for that form. With drop, the connection drops its
// cached plans right after the meter's plan-only EXPLAIN of the custom form, so that PostgreSQL plans the statement
// again in the first measured run.
func measureAfterAPlanDrop(t *testing.T, template string, drop bool) (pgplan.Measurement, int) {
	t.Helper()
	ctx := context.Background()
	meter := pgplan.New(t, "claims")
	dropped, measuredRuns := false, 0
	st := meteredStore(t, pgplan.Copy(t, template), afterEachQuery{Meter: meter, after: func(ctx context.Context, conn *pgx.Conn, sql string) {
		plan, run := meterExplain(sql)
		switch {
		case run:
			measuredRuns++
		case plan && drop && !dropped:
			dropped = true
			if _, err := conn.Exec(ctx, "discard plans", pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Errorf("discard plans: %v", err)
			}
		}
	}})
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, queueLeftIssues, "legion", []string{"done"}, "legion")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if drop && !dropped {
		t.Fatal("the meter sent no plan of a custom form, so nothing dropped its plan")
	}
	statements := meter.Statements()
	if len(statements) != 1 {
		t.Fatalf("the call sent %d statements that read claims, want one", len(statements))
	}
	for _, measured := range statements[0].Measured {
		if measured.Form == pgplan.Custom {
			return measured, measuredRuns
		}
	}
	t.Fatal("the meter measured no custom form of the statement")
	return pgplan.Measurement{}, 0
}

// queueLeftIssues queues an issue suspension for each issue of a project that left the workflow done and holds claims.
// It reads claims in a semi-join on c.issue = i.key, as Store.LeftPods' statement does, and planning it searches
// claims_issue once. Its outbox rows set off no trigger.
const queueLeftIssues = `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
select 'issue_suspend', i.key, jsonb_build_object('tree', i.tree, 'generation', 0, 'treeGeneration', 0), 0, now(), ''
from issues i
where i.project = $1 and i.key <> i.tree and i.phase = 'done' and i.status = any($2)
	and exists (select 1 from claims c where c.issue = i.key and c.project = $3)
	and not exists (select 1 from outbox o where o.issue = i.key and o.kind = 'issue_suspend')`

// insertedRows is the number of rows that a measured run of an insert passed to its ModifyTable node.
func insertedRows(t *testing.T, measured pgplan.Measurement) float64 {
	t.Helper()
	nodes := pgplan.Nodes(t, measured.Plan)
	for i, node := range nodes {
		if node.Type != "ModifyTable" || node.Operation != "Insert" {
			continue
		}
		var rows float64
		for _, child := range nodes {
			if child.Parent == i && child.SubplanName == "" {
				rows += child.Rows * max(1, child.Loops)
			}
		}
		return rows
	}
	t.Fatal("the measured plan holds no insert")
	return 0
}

// A statement that reads claims and writes outbox, planned again in its measured run, is measured again after a
// rollback, and that run must find the rows that the first run found, not the rows that the first run wrote: without
// the rollback, the first run's suspensions would leave the next run no issue to suspend. The test compares the rows
// that the measured run inserted, and its counts of claims, after a drop of its plan with those of a run whose plan
// nothing dropped, each on its own copy of one template. The inserted rows show a missing rollback whatever the plan;
// the counts of claims show it only when the plan reads outbox before it reads claims. Autovacuum is off on the
// template's claims, issues and outbox, so that the two copies hold the same pages.
func TestTheClaimsIndexCheckMeasuresAgainAWriteThatPlannedAgainOnTheRowsItFirstFound(t *testing.T) {
	t.Parallel()
	template := migratedStoreTemplate.Clone(t, "legion_store_plan_writes")
	seedDatabase(t, template, pgplan.ClaimsFixture, planSeed, `alter table claims set (autovacuum_enabled = false);
alter table issues set (autovacuum_enabled = false);
alter table outbox set (autovacuum_enabled = false)`)
	sealer, err := pgxpool.New(context.Background(), template)
	if err != nil {
		t.Fatal(err)
	}
	pgplan.Seal(t, sealer, "claims")
	sealer.Close()
	reused, reusedRuns := measureAfterAPlanDrop(t, template, false)
	again, againRuns := measureAfterAPlanDrop(t, template, true)
	if reusedRuns != 1 || againRuns != 2 {
		t.Fatalf("the meter sent %d measured runs of the custom form with the plan that it cached, and %d after a drop of that plan; want 1, then 2: one that PostgreSQL planned again, then one of the plan that it cached",
			reusedRuns, againRuns)
	}
	if reused.RowsRead == 0 {
		t.Fatal("the measured run read no rows of claims, so its counts cannot show which rows it found")
	}
	reusedRows, againRows := insertedRows(t, reused), insertedRows(t, again)
	if reusedRows == 0 {
		t.Fatal("the measured run inserted no row, so it cannot show whether the next run found the rows that the first run found")
	}
	if againRows != reusedRows {
		t.Errorf("after a drop of its plan, the meter's measured run inserted %v rows; want the %v of the run whose plan it cached",
			againRows, reusedRows)
	}
	if again.RowsRead != reused.RowsRead || again.HeapRowsFetched != reused.HeapRowsFetched {
		t.Errorf("after a drop of its plan, the meter measured %d rows read and %d heap rows fetched of claims; want the %d and %d of the run whose plan it cached",
			again.RowsRead, again.HeapRowsFetched, reused.RowsRead, reused.HeapRowsFetched)
	}
}

// The meter's refusal of a run whose index searches of claims differ from its plan's while its planning read no shared
// block, and its refusal of a statement whose 3 runs each differ so while each run's planning read shared blocks.
const (
	refusedSearchOutsideThePlan = "its planning read no shared block, so no planning searched an index"
	refusedEveryRunPlannedAgain = "a number of times that differs from their plans' in each of 3 runs, and each run's planning read shared blocks"
)

// meterRefusals takes the errors that a meter reports to its test, and fails nothing, so that a test can require them.
type meterRefusals struct {
	testing.TB
	mu   sync.Mutex
	errs []string
}

func (r *meterRefusals) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func (r *meterRefusals) reported() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.errs)
}

// explainRuns counts the meter's measured runs, its EXPLAIN ANALYZEs, on a connection.
type explainRuns struct{ n *int }

func (e explainRuns) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "explain (analyze") {
		*e.n++
	}
	return ctx
}

func (explainRuns) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A run that searches an index of claims outside its plan's nodes, while its planning read no shared block, is refused
// at once, in its first run: no planning searched an index, so the search came from the execution. Here a function in
// the statement's filter reads claims by token, and no node of the statement's plan shows that read.
func TestTheClaimsIndexCheckRefusesAtOnceASearchOutsideThePlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := migratedStoreTemplate.Clone(t, "legion_store_plan")
	seedDatabase(t, dsn, pgplan.ClaimsFixture, planSeed, `create function hidden_claims_read() returns bigint language plpgsql stable as $$
	begin
		return (select count(*) from claims where token = 'legion-legion-legion-7-implementer');
	end $$`)
	sealer, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	pgplan.Seal(t, sealer, "claims")
	sealer.Close()
	config, err := pg.PoolConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	runs := 0
	config.ConnConfig.Tracer = explainRuns{n: &runs}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	meter := pgplan.New(t, "claims")
	statement := &pgplan.Statement{
		SQL:  "select token from claims where token = $1 and hidden_claims_read() >= 0",
		Args: []any{"legion-legion-legion-5-implementer"},
	}
	for _, form := range []pgplan.Form{pgplan.Generic, pgplan.Custom} {
		runs = 0
		_, err := meter.MeasureWith(ctx, pool, statement, form, nil)
		if err == nil || !strings.Contains(err.Error(), refusedSearchOutsideThePlan) {
			t.Errorf("the %s form's measurement returned %v; want the refusal of a search outside the plan", form, err)
		}
		if runs != 1 {
			t.Errorf("the meter ran the %s form's measured run %d times; want 1, then the refusal", form, runs)
		}
	}
}

// A statement that PostgreSQL plans again in each measured run is refused after the meter's third run: no run's counts
// are its execution's alone. The connection drops its cached plans after the meter's plan-only EXPLAIN of
// Store.LeftPods' custom form and after each of its first four measured runs, so a meter that measured past its third
// run would measure a sixth run, of a plan that nothing dropped, and refuse nothing.
func TestTheClaimsIndexCheckRefusesAStatementPlannedAgainInEachOfItsRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := migratedStoreTemplate.Clone(t, "legion_store_plan")
	seedDatabase(t, dsn, pgplan.ClaimsFixture, planSeed)
	sealer, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	pgplan.Seal(t, sealer, "claims")
	sealer.Close()
	recorded := &meterRefusals{TB: t}
	meter := pgplan.New(recorded, "claims")
	measuredRuns := 0
	st := meteredStore(t, dsn, afterEachQuery{Meter: meter, after: func(ctx context.Context, conn *pgx.Conn, sql string) {
		plan, run := meterExplain(sql)
		if run {
			measuredRuns++
		}
		if (plan || run) && measuredRuns < 5 {
			if _, err := conn.Exec(ctx, "discard plans", pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Errorf("discard plans: %v", err)
			}
		}
	}})
	if _, err := st.LeftPods(ctx, "legion", "legion", []string{"done"}); err != nil {
		t.Fatal(err)
	}
	errs := recorded.reported()
	if len(errs) != 1 || !strings.Contains(errs[0], refusedEveryRunPlannedAgain) {
		t.Errorf("the meter reported %d errors:\n%s\nwant one: the refusal of a statement planned again in each of its runs", len(errs), strings.Join(errs, "\n"))
	}
	if measuredRuns != 3 {
		t.Errorf("the meter ran the custom form's measured run %d times; want 3, then the refusal", measuredRuns)
	}
}

// insertAgainClaims writes a tester claim for each issue of a project that left the workflow done and holds claims. It
// reads claims in a semi-join on c.issue = i.key, as queueLeftIssues does, so that planning it searches claims_issue, and
// it searches claims for the token of each claim that it writes, so that a run after a rollback of its rows can find
// the index entries of those rows.
const insertAgainClaims = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select 'again-' || i.key, i.project, i.tree, i.key, 'tester', i.generation, 'ses-again-' || i.key, '', 'queued', 0, 0, 0, 0
from issues i
where i.project = $1 and i.key <> i.tree and i.phase = 'done' and i.status = any($2)
	and exists (select 1 from claims c where c.issue = i.key and c.project = $3)
	and not exists (select 1 from claims d where d.token = 'again-' || i.key)`

// The meter's refusal of a write of claims whose run on each of 3 copies of the database differs from its plan while
// its planning read shared blocks.
const refusedEveryCopyPlannedAgain = "in each of 3 runs, each on a new copy of the database, and each run's planning read shared blocks"

// afterEachSent calls itself with the SQL of each query that its connection sent without an error.
type afterEachSent func(ctx context.Context, conn *pgx.Conn, sql string)

func (a afterEachSent) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, afterEachQueryKey{}, data.SQL)
}

func (a afterEachSent) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if sql, ok := ctx.Value(afterEachQueryKey{}).(string); ok && data.Err == nil {
		a(ctx, conn, sql)
	}
}

// claimsWriteTemplate is a template database for measured writes of claims: the plan fixture, with room in the pages of
// claims, and with autovacuum off on claims and issues so that each copy of it holds the same pages.
func claimsWriteTemplate(t *testing.T) string {
	t.Helper()
	template := migratedStoreTemplate.Clone(t, "legion_store_plan_writes")
	seedDatabase(t, template, pgplan.ClaimsFixture, planSeed, `alter table claims set (autovacuum_enabled = false);
alter table issues set (autovacuum_enabled = false)`)
	pool, err := pgxpool.New(context.Background(), template)
	if err != nil {
		t.Fatal(err)
	}
	pgplan.Roomy(t, pool, "claims")
	pool.Close()
	return template
}

// writeOfClaims is what the meter did with insertAgainClaims: its measurement of the custom form, if it accepted one,
// the copies of the database that it opened, and the copies whose plan of the custom form the test dropped.
type writeOfClaims struct {
	custom          pgplan.Measurement
	measured        bool
	copies, dropped int
}

// measureAWriteOfClaims sends insertAgainClaims, on a fresh copy of template, to a meter that reports to meterTB and
// measures each form of a write on a copy of template of its own. In each of the first drops copies on which the meter
// sends a plan-only EXPLAIN of the custom form, the copy drops its cached plans right after that EXPLAIN, so that
// PostgreSQL plans the statement again in the copy's first measured run.
func measureAWriteOfClaims(t *testing.T, meterTB testing.TB, template string, drops int) writeOfClaims {
	t.Helper()
	ctx := context.Background()
	var write writeOfClaims
	meter := pgplan.New(meterTB, "claims", pgplan.WritesOn(func(tb testing.TB) *pgxpool.Pool {
		write.copies++
		config, err := pg.PoolConfig(pgplan.Copy(tb, template))
		if err != nil {
			tb.Fatal(err)
		}
		config.ConnConfig.Tracer = afterEachSent(func(ctx context.Context, conn *pgx.Conn, sql string) {
			if plan, _ := meterExplain(sql); plan && write.dropped < drops {
				write.dropped++
				if _, err := conn.Exec(ctx, "discard plans", pgx.QueryExecModeSimpleProtocol); err != nil {
					t.Errorf("discard plans: %v", err)
				}
			}
		})
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			tb.Fatal(err)
		}
		tb.Cleanup(pool.Close)
		return pool
	}))
	st := meteredStore(t, pgplan.Copy(t, template), meter)
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, insertAgainClaims, "legion", []string{"done"}, "legion")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	statements := meter.Statements()
	if len(statements) != 1 {
		t.Fatalf("the call sent %d statements that read claims, want one", len(statements))
	}
	for _, measured := range statements[0].Measured {
		if measured.Form == pgplan.Custom {
			write.custom, write.measured = measured, true
		}
	}
	return write
}

// A write of claims that PostgreSQL planned again in its measured run is measured again on a new copy of the database,
// not after a rollback on the same copy: the rollback hides the rows that the run wrote but leaves their index entries,
// and the next run's search of claims for the token of each claim that it writes finds those entries. The test compares
// the counts of a measurement whose plan the copy dropped with those of one whose plan nothing dropped, each on copies
// of one template, and requires the one copy more.
func TestTheClaimsIndexCheckMeasuresAgainOnANewCopyAWriteOfClaimsThatPlannedAgain(t *testing.T) {
	t.Parallel()
	template := claimsWriteTemplate(t)
	reused := measureAWriteOfClaims(t, t, template, 0)
	again := measureAWriteOfClaims(t, t, template, 1)
	if !reused.measured || !again.measured {
		t.Fatal("the meter measured no custom form of the write")
	}
	if again.dropped != 1 {
		t.Fatal("the meter sent no plan of a custom form, so nothing dropped its plan")
	}
	if again.copies != reused.copies+1 {
		t.Errorf("the meter opened %d copies of the database with the plan that it cached, and %d after a drop of that plan; want one more: a new copy for the run after the one that PostgreSQL planned again",
			reused.copies, again.copies)
	}
	if reused.custom.RowsRead == 0 {
		t.Fatal("the measured run read no rows of claims, so its counts cannot show which rows it found")
	}
	if again.custom.RowsRead != reused.custom.RowsRead || again.custom.HeapRowsFetched != reused.custom.HeapRowsFetched {
		t.Errorf("after a drop of its plan, the meter measured %d rows read and %d heap rows fetched of claims; want the %d and %d of the run whose plan it cached",
			again.custom.RowsRead, again.custom.HeapRowsFetched, reused.custom.RowsRead, reused.custom.HeapRowsFetched)
	}
}

// A write of claims that PostgreSQL plans again in its measured run on each of 3 copies of the database is refused after
// the third copy. The copies drop their plans of the custom form on each of the first 5 copies that plan it, so a meter
// that measured past its third copy would measure on a sixth, whose plan nothing dropped, and refuse nothing.
func TestTheClaimsIndexCheckRefusesAWriteOfClaimsPlannedAgainOnEachOfItsCopies(t *testing.T) {
	t.Parallel()
	template := claimsWriteTemplate(t)
	recorded := &meterRefusals{TB: t}
	write := measureAWriteOfClaims(t, recorded, template, 5)
	errs := recorded.reported()
	if len(errs) != 1 || !strings.Contains(errs[0], refusedEveryCopyPlannedAgain) {
		t.Errorf("the meter reported %d errors:\n%s\nwant one: the refusal of a write planned again on each of its copies", len(errs), strings.Join(errs, "\n"))
	}
	if write.measured {
		t.Error("the meter accepted a measurement of the write's custom form")
	}
	if write.dropped != 3 || write.copies != 4 {
		t.Errorf("the meter opened %d copies of the database, and the test dropped the plan of the custom form on %d of them; want 4 copies: one for the generic form, then 3 for the custom form, each with its plan dropped",
			write.copies, write.dropped)
	}
}

func outOfWorkflow(status string) bool { return status == "done" }

// retireSeed is a close of LEGION-7 that the boot retires into an issue suspension: its claims' turns are over, its
// queued hook prompt names a claim that waits for a pod, and an earlier suspension stands beside live claims, so that
// every read of claims in the statement runs.
const retireSeed = `update claims set activity_at = now() where issue = 'LEGION-7';
insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
	('issue_bundle', 'LEGION-7', '{"tree":"LEGION-5","generation":0,"treeGeneration":0,"closeRoles":["architect","implementer"]}', 0, now(), ''),
	('hook_prompt', 'LEGION-7', '{"role":"implementer"}', 0, now(), ''),
	('issue_suspend', 'LEGION-7', '{"tree":"LEGION-5","generation":0,"treeGeneration":0}', 0, now(), '');
analyze claims`

func retireRows() []planRow {
	return []planRow{
		one("internal/store Store.RetireObsoleteWorkAtBoot 1", scans(byTokenScan(), byIssueScan(5)), func(ctx context.Context, f *planFixture) error {
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				queued, err := tx.Exec(ctx, queueSandboxCheckCloses, "legion", time.Now())
				if err == nil && queued.RowsAffected() != 1 {
					err = fmt.Errorf("the close queued %d rows, want its one issue suspension", queued.RowsAffected())
				}
				return err
			})
		}),
	}
}

const taskTreeSeed = `update claims set tree = issue where token = 'legion-legion-legion-7-implementer';
insert into task_issue_custody (issue) values ('LEGION-7');
insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run)
	select issue, 'build', gen_random_uuid(), 1, 'legion-legion-legion-7-implementer', team_run from task_issue_custody;
analyze claims, issues, task_agent_launches, tree_lifecycles`

func taskTreeRows() []planRow {
	return []planRow{
		one("internal/store Store.PutTaskClaimsIntoTheirIssuesTree 1", byToken(), func(ctx context.Context, f *planFixture) error {
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				moved, err := tx.Exec(ctx, taskClaimsJoinTheirIssuesTree, "LEGION")
				if err == nil && moved.RowsAffected() != 1 {
					err = fmt.Errorf("the boot moved %d claims, want the task worker's one", moved.RowsAffected())
				}
				return err
			})
		}),
	}
}

func TestTheBootClearsOnlyTheMovedTaskClaimsTreeFlags(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), migratedStore(t)
	const root, child = "LEGION-923", "LEGION-924"
	const moved, kept = "legion-legion-legion-924-implementer", "legion-legion-legion-924-tester"
	execAll(t, st, `insert into issues (key, project, tree, parent, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-923', 'LEGION', 'LEGION-923', null, 'Root', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-924', 'LEGION', 'LEGION-923', 'LEGION-923', 'Child', 'implementing', 1, 'in_progress', 'B', 1)`)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		 launch_failures, prompt_failures, prompt_retires, uncertain_streak, tree_left, operator_tree) values
		('legion-legion-legion-924-implementer', 'legion', 'LEGION-924', 'LEGION-924', 'implementer', 1, '', '', 'queued', 0, 0, 0, 0, true, true),
		('legion-legion-legion-924-tester', 'legion', 'LEGION-924', 'LEGION-924', 'tester', 1, '', '', 'queued', 0, 0, 0, 0, true, true)`,
		`insert into task_issue_custody (issue) values ('LEGION-924')`,
		`insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run)
			select issue, 'build', gen_random_uuid(), 1, 'legion-legion-legion-924-implementer', team_run
			from task_issue_custody where issue = 'LEGION-924'`)
	if err := st.PutTaskClaimsIntoTheirIssuesTree(ctx, "LEGION"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		token, tree string
		left        bool
		operator    bool
	}{{moved, root, false, false}, {kept, child, true, true}} {
		var tree string
		var left, operator bool
		if err := st.Pool().QueryRow(ctx, `select tree, tree_left, operator_tree from claims where token = $1`, want.token).
			Scan(&tree, &left, &operator); err != nil {
			t.Fatal(err)
		}
		if tree != want.tree || left != want.left || operator != want.operator {
			t.Errorf("claim %s has tree %s, tree_left=%t, operator_tree=%t, want %s, %t, %t",
				want.token, tree, left, operator, want.tree, want.left, want.operator)
		}
	}
	c, found, err := st.ReadClaim(ctx, claim.Token(moved))
	if err != nil || !found {
		t.Fatalf("read the moved claim: found %t, %v", found, err)
	}
	if err := st.CheckLaunch(ctx, c); err != nil {
		t.Errorf("launch in the destination workflow tree: %v", err)
	}
}

func fixtureRows() []planRow {
	at := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	records := func(f *planFixture) *PodRecords { return &PodRecords{store: f.st, project: "legion"} }
	tx := func(body func(ctx context.Context, tx pgx.Tx, f *planFixture) error) func(ctx context.Context, f *planFixture) error {
		return func(ctx context.Context, f *planFixture) error {
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error { return body(ctx, tx, f) })
		}
	}
	kept := []byte(`{"decisions": [{"ref": "r-1", "at": "2026-12-05T00:00:00Z", "issue": "LEGION-7", "decision": "approve", "actor": "sami"}], "approved": 1, "latest": 2}`)
	return []planRow{
		one("internal/store ClaimTx 1", byToken(), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			_, err := ClaimTx(ctx, tx, planToken)
			return err
		})),
		one("internal/store PodRecords.ClaimByToken 1", byToken(), tx(func(ctx context.Context, tx pgx.Tx, f *planFixture) error {
			_, _, err := records(f).ClaimByToken(ctx, tx, string(planToken))
			return err
		})),
		one("internal/store PodRecords.ClaimBySession 1", scans(bySession(1)), tx(func(ctx context.Context, tx pgx.Tx, f *planFixture) error {
			_, _, err := records(f).ClaimBySession(ctx, tx, "ses-30")
			return err
		})),
		one("internal/store ReadPhaseCompletion 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, _, err := ReadPhaseCompletion(ctx, f.st.Pool(), planToken)
			return err
		}),
		one("internal/store Store.ClaimActivity 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, _, err := f.st.ClaimActivity(ctx, planToken, 0)
			return err
		}),
		one("internal/store Store.ClaimByBootTokenHash 1", scans(pgplan.Scan{Index: "claims_boot_token_hash", Key: []string{"boot_token_hash"}, Rows: 1}),
			func(ctx context.Context, f *planFixture) error {
				_, _, err := f.st.ClaimByBootTokenHash(ctx, supervise.HashBootToken("boot-of-no-claim"))
				return err
			}),
		one("internal/store Store.ClaimIssue 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.ClaimIssue(ctx, planToken)
			return err
		}),
		one("internal/store Store.ClaimRole 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.ClaimRole(ctx, planToken)
			return err
		}),
		one("internal/store Store.ClaimStep 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.ClaimStep(ctx, planToken)
			return err
		}),
		one("internal/store Store.ClaimLive 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.ClaimLive(ctx, planToken)
			return err
		}),
		one("internal/store Store.ClaimOfProjectTx 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, _, err := f.st.ClaimOfProject(ctx, "legion", planToken)
			return err
		}),
		one("internal/store Store.ClaimOfProjectTx 1", byToken(), tx(func(ctx context.Context, tx pgx.Tx, f *planFixture) error {
			_, _, err := f.st.ClaimOfProjectTx(ctx, tx, "legion", planToken)
			return err
		})),
		one("internal/store Store.ReadClaim 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, _, err := f.st.ReadClaim(ctx, planToken)
			return err
		}),
		one("internal/store Store.StoredClaimMayRun 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.StoredClaimMayRun(ctx, planToken, 0)
			return err
		}),
		one("internal/store Store.StoredClaimMayRunIn 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.StoredClaimMayRunIn(ctx, planToken, planTree)
			return err
		}),
		one("internal/store Store.ClaimStatesIn 1", byIssue(5), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.ClaimStatesIn(ctx, "legion", planIssue)
			return err
		}),
		one("internal/store Store.GrantClaim 1", scans(byIssueScan(5), bySession(1), byTreeScan(planTreeClaims)), func(ctx context.Context, f *planFixture) error {
			_, _, err := f.st.GrantClaim(ctx, "legion", planIssue, planTree, "ses-32")
			return err
		}),
		one("internal/store Store.HasLegacySandboxClaims 1", liveOf(planLive),
			func(ctx context.Context, f *planFixture) error {
				_, err := f.st.HasLegacySandboxClaims(ctx, "legion")
				return err
			}),
		one("internal/store Store.IssueClaimsTx 1", byIssue(5), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.IssueClaims(ctx, "legion", planIssue)
			return err
		}),
		one("internal/store Store.IssueClaimsTx 1", byIssue(5), tx(func(ctx context.Context, tx pgx.Tx, f *planFixture) error {
			_, err := f.st.IssueClaimsTx(ctx, tx, "legion", planIssue)
			return err
		})),
		one("internal/store Store.IssuesClaimsTx 1", byIssue(7), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.IssuesClaims(ctx, "legion", []string{planIssue, "LEGION-41"})
			return err
		}),
		one("internal/store Store.IssuesClaimsTx 1", byIssue(7), tx(func(ctx context.Context, tx pgx.Tx, f *planFixture) error {
			_, err := f.st.IssuesClaimsTx(ctx, tx, "legion", []string{planIssue, "LEGION-41"})
			return err
		})),
		one("internal/store Store.IssuesClaimsTx 1", byIssue(7), tx(func(ctx context.Context, tx pgx.Tx, f *planFixture) error {
			_, err := f.st.ShownIssuesTx(ctx, tx, "legion", "LEGION", []string{planIssue, "LEGION-41"}, at)
			return err
		})),
		one("internal/store Store.IssueRunsElsewhere 1", byIssue(5), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.IssueRunsElsewhere(ctx, "legion", planIssue, planTree)
			return err
		}),
		{
			keys:   []string{"internal/store Store.IssueSuspension 1", "internal/store Store.IssueSuspension 2", "internal/store issueStopFences 1"},
			bounds: []planBound{{Bound: byIssue(2)}, {Bound: byIssue(2)}, {Bound: byIssue(2)}},
			call: func(ctx context.Context, f *planFixture) error {
				turn := at
				_, err := f.st.IssueSuspension(ctx, "legion", IssueClose{Issue: "LEGION-44", Tree: planTree, IssueGeneration: 1,
					TreeGeneration: 1, Row: 100, TurnStart: &turn}, outOfWorkflow)
				return err
			},
		},
		one("internal/store Store.LeftPods 1", byIssue(planProbed), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.LeftPods(ctx, "legion", "legion", []string{"done"})
			return err
		}),
		one("internal/store Store.LiveClaimsTx 1", liveOf(planLive), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.LiveClaims(ctx, "legion")
			return err
		}),
		one("internal/store Store.LiveClaimsTx 1", liveOf(planLive), tx(func(ctx context.Context, tx pgx.Tx, f *planFixture) error {
			_, err := f.st.LiveClaimsTx(ctx, tx, "legion")
			return err
		})),
		one("internal/store Store.RecordClaimsTx 1",
			scans(byIssueScan(3), byTokenScan(), byTokenScan()),
			tx(func(ctx context.Context, tx pgx.Tx, f *planFixture) error {
				_, err := f.st.RecordClaimsTx(ctx, tx, "legion", "LEGION", time.Now().UTC(), []string{"LEGION-44", "LEGION-46"}, []claim.Token{planToken})
				return err
			})),
		one("internal/store Store.ReleaseDelivery 1", byToken(), tx(func(ctx context.Context, tx pgx.Tx, f *planFixture) error {
			if _, err := tx.Exec(ctx, `insert into kept_approvals (issue, step, artifact, approved_version, latest_version, generation, held_by_claim, held_by_delivery)
				values ($1, 'criteria', '', 1, 2, 1, $2, 'delivery-1')`, planIssue, string(planToken)); err != nil {
				return err
			}
			_, _, err := f.st.ReleaseDelivery(ctx, tx, planToken, "delivery-1", false)
			return err
		})),
		one("internal/store Store.TreeOfRetaken 1", byToken(), tx(func(ctx context.Context, tx pgx.Tx, f *planFixture) error {
			_, _, err := f.st.TreeOfRetaken(ctx, tx, planToken, "delivery-1")
			return err
		})),
		one("internal/store Store.TreeLiveClaims 1",
			scans(pgplan.Scan{Index: "claims_live", Key: []string{"project", "tree"}, Rows: planTreeLive}),
			func(ctx context.Context, f *planFixture) error {
				_, err := f.st.TreeLiveClaims(ctx, "legion", planTree)
				return err
			}),
		one("internal/store foldDesignNews 1", byToken(), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			return foldDesignNews(ctx, tx, planToken, "delivery-1", []byte(`{"items": []}`), at, 0)
		})),
		{
			keys:   []string{"internal/store holdKeptDecisions 1", "internal/store holdKeptDecisions 2"},
			bounds: []planBound{{Bound: byToken()}, {Bound: byToken()}},
			call: tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
				return holdKeptDecisions(ctx, tx, planToken, "delivery-1", kept)
			}),
		},
		one("internal/store putBackARetakenConfirmation 1", byToken(), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			return putBackARetakenConfirmation(ctx, tx, planToken, "delivery-kept", kept)
		})),
		{
			keys:   []string{"internal/store tellKeptDecisions 1", "internal/store tellKeptDecisions 1"},
			bounds: []planBound{{Bound: byToken()}, {Bound: byToken()}},
			call: tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
				return tellKeptDecisions(ctx, tx, planToken, "delivery-1")
			}),
		},
		one("internal/store liveClaimsOf 1", liveOf(planLive), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			_, err := liveClaimsOf(ctx, tx, "legion", true)
			return err
		})),
		one("internal/store lockedClaim 1", byToken(), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			_, err := lockedClaim(ctx, tx, supervise.Claim{Token: "legion-legion-legion-999-implementer", Project: "legion", Issue: "LEGION-999"})
			return err
		})),
		one("internal/store pendingTreeClaims 1",
			scans(pgplan.Scan{Index: "claims_live", Key: []string{"project", "tree"}, Rows: planTreeLive}),
			tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
				_, err := pendingTreeClaims(ctx, tx, "legion", planTree)
				return err
			})),
		{
			keys:   []string{"internal/store readIdleView 1", "internal/store readIdleView 2", "internal/store readIdleView 3"},
			bounds: []planBound{{Bound: byIssue(5)}, {Bound: byIssue(5)}, {Bound: scans(byIssueScan(5), byTokenScan())}},
			call: tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
				_, err := readIdleView(ctx, tx, "legion", planIssue)
				return err
			}),
		},
		{
			keys: []string{"internal/store Store.PlanAgents 1"},
			// Two retained agent tokens and two claims of LEGION-41 are separate reads.
			bounds: []planBound{{Bound: scans(pgplan.Scan{Index: "claims_pkey", Key: []string{"token"}, Rows: 2}, byIssueScan(2)),
				independentScanBounds: true}},
			call: func(ctx context.Context, f *planFixture) error {
				_, err := f.st.PlanAgents(ctx, "legion", "LEGION-41")
				return err
			},
		},
		one("internal/store projectReleaseStopSet 1", liveOf(planLive), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.ProjectReleaseStopSet(ctx, "legion")
			return err
		}),
	}
}

func projectRows() []planRow {
	shown := scans(
		pgplan.Scan{Index: "claims_live", Key: []string{"project"}, Rows: pgplan.ProjectLegion},
		pgplan.Scan{Index: "claims_tree", Key: []string{"tree"}, Rows: pgplan.ProjectLegion},
		pgplan.Scan{Index: "claims_issue", Key: []string{"issue", "project"}, Rows: pgplan.ProjectLegion},
		pgplan.Scan{Index: "claims_issue_lifecycle", Key: []string{"issue", "project"}, Rows: pgplan.ProjectLegion},
		pgplan.Scan{Index: "claims_pkey", Key: []string{"token"}, Rows: pgplan.ProjectLegion})
	return []planRow{
		one("internal/store Store.EveryShownIssueTx 1", byProject(pgplan.ProjectLegion), func(ctx context.Context, f *planFixture) error {
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				_, err := f.st.EveryShownIssueTx(ctx, tx, "legion", "LEGION", time.Now().UTC())
				return err
			})
		}),
		one("internal/store Store.ShownClaimsPage 1", shown, func(ctx context.Context, f *planFixture) error {
			_, _, err := f.st.ShownClaimsPage(ctx, "legion", "LEGION", time.Now().UTC(), "", ClaimsPageLimit)
			return err
		}),
		one("internal/store Store.ShownClaimsTx 1", shown, func(ctx context.Context, f *planFixture) error {
			_, err := f.st.ShownClaims(ctx, "legion", "LEGION", time.Now().UTC())
			return err
		}),
		one("internal/store recordedNames 1", shown, func(ctx context.Context, f *planFixture) error {
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				_, _, _, err := recordedNames(ctx, tx, "legion", "LEGION", time.Now().UTC())
				return err
			})
		}),
		one("internal/store Store.LongClaimIssues 1", shown, func(ctx context.Context, f *planFixture) error {
			_, err := f.st.LongClaimIssues(ctx, "legion", "LEGION", time.Now().UTC(), 63)
			return err
		}),
	}
}

func writeRows() []planRow {
	at := time.Date(2026, 12, 5, 1, 0, 0, 0, time.UTC)
	upsert := func(c func(ctx context.Context, f *planFixture) (supervise.Claim, error)) func(ctx context.Context, f *planFixture) error {
		return func(ctx context.Context, f *planFixture) error {
			written, err := c(ctx, f)
			if err != nil {
				return err
			}
			f.meter.Reset()
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				_, err := upsertClaim(ctx, tx, written)
				return err
			})
		}
	}
	existing := func(ctx context.Context, f *planFixture) (supervise.Claim, error) {
		stored, found, err := f.st.ReadClaim(ctx, "legion-legion-legion-8-implementer")
		if err == nil && !found {
			err = errors.New("the fixture holds no legion-legion-legion-8-implementer")
		}
		stored.State = supervise.StateWorking
		return stored, err
	}
	fresh := func(context.Context, *planFixture) (supervise.Claim, error) {
		c := tmuxClaim("legion-legion-legion-48-implementer")
		c.Tree, c.Issue = "LEGION-48", "LEGION-48"
		return c, nil
	}
	noLaunch := SavedTaskLaunch{
		TaskLaunch:      claim.TaskLaunch{Issue: "LEGION-8", Task: "build", Attempt: "00000000-0000-4000-8000-000000000001", Launch: 1},
		TaskLaunchProof: claim.TaskLaunchProof{TeamRun: "00000000-0000-4000-8000-000000000002", BindingID: "00000000-0000-4000-8000-000000000003"},
	}
	unlessCustodyChanged := func(err error) error {
		if errors.Is(err, ErrTaskCustodyChanged) {
			return nil
		}
		return err
	}
	return []planRow{
		{
			keys:   []string{"internal/store advancePhaseWork 1", "internal/store advancePhaseWork 2"},
			bounds: []planBound{{Bound: byToken()}, {Bound: byToken()}},
			call: func(ctx context.Context, f *planFixture) error {
				c := supervise.Claim{Token: planToken, WorkRevision: 1, WorkAdvance: supervise.WorkAdvance{IDs: []string{"plan-operation"}}}
				return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error { return advancePhaseWork(ctx, tx, c) })
			},
		},
		one("internal/store lockCompletionTarget 1", byToken(), func(ctx context.Context, f *planFixture) error {
			c := supervise.Claim{Token: "legion-legion-legion-44-implementer", Session: "ses-44a", CompletionWrite: supervise.PhaseCompletion{Session: "ses-44a", Revision: 1}}
			if _, err := f.st.pool.Exec(ctx, `update claims set work_revision=1 where token=$1`, string(c.Token)); err != nil {
				return err
			}
			f.meter.Reset()
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error { return lockCompletionTarget(ctx, tx, &c) })
		}),
		one("internal/store writePhaseCompletion 1", byToken(), func(ctx context.Context, f *planFixture) error {
			c := supervise.Claim{Token: "legion-legion-legion-45-implementer", CompletionWrite: supervise.PhaseCompletion{Session: "ses-45a", Revision: 1}}
			if _, err := f.st.pool.Exec(ctx, `update claims set work_revision=1 where token=$1`, string(c.Token)); err != nil {
				return err
			}
			f.meter.Reset()
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error { return writePhaseCompletion(ctx, tx, c) })
		}),
		one("internal/store MarkClaimMessageTx 1", byToken(), func(ctx context.Context, f *planFixture) error {
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				_, err := MarkClaimMessageTx(ctx, tx, planToken, at)
				return err
			})
		}),
		{
			keys:   []string{"internal/store MarkClaimMessageTx 1", "internal/store MarkClaimMessageTx 2"},
			bounds: []planBound{{Bound: byToken()}, {Bound: byToken()}},
			call: func(ctx context.Context, f *planFixture) error {
				if _, err := f.st.pool.Exec(ctx, `update claims set message_mark_at = $2, last_turn_start = null where token = $1`,
					string(planToken), at.Add(-time.Minute)); err != nil {
					return err
				}
				f.meter.Reset()
				return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
					_, err := MarkClaimMessageTx(ctx, tx, planToken, at)
					return err
				})
			},
		},
		one("internal/store Store.PutClaimActivity 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.PutClaimActivity(ctx, planToken, 0, claim.SessionActivity{At: at})
			return err
		}),
		one("internal/store Store.ClearUnstartedTaskProcess 1", byToken(), func(ctx context.Context, f *planFixture) error {
			return unlessCustodyChanged(f.st.ClearUnstartedTaskProcess(ctx, noLaunch, 1))
		}),
		one("internal/store Store.FollowTaskSession 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.FollowTaskSession(ctx, noLaunch)
			return unlessCustodyChanged(err)
		}),
		one("internal/store Store.EndLostTaskSession 1", byToken(), func(ctx context.Context, f *planFixture) error {
			lost := noLaunch
			lost.Claim, lost.Session = planToken, "ses-abandoned"
			return unlessCustodyChanged(f.st.EndLostTaskSession(ctx, lost, at))
		}),
		one("internal/store Store.PutClaimStep 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.PutClaimStep(ctx, planToken, supervise.StepRecord{At: at, Tool: "bash", CallID: "call-1", StartedAt: at})
			return err
		}),
		one("internal/store Store.HoldPodReplacement 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.HoldPodReplacement(ctx, planToken, supervise.PodRound("plan-pod"), time.Time{},
				supervise.PodReplacementHold{Operation: "plan-operation", Incarnation: "plan-pod/1", PodUID: "plan-pod"})
			return err
		}),
		one("internal/store Store.ReleasePodReplacement 1", byToken(), func(ctx context.Context, f *planFixture) error {
			return f.st.ReleasePodReplacement(ctx, planToken,
				supervise.PodReplacementHold{Operation: "plan-operation", Incarnation: "plan-pod/1", PodUID: "plan-pod"})
		}),
		one("internal/store markClaimSignOffTx 1", byToken(), func(ctx context.Context, f *planFixture) error {
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				_, err := markClaimSignOffTx(ctx, tx, planToken, 100, at, 1)
				return err
			})
		}),
		{
			keys:   []string{"internal/store markClaimSignOffTx 1", "internal/store markClaimSignOffTx 2"},
			bounds: []planBound{{Bound: byToken()}, {Bound: byToken()}},
			call: func(ctx context.Context, f *planFixture) error {
				if _, err := f.st.pool.Exec(ctx, `update claims set sign_off_mark_row = 200 where token = $1`, string(planToken)); err != nil {
					return err
				}
				f.meter.Reset()
				return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
					_, err := markClaimSignOffTx(ctx, tx, planToken, 100, at, 1)
					return err
				})
			},
		},
		one("internal/store upsertClaim 1", pgplan.Bound{Allowance: 1}, upsert(existing)),
		one("internal/store upsertClaim 1", pgplan.Bound{}, upsert(fresh)),
	}
}

func TestTheUpsertOfAClaimFindsItsConflictByItsTokenAlone(t *testing.T) {
	t.Parallel()
	f := newWriteFixture(t, pgplan.ClaimsFixture)
	ctx := context.Background()
	for _, c := range []struct {
		token       claim.Token
		conflicting int64
	}{
		{"legion-legion-legion-8-implementer", 1},
		{"legion-legion-legion-49-implementer", 0},
	} {
		written := tmuxClaim(c.token)
		written.Tree, written.Issue = "LEGION-5", "LEGION-8"
		f.meter.Reset()
		if err := f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			_, err := upsertClaim(ctx, tx, written)
			return err
		}); err != nil {
			t.Fatalf("upsert %s: %v", c.token, err)
		}
		statements := f.meter.Statements()
		if len(statements) != 1 || len(statements[0].Measured) != 2 {
			t.Fatalf("upsert %s: the meter measured %d statements, want the upsert in two forms", c.token, len(statements))
		}
		for _, measured := range statements[0].Measured {
			if arbiters := pgplan.ConflictArbiters(t, measured.Plan); !slices.Equal(arbiters, []string{"claims_pkey"}) {
				t.Errorf("upsert %s, %s plan: arbiters %v, want claims_pkey alone", c.token, measured.Form, arbiters)
			}
			if got := pgplan.ConflictingTuples(t, measured.Plan); got != c.conflicting {
				t.Errorf("upsert %s, %s plan: %d conflicting tuples, want %d", c.token, measured.Form, got, c.conflicting)
			}
			if found := pgplan.Scans(t, measured.Plan, "claims"); len(found) != 0 {
				t.Errorf("upsert %s, %s plan: scans claims %v", c.token, measured.Form, found)
			}
			if measured.RowsRead != c.conflicting {
				t.Errorf("upsert %s, %s plan: read %d entries, want %d", c.token, measured.Form, measured.RowsRead, c.conflicting)
			}
		}
	}
}
