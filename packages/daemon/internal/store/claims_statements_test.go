package store

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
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
with paused as (insert into project_pauses (project, began_at, by_kind, reason, holds_controller)
	values ('LEGION', now(), 'operator', 'the plan rows', true) returning id, project, began_at)
insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as, launch_owed)
	select paused.id, paused.project, c.token, c.issue, c.role, paused.began_at, paused.began_at, 'stopped', true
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

const holdEffectSeed = `insert into effect_reconciliations (conversion_id, operation, project, issue, claim_token, incarnation, reason)
	select conversion_id, 'supervise_start', 'legion', 'LEGION-42', 'legion-legion-legion-42-architect', 'inc-1', 'the plan rows'
	from upgrade_cutover where state <> 'reversed';
insert into claim_holds (conversion_id, token, class, project, tree, issue, role, tree_epoch, claim_generation, session, held_at,
		consumed_at, consumed_by, consumed_by_session, consumption_id)
	select conversion_id, 'legion-legion-legion-43-architect', 'operator', 'legion', 'LEGION-43', 'LEGION-43', 'architect', 0, 0,
		'ses-shared', now(), now(), 'operator', '', 'plan-consumption'
	from upgrade_cutover where state <> 'reversed';
analyze effect_reconciliations;
analyze claim_holds`

const taskCustodySeed = `update claims set locator = '{"incarnation": "inc-6"}', process_ended_at = timestamptz '2026-12-05T00:00:00Z',
	process_ended_incarnation = 'inc-6' where token = 'legion-legion-legion-6-implementer';
insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at) values
	('legion-legion-legion-6-implementer', 'relaunch:plan', 'the task', now());
insert into task_issue_custody (issue, team_run)
	select 'LEGION-' || n, format('aaaaaaaa-0000-4000-8000-%s', lpad(n::text, 12, '0'))::uuid
	from unnest(array[2, 3, 4, 6, 42, 44, 46, 47]) as n;
insert into task_agent_launches (issue, task_key, attempt, launch, binding_id, claim_token, session, team_run, process_locator, ended_at)
	select 'LEGION-' || n, 'a', format('bbbbbbbb-0000-4000-8000-%s', lpad(n::text, 12, '0'))::uuid, launch,
		format('%s-0000-4000-8000-%s', lpad(launch::text, 8, '0'), lpad(n::text, 12, '0'))::uuid,
		format('legion-legion-legion-%s-%s', n, role), session, format('aaaaaaaa-0000-4000-8000-%s', lpad(n::text, 12, '0'))::uuid,
		locator, ended_at
	from (values (2, 'implementer', '', 1, null::jsonb, timestamptz '2026-12-05T00:00:00Z'), (3, 'implementer', '', 1, null, null),
		(4, 'implementer', '', 1, null, null), (6, 'implementer', '', 1, '{"incarnation": "inc-6"}', timestamptz '2026-12-05T00:00:00Z'),
		(6, 'implementer', '', 2, null, null), (42, 'architect', 'ses-shared', 1, null, null), (46, 'implementer', '', 1, null, null))
		as launches (n, role, session, launch, locator, ended_at);
insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
	values ('LEGION-47', 'LEGION', 'eeeeeeee-0000-4000-8000-000000000047', 1, '[]', '{}');
insert into task_workflow_continuations (issue, run, legacy, request)
	values ('LEGION-47', 'bbbbbbbb-0000-4000-8000-000000000047', '{}', '{"attempt": {"task": "a"}}');
analyze task_issue_custody;
analyze task_agent_launches`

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
	pool, err := pgxpool.New(context.Background(), template)
	if err != nil {
		t.Fatal(err)
	}
	pgplan.Roomy(t, pool, "claims")
	pool.Close()
	meter := pgplan.New(t, "claims", writesOnCopiesOf(template))
	return &planFixture{st: meteredStore(t, pgplan.Copy(t, template), meter), meter: meter}
}

func writesOnCopiesOf(template string) pgplan.Option {
	return pgplan.WritesOn(func(tb testing.TB) *pgxpool.Pool {
		config, err := pg.PoolConfig(pgplan.Copy(tb, template))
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

func (f *planFixture) inTx(ctx context.Context, body func(ctx context.Context, tx pgx.Tx) error) error {
	return Transact(ctx, f.st.pool, body)
}

type planBound struct {
	pgplan.Bound
	claimsMayBePruned bool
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

func plannedLaunch(issue int, role string, launch uint64) SavedTaskLaunch {
	id := func(kind string) string { return fmt.Sprintf("%s-0000-4000-8000-%012d", kind, issue) }
	return SavedTaskLaunch{
		TaskLaunch:      claim.TaskLaunch{Issue: fmt.Sprintf("LEGION-%d", issue), Task: "a", Attempt: id("bbbbbbbb"), Launch: launch},
		TaskLaunchProof: claim.TaskLaunchProof{TeamRun: id("aaaaaaaa"), BindingID: id(fmt.Sprintf("%08d", launch))},
		Claim:           claim.Token(fmt.Sprintf("legion-legion-legion-%d-%s", issue, role)),
	}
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
		keys = append(keys, runPlanRows(t, newPlanFixture(t, pgplan.ClaimsFixture, planSeed, holdEffectSeed), fixtureRows(t))...)
	})
	t.Run("the project fixture", func(t *testing.T) {
		keys = append(keys, runPlanRows(t, newPlanFixture(t, pgplan.ProjectFixture), projectRows())...)
	})
	t.Run("the writes", func(t *testing.T) {
		keys = append(keys, runPlanRows(t, newWriteFixture(t, pgplan.ClaimsFixture, planSeed, taskCustodySeed), writeRows())...)
	})
	t.Run("the launches", func(t *testing.T) {
		keys = append(keys, runPlanRows(t, newPlanFixture(t, pgplan.ClaimsFixture, planSeed, launchSeed), launchReplayRows())...)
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

func outOfWorkflow(status string) bool { return status == "done" }

func fixtureRows(t *testing.T) []planRow {
	at := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	records := func(f *planFixture) *PodRecords { return &PodRecords{store: f.st, project: "legion"} }
	tx := func(body func(ctx context.Context, tx pgx.Tx, f *planFixture) error) func(ctx context.Context, f *planFixture) error {
		return func(ctx context.Context, f *planFixture) error {
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error { return body(ctx, tx, f) })
		}
	}
	kept := []byte(`{"decisions": [{"ref": "r-1", "at": "2026-12-05T00:00:00Z", "issue": "LEGION-7", "decision": "approve", "actor": "sami"}], "approved": 1, "latest": 2}`)
	const pod = "pod-plan"
	noReader := noReaderDeclineOf(t, planIssue, pod, at, PodReleaseLeftPodClose)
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
		one("internal/store Store.LeftPodTurned 1", byIssue(5), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.LeftPodTurned(ctx, "legion", planIssue, at)
			return err
		}),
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
		one("internal/store Store.MergedHeads 1", byIssue(5), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.MergedHeads(ctx, "legion", planIssue)
			return err
		}),
		one("internal/store Store.RecordClaimsTx 1",
			scans(pgplan.Scan{Index: "claims_live", Key: []string{"project"}, Rows: planLive}, byIssueScan(3)),
			tx(func(ctx context.Context, tx pgx.Tx, f *planFixture) error {
				_, err := f.st.RecordClaimsTx(ctx, tx, "legion", "LEGION", time.Now().UTC(), []string{"LEGION-44", "LEGION-46"})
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
		{
			keys:   []string{"internal/store lockedClaim 1", "internal/store lockedClaim 2"},
			bounds: []planBound{{Bound: byToken()}, {Bound: byIssue(0)}},
			call: tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
				_, err := lockedClaim(ctx, tx, supervise.Claim{Token: "legion-legion-legion-999-implementer", Project: "legion", Issue: "LEGION-999"},
					&statePublication{project: "LEGION"})
				return err
			}),
		},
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
		one("internal/store Store.PodKeepOf 1", byAgentTokens(2), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.PodKeepOf(ctx, "legion", "LEGION-41")
			return err
		}),
		one("internal/store Store.PlanAgents 1", scans(pgplan.Scan{Index: "claims_pkey", Key: []string{"token"}, Rows: 2}, byIssueScan(2)), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.PlanAgents(ctx, "legion", "LEGION-41")
			return err
		}),
		one("internal/store recordDecline 1", byIssue(5), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			_, err := recordDecline(ctx, tx, "legion", planIssue, noReader)
			return err
		})),
		one("internal/store Store.ConfirmPodRelease 1", byIssue(5), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.ConfirmPodRelease(ctx, "legion", PodReleaseRequest{Issue: planIssue, PodUID: pod,
				By: PauseActor{Kind: PauseByOperator}, Reason: "the plan rows"})
			return err
		}),
		one("internal/store confirmationHolds 1", byIssue(5), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			_, err := confirmationHolds(ctx, tx, "legion", planIssue, pod, PodReleaseConfirmation{PodUID: pod})
			return err
		})),
		one("internal/store recordDecline 2", byIssue(5), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			_, err := recordDecline(ctx, tx, "legion", planIssue, IdleReleaseDecline{At: at, Role: claim.RoleImplementer, Reason: pods.DeclineWorkspaceUnread})
			return err
		})),
		one("internal/store recordDecline 4", byIssue(5), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			_, err := recordDecline(ctx, tx, "legion", "LEGION-8", IdleReleaseDecline{At: at, Role: claim.RoleImplementer,
				Reason: pods.DeclineUnpushedWork, Head: "head-1", Commits: 1, Changed: true})
			return err
		})),
		one("internal/store recordDecline 3", byIssue(5), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			_, err := recordDecline(ctx, tx, "legion", "LEGION-8", IdleReleaseDecline{At: at, Role: claim.RoleImplementer,
				Reason: pods.DeclineUnpushedWork, Head: "head-1", Commits: 1, Changed: true})
			return err
		})),
		one("internal/store projectReleaseStopSet 1", liveOf(planLive), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.ProjectReleaseStopSet(ctx, "legion")
			return err
		}),
		one("internal/store pauseLaunchesTx 1", byAgentTokens(2), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			var pause int64
			if err := tx.QueryRow(ctx, `select id from project_pauses where project = 'LEGION'`).Scan(&pause); err != nil {
				return err
			}
			owed, err := pauseLaunchesTx(ctx, tx, pause)
			if err == nil && len(owed) != 2 {
				err = fmt.Errorf("pause %d owes %d launches, want the two stops of LEGION-45", pause, len(owed))
			}
			return err
		})),
		one("internal/store OwedHoldLaunches 1", byToken(), func(ctx context.Context, f *planFixture) error {
			owed, err := OwedHoldLaunches(ctx, f.st.pool, func(string) bool { return false })
			if err == nil && len(owed) != 1 {
				err = fmt.Errorf("the consumed holds owe %d launches, want the one of legion-legion-legion-43-architect", len(owed))
			}
			return err
		}),
		one("internal/store holdIdentityStands 1", byToken(), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			hold, err := scanClaimHold(tx.QueryRow(ctx, `select `+claimHoldColumns+` from claim_holds
				where token = 'legion-legion-legion-43-architect'`))
			if err != nil {
				return err
			}
			return holdIdentityStands(ctx, tx, hold)
		})),
		one("internal/store Store.PendingProcessEffectOf 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, _, err := f.st.PendingProcessEffectOf(ctx, "legion-legion-legion-42-architect", "inc-held")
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
		one("internal/store TaskWaitReleaseAllowed 1", byToken(), func(ctx context.Context, f *planFixture) error {
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				_, err := TaskWaitReleaseAllowed(ctx, tx, "LEGION-42", nil)
				return err
			})
		}),
		one("internal/store TaskDeliveryHeld 1", byToken(), func(ctx context.Context, f *planFixture) error {
			l := plannedLaunch(42, "architect", 1)
			_, err := TaskDeliveryHeld(ctx, f.st.pool, l.TaskLaunch, l.TaskLaunchProof, l.Claim, 0, "ses-shared")
			return err
		}),
		one("internal/store CompleteTaskWorkflowImport 1", byToken(), func(ctx context.Context, f *planFixture) error {
			l := plannedLaunch(44, "implementer", 1)
			return CompleteTaskWorkflowImport(ctx, f.st.pool, l.Issue, "eeeeeeee-0000-4000-8000-000000000044", []byte(`{}`),
				[]ImportedTaskProcess{{TaskLaunch: l.TaskLaunch, TaskLaunchProof: l.TaskLaunchProof, Claim: string(l.Claim),
					Session: "ses-44a", Generation: 1}})
		}),
		one("internal/store CompleteTaskContinuation 1", byToken(), func(ctx context.Context, f *planFixture) error {
			l := plannedLaunch(47, "implementer", 1)
			stage := TaskWorkflowImportStage{ID: "eeeeeeee-0000-4000-8000-000000000047", PendingRun: l.Attempt,
				PendingRequest: []byte(`{"attempt": {"task": "a"}}`)}
			return CompleteTaskContinuation(ctx, f.st.pool, l.Issue, stage, &ImportedTaskProcess{TaskLaunch: l.TaskLaunch,
				TaskLaunchProof: l.TaskLaunchProof, Claim: string(l.Claim), Session: "ses-47a", Generation: 1}, []byte(`{"accepted": true}`))
		}),
		one("internal/store Store.ClearUnstartedTaskProcess 1", byToken(), func(ctx context.Context, f *planFixture) error {
			return f.st.ClearUnstartedTaskProcess(ctx, plannedLaunch(3, "implementer", 1).Claim, 0)
		}),
		one("internal/store Store.RecordTaskCheckoutMismatch 1", byToken(), func(ctx context.Context, f *planFixture) error {
			return f.st.RecordTaskCheckoutMismatch(ctx, plannedLaunch(4, "implementer", 1), 0)
		}),
		{
			keys:   []string{"internal/store Store.bindTaskProcess 1", "internal/store Store.bindTaskProcess 2"},
			bounds: []planBound{{Bound: byToken()}, {Bound: byToken()}},
			call: func(ctx context.Context, f *planFixture) error {
				return f.st.BindTaskProcess(ctx, plannedLaunch(46, "implementer", 1), 1)
			},
		},
		one("internal/store Store.MarkTaskRecoveryNotice 1", byToken(), func(ctx context.Context, f *planFixture) error {
			return f.st.MarkTaskRecoveryNotice(ctx, plannedLaunch(6, "implementer", 2), "relaunch:plan")
		}),
		one("internal/store Store.RecordTaskProcessExit 1", byToken(), func(ctx context.Context, f *planFixture) error {
			return f.st.RecordTaskProcessExit(ctx, plannedLaunch(2, "implementer", 1))
		}),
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
