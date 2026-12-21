package store

import (
	"bufio"
	"context"
	"errors"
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

// planSeed is the rows the store's plan rows read beside pgplan.ClaimsFixture: LEGION-44, a child
// of LEGION-5 that left the workflow done, its claims stopped (the issue suspension, the left
// pods); LEGION-45, a child in the workflow whose claims a release suspended, with an unowned
// release mark (the release decisions, the unowned pods); LEGION-46 and LEGION-47, the second
// candidate of each probe; a pause holding the pods of planIssue and another issue of planTree;
// a confirmed pending delivery of planIssue's implementer (the put back of a retaken
// confirmation); and the plan of the issue the fixture gives two live claims of one role, at its
// generation 1, the first an admission mints, whose steps name the agents of those two claims,
// the claims each read of plan steps probes by token (pods.AgentRoleSQL): task a runs at the step
// of its keyed implementer, task b's step waits for that implementer, task c runs at the step of an
// implementer of its own, implementer-2, the name NameAgents gives a second agent of the role, and
// each task's acceptance is the key owner's. Each step whose start was delivered has its open run
// and the key holds its name, as record's PutPlan and StartRun write them.
const planSeed = `update issues set generation = 1 where key in ('LEGION-5', 'LEGION-9', 'LEGION-41');
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
	('LEGION-44', 'LEGION-5', 'legion', 'a child that left the workflow done', 'done', 1, 'done', '000044', 0),
	('LEGION-45', 'LEGION-5', 'legion', 'a child whose pod is released', 'implementing', 1, 'in_progress', '000045', 0),
	('LEGION-46', 'LEGION-9', 'legion', 'a second child that left the workflow done', 'done', 1, 'done', '000046', 0),
	('LEGION-47', 'LEGION-9', 'legion', 'a second child whose claims stopped', 'implementing', 1, 'in_progress', '000047', 0);
insert into claims (token, project, tree, issue, role, generation, session, session_file, state, suspended_by,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
	('legion-legion-legion-44-implementer', 'legion', 'LEGION-5', 'LEGION-44', 'implementer', 1, 'ses-44a', '', 'suspended', 'operator', 0, 0, 0, 0),
	('legion-legion-legion-44-tester', 'legion', 'LEGION-5', 'LEGION-44', 'tester', 1, 'ses-44b', '', 'retired', '', 0, 0, 0, 0),
	('legion-legion-legion-45-implementer', 'legion', 'LEGION-5', 'LEGION-45', 'implementer', 1, 'ses-45a', '', 'suspended', 'released', 0, 0, 0, 0),
	('legion-legion-legion-45-reviewer', 'legion', 'LEGION-5', 'LEGION-45', 'reviewer', 1, 'ses-45b', '', 'suspended', 'released', 0, 0, 0, 0),
	('legion-legion-legion-46-implementer', 'legion', 'LEGION-9', 'LEGION-46', 'implementer', 1, 'ses-46a', '', 'retired', '', 0, 0, 0, 0),
	('legion-legion-legion-47-implementer', 'legion', 'LEGION-9', 'LEGION-47', 'implementer', 1, 'ses-47a', '', 'failed', '', 0, 0, 0, 0);
insert into issue_releases (project, issue, generation, boundary_row, started_row, role, first_row, last_row, kind) values
	('legion', 'LEGION-45', 1, 5, 0, '', 1, 10, 'unowned');
with paused as (insert into project_pauses (project, began_at, by_kind, reason) values ('LEGION', now(), 'operator', 'the plan rows')
	returning id)
insert into project_pause_pod_holds (pause_id, project, issue, held_at)
	select id, 'LEGION', issue, now() from paused, (values ('LEGION-7'), ('LEGION-8')) as held (issue);
insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, confirmed_at) values
	('legion-legion-legion-7-implementer', 'delivery-kept', 'the task', now(), now());
insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values
	('LEGION-41', 1, 1, 'owner', 'doc-legion-41', 'legion-legion-legion-41-architect', now());
insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, step_wait, step_wait_since) values
	('LEGION-41', 1, 'a', 1, 'Build the part.', 'running', 'step', 1, '', null),
	('LEGION-41', 1, 'b', 1, 'Test the part.', 'running', 'step', 1, 'agent', now()),
	('LEGION-41', 1, 'c', 1, 'Ship the part.', 'running', 'step', 1, '', null);
insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) values
	('LEGION-41', 1, 'a', 1, 'implementer', 'implementation', 'impl', 'implementer'),
	('LEGION-41', 1, 'a', 2, 'acceptance', 'review', 'owner', ''),
	('LEGION-41', 1, 'b', 1, 'implementer', 'implementation', 'impl', 'implementer'),
	('LEGION-41', 1, 'b', 2, 'acceptance', 'review', 'owner', ''),
	('LEGION-41', 1, 'c', 1, 'implementer', 'implementation', '', 'implementer-2'),
	('LEGION-41', 1, 'c', 2, 'acceptance', 'review', 'owner', '');
insert into plan_key_names (issue, name, agent_key, generation) values ('LEGION-41', 'implementer', 'impl', 1);
insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, record, entry, branch, role)
	select 'LEGION-41', 1, r.task, 'step', 1, 1, 'legion-legion-legion-41-' || r.agent, timestamptz '2026-12-09T10:00:00Z', 'open',
		jsonb_build_object('task', r.task, 'kind', 'step', 'step', 1, 'generation', 1), 0, 'legion/LEGION-41',
		step_run_role('LEGION-41', 1, r.task, 'step', 1)
	from (values ('a', 'implementer'), ('c', 'implementer-2')) r (task, agent);
analyze claims;
analyze issues;
analyze issue_plans;
analyze plan_tasks;
analyze plan_steps`

// The counts of the claims pgplan.ClaimsFixture and planSeed hold.
const (
	// planTable is every claim of the table.
	planTable = pgplan.FixtureLegion + pgplan.FixtureOther + 6
	// planLive is the live claims of project legion.
	planLive = pgplan.FixtureLive + 4
	// planTreeLive is the live claims of the tree LEGION-5: its four issues' twenty, LEGION-44's
	// suspended implementer and LEGION-45's two.
	planTreeLive = 23
	// planTreeClaims is every claim of the tree LEGION-5: its 23 live ones and LEGION-44's retired
	// tester. A read that names the tree beside the issue or the session may read through
	// claims_tree, which holds the tree's claims and no more.
	planTreeClaims = planTreeLive + 1
	// planProbed is the claims of every issue an issues row names, which a probe of the issues
	// rows reads at most: LEGION-1 to LEGION-40's 200, and LEGION-41 to LEGION-47's ten.
	planProbed = 210
)

const (
	planToken = claim.Token("legion-legion-legion-7-implementer")
	planIssue = "LEGION-7"
	planTree  = "LEGION-5"
)

// planFixture is a store over a sealed database of pgplan.ClaimsFixture and planSeed, whose one
// connection's statements its Meter measures.
type planFixture struct {
	st    *Store
	meter *pgplan.Meter
}

// seedDatabase writes seeds on the database dsn names, through a pool it closes.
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

// meteredStore is a store on dsn whose pool holds one connection with tracer on it.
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
	return &Store{pool: NewPool(raw)}
}

// newPlanFixture seeds a migrated clone with seeds and seals it (pgplan.Seal).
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

// newWriteFixture is newPlanFixture for a store call that writes claims: a roomy template
// (pgplan.Roomy), a copy of it for the store, and a copy for each measurement of a write.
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

// writesOnCopiesOf measures each write of a meter on a new copy of template (pgplan.WritesOn),
// through a pool of the store's own configuration that the measuring test closes.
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

// inTx runs body in a write transaction of f's store, which the meter's connection runs.
func (f *planFixture) inTx(ctx context.Context, body func(ctx context.Context, tx pgx.Tx) error) error {
	return Transact(ctx, f.st.pool, body)
}

// planBound holds a statement's scan limits and whether the planner may remove
// every claims relation from its plan.
type planBound struct {
	pgplan.Bound
	claimsMayBePruned bool
}

// planRow is one row of the store's plan rows: the inventory lines its call holds, in the order the
// call sends their statements, and the bound of each statement.
type planRow struct {
	keys   []string
	call   func(ctx context.Context, f *planFixture) error
	bounds []planBound
}

func one(key string, bound pgplan.Bound, call func(ctx context.Context, f *planFixture) error) planRow {
	return planRow{keys: []string{key}, call: call, bounds: []planBound{{Bound: bound}}}
}

// The bounds of the kinds of claims-statements.txt.
func scans(s ...pgplan.Scan) pgplan.Bound { return pgplan.Bound{Scans: s} }
func byTokenScan() pgplan.Scan {
	return pgplan.Scan{Index: "claims_pkey", Key: []string{"token"}, Rows: 1}
}
func byIssueScan(rows int64) pgplan.Scan {
	return pgplan.Scan{Index: "claims_issue", Key: []string{"issue", "project"}, Rows: rows}
}

// byTreeScan is a scan of claims_tree: the claims of one tree, which a read that names the tree
// beside an issue or a session may read through instead of its own index.
func byTreeScan(rows int64) pgplan.Scan {
	return pgplan.Scan{Index: "claims_tree", Key: []string{"tree"}, Rows: rows}
}
func byToken() pgplan.Bound           { return scans(byTokenScan()) }
func byIssue(rows int64) pgplan.Bound { return scans(byIssueScan(rows)) }

// byAgentTokens is the token kind's bound of a read of plan steps that resolves the own role of
// each distinct named agent those steps name (pods.AgentRolesSQL, pods.AgentRoleSQL): claims_pkey,
// one probe for each of the n distinct agent tokens, its loops summed, and one row for each. Every
// agent token planSeed's plan names has its claim, so a read that probes a token again, for
// another step that names it, reads that claim twice and exceeds the bound.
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

// runPlanRows runs each row on f, measured alone, and holds each statement its call sent that
// reads claims to the row's bound, in each plan form; and it answers the rows' inventory lines.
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

// inventoryLine is one catalog entry's key (package, function and order) and kind.
type inventoryLine struct {
	key  string
	kind string
}

// readInventory is each statement's line of claims-statements.txt, in the file's order.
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

// storeInventory is the keys of the inventory's internal/store lines, in the file's order,
// excluding migration sends and Store.BuildClaimIndexes' concurrent index statements, which are
// not runtime reads; the index build's own tests hold it.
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

// Each cataloged internal/store statement that reads claims reads it through its kind's index, with
// an equality on the index's key in each scan's condition, no sequential scan of claims and no lossy
// bitmap, and reads no more rows of claims than the keys it names hold, in its generic and its
// custom plan, on the fixture of
// 10,000 retired claims of other issues and trees. The rows of kind project and project-page run
// on the project fixture, and the writes of claims on copies of a roomy template; the rows' lines
// equal the inventory's. A Tx read that a standalone read runs in a read-only transaction of its
// own (LiveClaims and LiveClaimsTx, for one) has a row of each call, both under the Tx's line,
// since both send its statement.
func TestEveryStoreStatementThatReadsClaimsUsesItsIndex(t *testing.T) {
	t.Parallel()
	var keys []string
	t.Run("the fixture", func(t *testing.T) {
		keys = append(keys, runPlanRows(t, newPlanFixture(t, pgplan.ClaimsFixture, planSeed), fixtureRows(t))...)
	})
	t.Run("the project fixture", func(t *testing.T) {
		keys = append(keys, runPlanRows(t, newPlanFixture(t, pgplan.ProjectFixture), projectRows())...)
	})
	t.Run("the writes", func(t *testing.T) {
		keys = append(keys, runPlanRows(t, newWriteFixture(t, pgplan.ClaimsFixture, planSeed), writeRows())...)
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

// outOfWorkflow is the workflow's reading of a status out of the workflow, as the fixture writes
// one: done.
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
	release := byIssueScan(2)
	// A release mark names at most the issue's two fixture claims (readReleaseMark).
	mark := scans(pgplan.Scan{Index: "claims_pkey", Key: []string{"token"}, Rows: 2})
	// A decline of planIssue's pod pod that no path can read, with its two notices.
	const pod = "pod-plan"
	noReader := noReaderDeclineOf(t, planIssue, pod, at, PodReleaseLeftPodClose)
	return []planRow{
		one("internal/store ClaimTx 1", byToken(), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			_, err := ClaimTx(ctx, tx, planToken)
			return err
		})),
		one("internal/store IssueHasLiveRoleTx 1", byIssue(5), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			_, err := IssueHasLiveRoleTx(ctx, tx, "legion", planIssue)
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
		one("internal/store PodRecords.ClaimInReleaseBySession 1", scans(bySession(1), release), tx(func(ctx context.Context, tx pgx.Tx, f *planFixture) error {
			_, _, _, err := records(f).ClaimInReleaseBySession(ctx, tx, "ses-45a")
			return err
		})),
		one("internal/store PodRecords.ClaimInReleaseByToken 1", scans(byTokenScan(), release), tx(func(ctx context.Context, tx pgx.Tx, f *planFixture) error {
			_, _, _, err := records(f).ClaimInReleaseByToken(ctx, tx, "legion-legion-legion-45-implementer")
			return err
		})),
		one("internal/store ReadPhaseCompletion 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, _, err := ReadPhaseCompletion(ctx, f.st.Pool(), planToken)
			return err
		}),
		one("internal/store ReleasedClaimsOf 1", byIssue(2), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			_, err := ReleasedClaimsOf(ctx, tx, "legion", "LEGION-45")
			return err
		})),
		one("internal/store StoppingPauseTx 1", byToken(), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			_, err := StoppingPauseTx(ctx, tx, "legion", planIssue, planToken)
			return err
		})),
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
		one("internal/store Store.ClaimUnretired 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.ClaimUnretired(ctx, planToken)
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
		one("internal/store Store.HasLegacySandboxClaims 1",
			pgplan.Bound{SeqRows: planTable, Scans: []pgplan.Scan{{Index: "claims_project", Key: []string{"project"}, Rows: pgplan.FixtureLegion + 6}}},
			func(ctx context.Context, f *planFixture) error {
				_, err := f.st.HasLegacySandboxClaims(ctx, "legion")
				return err
			}),
		one("internal/store Store.IdlePods 1", liveOf(planLive), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.IdlePods(ctx, "legion")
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
		{
			keys: []string{"internal/store readReleaseMark 1", "internal/store releaseOvertaken 1",
				"internal/store Store.IssueReleaseStop 1"},
			bounds: []planBound{{Bound: mark}, {Bound: byIssue(2)}, {Bound: scans(byTokenScan(), release)}},
			call: func(ctx context.Context, f *planFixture) error {
				_, err := f.st.IssueReleaseStop(ctx, "legion", "LEGION-45", 5)
				return err
			},
		},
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
		one("internal/store Store.UnownedPods 1", byIssue(planProbed), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.UnownedPods(ctx, "legion", "legion", []string{"done"})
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
		one("internal/store Store.OwedLaunchesWithNoIssueRecord 1", byToken(), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.OwedLaunchesWithNoIssueRecord(ctx, Pause{ID: 1, Project: "LEGION", Since: at})
			return err
		}),
		one("internal/store Store.PausePodHoldOf 1", scans(byIssueScan(5), byTokenScan()), func(ctx context.Context, f *planFixture) error {
			_, _, err := f.st.PausePodHoldOf(ctx, "legion", planIssue)
			return err
		}),
		one("internal/store Store.PausePodHoldsSince 1", scans(byIssueScan(5), byTokenScan()), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.PausePodHoldsSince(ctx, "legion", at.Add(-24*time.Hour), time.Now(), []string{planIssue})
			return err
		}),
		one("internal/store Store.RecordClaimsTx 1",
			scans(pgplan.Scan{Index: "claims_live", Key: []string{"project"}, Rows: planLive}, byIssueScan(3)),
			tx(func(ctx context.Context, tx pgx.Tx, f *planFixture) error {
				_, err := f.st.RecordClaimsTx(ctx, tx, "legion", "LEGION", time.Now().UTC(), []string{"LEGION-44", "LEGION-46"})
				return err
			})),
		// The live claims of the project, read through claims_live, or the claims of the issues the
		// issues rows name, through claims_issue, where PostgreSQL drives the read from those rows:
		// either is bounded by its key.
		one("internal/store Store.ReleasedOwnersWithNoBackstop 1",
			scans(pgplan.Scan{Index: "claims_live", Key: []string{"project"}, Rows: planLive}, byIssueScan(planProbed)),
			func(ctx context.Context, f *planFixture) error {
				_, err := f.st.ReleasedOwnersWithNoBackstop(ctx, "legion")
				return err
			}),
		// The wake reads the stop of a pause first (StoppingPauseTx), then the claim by its token.
		{
			keys:   []string{"internal/store StoppingPauseTx 1", "internal/store Store.TakeDeliveryWake 1"},
			bounds: []planBound{{Bound: byToken()}, {Bound: byToken()}},
			call: func(ctx context.Context, f *planFixture) error {
				_, err := f.st.TakeDeliveryWake(ctx, "legion", planIssue, planToken, claim.RoleImplementer, 1, at, 0)
				return err
			},
		},
		one("internal/store Store.TreeLiveClaims 1",
			scans(pgplan.Scan{Index: "claims_live", Key: []string{"project", "tree"}, Rows: planTreeLive}),
			func(ctx context.Context, f *planFixture) error {
				_, err := f.st.TreeLiveClaims(ctx, "legion", planTree)
				return err
			}),
		{
			keys: []string{"internal/store readReleaseMark 1", "internal/store releaseOvertaken 1", "internal/store Store.issueRelease 1",
				"internal/store issueStopFences 1", "internal/store Store.issueRelease 2"},
			// The outbox read requires kind='supervise'. Its only claims subquery is inside
			// a disjoint kind IN (hook_prompt, cap_prompt, phase_ended) branch, so PostgreSQL
			// can remove every claims relation from the third statement's plan.
			bounds: []planBound{
				{Bound: mark},
				{Bound: byIssue(2)},
				{Bound: scans(byTokenScan(), release), claimsMayBePruned: true},
				{Bound: byIssue(2)},
				{Bound: byIssue(2)},
			},
			call: func(ctx context.Context, f *planFixture) error {
				_, err := f.st.issueRelease(ctx, "legion", IssueReleased{Issue: "LEGION-45", Tree: planTree, IssueGeneration: 1,
					TreeGeneration: 1, Row: 5}, outOfWorkflow, false)
				return err
			},
		},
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
			_, err := liveClaimsOf(ctx, tx, "legion")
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
			keys: []string{"internal/store readIdleView 1", "internal/store readIdleView 2", "internal/store readIdleView 3",
				"internal/store readIdleView 4"},
			bounds: []planBound{{Bound: byIssue(5)}, {Bound: byIssue(5)}, {Bound: scans(byTokenScan(), byIssueScan(5))}, {Bound: scans(byIssueScan(5), byTokenScan())}},
			call: tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
				_, err := readIdleView(ctx, tx, "legion", planIssue, nil)
				return err
			}),
		},
		// The reads of planSeed's plan steps, which resolve the own role of each distinct named
		// agent of the steps they reach (pods.AgentRolesSQL), among the fixture's 10,000 retired
		// claims of other issues: the keep of its pod reads its running steps, its implementer's
		// (task a) and implementer-2's (task c), since task b waits for its implementer; PlanAgents
		// reads every step, whose agents are the same two, the implementer the agent of tasks a and
		// b, while the key owner's steps name none.
		one("internal/store Store.PodKeepOf 1", byAgentTokens(2), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.PodKeepOf(ctx, "legion", "LEGION-41")
			return err
		}),
		one("internal/store Store.PlanAgents 1", byAgentTokens(2), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.PlanAgents(ctx, "legion", "LEGION-41")
			return err
		}),
		// The decline of planIssue's pod that no path can read writes the observation that a person's
		// confirmation of that pod needs, so the confirmation's rows follow it, before the failed read
		// of recordDecline 2 replaces the decline's reason.
		one("internal/store recordDecline 1", byIssue(5), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			_, err := recordDecline(ctx, tx, "legion", planIssue, noReader)
			return err
		})),
		// No claim of planIssue records a process, so the call reads the issue's claims once and
		// records the confirmation.
		one("internal/store Store.ConfirmPodRelease 1", byIssue(5), func(ctx context.Context, f *planFixture) error {
			_, _, err := f.st.ConfirmPodRelease(ctx, "legion", PodReleaseRequest{Issue: planIssue, PodUID: pod,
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
		// The claims of the issue a release suspended, named by their tokens beside the issue: either
		// key bounds the read.
		one("internal/store stillReleasedClaims 1", scans(byTokenScan(), byIssueScan(2)), tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
			_, err := stillReleasedClaims(ctx, tx, "legion", "LEGION-45", []string{"legion-legion-legion-45-implementer"})
			return err
		})),
		// A pause holds the pods of LEGION-7 and LEGION-8 (planSeed), so it refuses a project
		// release, and the refusal reads the claims of the two held pods' issues.
		one("internal/store heldPausePods 1", byIssue(10), func(ctx context.Context, f *planFixture) error {
			var paused *ProjectPausedError
			switch err := f.st.PauseRefusesProjectRelease(ctx, "LEGION"); {
			case errors.As(err, &paused):
				return nil
			case err == nil:
				return errors.New("the pause of LEGION refused no project release")
			default:
				return err
			}
		}),
		one("internal/store projectReleaseStopSet 1", liveOf(planLive), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.ProjectReleaseStopSet(ctx, "legion")
			return err
		}),
		// The take-over deletes the release marks that rows above read, and the refusal of a release
		// keeps it from running through StartProjectRelease here, so it runs alone in a transaction
		// this row rolls back. A mark names at most its issue's two fixture claims.
		one("internal/store takeOverIdleReleases 1", mark, func(ctx context.Context, f *planFixture) error {
			rolledBack := errors.New("the take-over is rolled back")
			err := f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := takeOverIdleReleases(ctx, tx, "legion"); err != nil {
					return err
				}
				return rolledBack
			})
			if errors.Is(err, rolledBack) {
				return nil
			}
			return err
		}),
		// The holds of LEGION-7 and LEGION-8 end here and in the next row, so these come last.
		one("internal/store endTreePausePodHoldsTx 1",
			scans(byIssueScan(10), pgplan.Scan{Index: "claims_tree", Key: []string{"tree"}, Rows: 2 * planTreeLive}),
			tx(func(ctx context.Context, tx pgx.Tx, _ *planFixture) error {
				return endTreePausePodHoldsTx(ctx, tx, "legion", planTree, at)
			})),
		one("internal/store Store.EndLivePausePodHold 1", byIssue(5), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.EndLivePausePodHold(ctx, "legion", planIssue, PausePodHoldResumed, at)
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
		one("internal/store Store.EveryClaimOfProjectTx 1", byProject(pgplan.ProjectLegion), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.EveryClaimOfProject(ctx, "legion")
			return err
		}),
		one("internal/store Store.EveryClaimOfProjectTx 1", byProject(pgplan.ProjectLegion), func(ctx context.Context, f *planFixture) error {
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				_, err := f.st.EveryClaimOfProjectTx(ctx, tx, "legion")
				return err
			})
		}),
		one("internal/store recordedNames 1", shown, func(ctx context.Context, f *planFixture) error {
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				_, _, _, err := recordedNames(ctx, tx, "legion", "LEGION", time.Now().UTC())
				return err
			})
		}),
		one("internal/store Store.LongClaimIssues 1", byProject(pgplan.ProjectLegion), func(ctx context.Context, f *planFixture) error {
			_, err := f.st.LongClaimIssues(ctx, "legion", 63)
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
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error { return upsertClaim(ctx, tx, written) })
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
			// The claim holds a standing mark earlier than the one asked for, so the update writes
			// nothing and the mark that stands is read in a statement of its own.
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
			// The claim holds a newer row's mark, so the update writes nothing and the mark the claim
			// holds is read in a statement of its own.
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

// The upsert of an existing claim and of a new token finds its conflict through claims_pkey alone,
// in each plan form, and scans no claim: the existing token conflicts once, and the new one not.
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
		if err := f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error { return upsertClaim(ctx, tx, written) }); err != nil {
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
