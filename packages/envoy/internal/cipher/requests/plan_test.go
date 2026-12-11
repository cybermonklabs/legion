package requests

// These are the executed /v1/pending and reuse statements, not EXPLAIN stand-ins.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const pendingPageIndex = "credential_requests_approver_page"

// hotReadFixture deliberately retains the million grants and ten thousand
// enrollments. Never run these cases on a developer pod's small PostgreSQL.
func hotReadFixture(t *testing.T) (*Machine, string, string) {
	t.Helper()
	return hotReadFixtureOn(t, storetest.Open(t))
}

// hotReadFixtureOn is hotReadFixture on st, a store on a fresh schema the test opened itself, such
// as one on a server of the test's own (storetest.OpenOn).
func hotReadFixtureOn(t *testing.T, st *store.Store) (*Machine, string, string) {
	t.Helper()
	m, holder, key, login := newAppFixtureOn(t, st)
	ctx := t.Context()
	request, err := m.Create(ctx, holder, signRequest(t, m, key, "read the deployment key", "DEEL_API_KEY"), "")
	if err != nil || request.RecordID == nil {
		t.Fatalf("pending seed: %+v %v", request, err)
	}
	pendingIDs := storetest.ClonePendingRecords(t, m.Store, *request.RecordID, 251)
	// Sparse clock-expired rows coexist with pending rows at equal timestamps.
	// Every sixth signed pending record, by page order, passes its deadline:
	// 41 expired and 210 pending. The million historical records stay granted.
	var expired []string
	for i := 5; i < len(pendingIDs); i += 6 {
		expired = append(expired, pendingIDs[i])
	}
	storetest.BulkFixture(t, m.Store, func(tx pgx.Tx) error {
		for _, sql := range []string{
			`create table hot_enrollments as select 1 i,id from enrollments
		 union all select i,gen_random_uuid() id from generate_series(2,10000) i`,
			`insert into enrollments (id,kind,runtime_id,operator,thumbprint,launcher_credential_id,lease_expires_at)
		 select h.id,'session','hot-history-'||h.i,e.operator,h.id::text,e.launcher_credential_id,now()+interval '1 day'
		 from hot_enrollments h cross join (select * from enrollments limit 1) e where h.i>1`,
			`create table hot_history as select g.i,gen_random_uuid() request_id,gen_random_uuid() grant_id,h.id enrollment_id
		 from generate_series(1,1000000) g(i) join hot_enrollments h on h.i=1+((g.i-1)%10000)`,
			`insert into credential_requests (id,body,kind,approver,enrollment_id,expires_at,created_at)
		 select replace(request_id::text,'-','')||replace(grant_id::text,'-',''),'historical','agent_secret',
		 case when i%10=0 then (select approver from credential_requests limit 1) else 'history@example.com' end,
		 enrollment_id,now()-interval '1 day',now()-interval '2 days' from hot_history`,
			`insert into requests (id,enrollment_id,record_id,reason,state,rules_version,lifetime_seconds,created_at)
		 select request_id,enrollment_id,replace(request_id::text,'-','')||replace(grant_id::text,'-',''),'hot-history','granted','v1',case when i%4=0 then 43200 else 900 end,
		 case when i%4=0 then (select applied_at from broker_schema_migrations where version=13)-interval '1 hour' else now()-interval '1 day' end from hot_history`,
			`insert into request_secrets (request_id,name,decision,source) select request_id,'HISTORY_KEY','automatic','memory' from hot_history`,
			`insert into grants (id,request_id,enrollment_id,created_at,expires_at,revoked_at,revoked_by)
		 select grant_id,request_id,enrollment_id,now()-i*interval '1 millisecond',now()-interval '1 hour',
		 case when i%2=0 then now() end,case when i%2=0 then 'broker' end from hot_history`,
		} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `update requests set pending_expires_at=now()-interval '1 hour' where record_id=any($1::text[])`, expired)
		return err
	})
	initReuseSeedSequence(t, ctx, m.Store.Pool)
	seedReuseGroup(t, ctx, m.Store.Pool, holder, time.Now(), reuseSeedGroup{copies: 1, states: []string{"granted"}, lifetimes: []string{"900"}, nameSets: []string{"LIVE_A,LIVE_B"}, grantKinds: []string{"live,live_session"}})
	seedReuseGroup(t, ctx, m.Store.Pool, holder, time.Now(), reuseSeedGroup{copies: 10000, states: []string{"granted"}, lifetimes: []string{"900"}, nameSets: []string{"HISTORY_KEY"}, grantKinds: []string{"expired"}})
	var grants, enrollments int
	if err := m.Store.Pool.QueryRow(ctx, `select (select count(*) from grants),(select count(*) from enrollments)`).Scan(&grants, &enrollments); err != nil {
		t.Fatal(err)
	}
	if grants < 1000000 || enrollments != 10000 {
		t.Fatalf("corpus grants=%d enrollments=%d", grants, enrollments)
	}
	population := map[string]int{}
	rows, err := m.Store.Pool.Query(ctx, `select coalesce(s.state,'none'), count(*) from credential_requests cr
		left join requests req on req.record_id=cr.id
		cross join lateral (select `+recordStateSQL+` as state offset 0) s
		where cr.approver=$1 group by 1`, login)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var state string
		var count int
		if err := rows.Scan(&state, &count); err != nil {
			t.Fatal(err)
		}
		population[state] = count
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(expired) != 41 || population["pending"] != 210 || population["expired"] != 41 || population["none"] != 100000 || len(population) != 3 {
		t.Fatalf("approver population = %v with %d chosen expired; want 210 pending, 41 expired and 100000 decided historical records", population, len(expired))
	}
	if _, err := m.Store.Pool.Exec(ctx, `analyze grants,requests,request_secrets,enrollments,credential_requests,credential_request_events,credential_request_dismissals`); err != nil {
		t.Fatal(err)
	}
	return m, holder, login
}

// ownServerSettings are the settings logServerSettings logs whatever their source: those that
// decide how a plan runs and how much of what it reads the server keeps cached.
var ownServerSettings = []string{
	"server_version", "shared_buffers", "work_mem", "jit", "fsync", "autovacuum",
	"plan_cache_mode", "max_parallel_workers_per_gather",
}

// logServerSettings logs the settings a session on st's database starts with, read from
// pg_settings: each of ownServerSettings and every other one whose source is not the server's
// default, so a measurement's log shows the server it ran on.
func logServerSettings(t *testing.T, st *store.Store) {
	t.Helper()
	rows, err := st.Pool.Query(t.Context(), `select name, setting, coalesce(unit, ''), source from pg_settings
		where name = any($1) or source <> 'default' order by name`, ownServerSettings)
	if err != nil {
		t.Fatalf("read the server's settings: %v", err)
	}
	settings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var name, setting, unit, source string
		err := row.Scan(&name, &setting, &unit, &source)
		return fmt.Sprintf("%s setting=%q unit=%q source=%q", name, setting, unit, source), err
	})
	if err != nil {
		t.Fatalf("read the server's settings: %v", err)
	}
	t.Logf("server settings (pg_settings):\n\t%s", strings.Join(settings, "\n\t"))
}

// applyHotReadIndex runs the supplied source build's actual migration entry.
// Concurrent-index selection is made from these external plans, not an
// unmeasured developer-pod guess. The block assertions remain unconditional.
func applyHotReadIndex(t *testing.T, m *Machine) {
	t.Helper()
	binary := os.Getenv("HOT_READS_BROKER_BIN")
	if binary == "" {
		t.Fatal("HOT_READS_BROKER_BIN must name this source's cipherd executable, built outside the test pod")
	}
	cmd := exec.CommandContext(t.Context(), binary, "migrate")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR"), "BROKER_DATABASE_URL=" + m.Store.Pool.Config().ConnString()}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cipherd migrate: %v\n%s", err, out)
	}
	t.Logf("migration executable=%s output=%s", binary, out)
}

func planBlocks(t testing.TB, label string, plan json.RawMessage) float64 {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	if len(nodes) == 0 {
		t.Fatal("EXPLAIN returned no root")
	}
	explaintest.LogPlan(t, label, plan)
	t.Logf("%s raw EXPLAIN=%s", label, plan)
	return nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks
}

func requireFewerThanFiftyBlocks(t testing.TB, label string, plan json.RawMessage) {
	t.Helper()
	if blocks := planBlocks(t, label, plan); blocks >= 50 {
		t.Errorf("%s read %.0f whole-statement shared hit+read blocks, want <50", label, blocks)
	}
}

func sqlParameter(value any) (string, string) {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	switch v := value.(type) {
	case nil:
		return "int", "null"
	case string:
		return "text", quote(v)
	case []string:
		var values []string
		for _, s := range v {
			values = append(values, quote(s))
		}
		return "text[]", "array[" + strings.Join(values, ",") + "]::text[]"
	case bool:
		return "boolean", fmt.Sprint(v)
	case time.Time:
		return "timestamptz", quote(v.Format(time.RFC3339Nano))
	default:
		return "int", fmt.Sprint(v)
	}
}

// hotParameters is the parameter types and SQL literals a generic plan of the statement named name
// is prepared and executed with: each argument's sqlParameter, the first a uuid in a reuse statement.
func hotParameters(name string, args []any) (types, literals []string) {
	types, literals = make([]string, len(args)), make([]string, len(args))
	for i, arg := range args {
		types[i], literals[i] = sqlParameter(arg)
	}
	if strings.Contains(name, "reuse") {
		types[0] = "uuid"
	}
	return types, literals
}

// hotPlans measures generic/custom/default settings without forcing an index or
// disabling sequential scans. All three retain every measured join/predicate.
func hotPlans(t *testing.T, m *Machine, name, query string, args []any) []namedPlan {
	t.Helper()
	types, literals := hotParameters(name, args)
	conn, err := m.Store.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	t.Logf("statement=%s sha256=%x SQL=%s bindings=%v", name, sha256.Sum256([]byte(query)), query, literals)
	return []namedPlan{
		{name + "/custom", explaintest.AnalyzedPlanUnder(t, t.Context(), m.Store.Pool, query, []string{"set local plan_cache_mode=force_custom_plan"}, args...)},
		{name + "/generic", explaintest.AnalyzedGenericPlan(t, t.Context(), conn, "hot_read_probe", query, types, literals)},
		{name + "/default", explaintest.AnalyzedPlanUnder(t, t.Context(), m.Store.Pool, query, nil, args...)},
	}
}

func TestReuseReadsFewerThanFiftyBlocks(t *testing.T) {
	t.Parallel()
	m, holder, _ := hotReadFixture(t)
	applyHotReadIndex(t, m)
	statement := captureReuseLookupQuery(t, m.Store, "00000000-0000-4000-8000-000000000000")
	for _, plan := range hotPlans(t, m, "reuse", statement, []any{holder, 900}) {
		requireFewerThanFiftyBlocks(t, plan.name, plan.plan)
	}
	control := explaintest.AnalyzedPlanUnder(t, t.Context(), m.Store.Pool, statement, []string{"drop index grants_enrollment_live_expiry"}, holder, 900)
	explaintest.RequireControlFails(t, "reuse block bound", "dropped grant index", "an indexed read from a history scan", control, func(tb testing.TB) { requireFewerThanFiftyBlocks(tb, "dropped grant index", control) })
}

type pendingPlanCase struct {
	name, query string
	args        []any
	states      PendingStates
}

func pendingPlanCases(t *testing.T, m *Machine, login string) []pendingPlanCase {
	t.Helper()
	var cases []pendingPlanCase
	for _, shape := range []struct {
		name   string
		states PendingStates
	}{{"legacy_filter", PendingStates{}}, {"states", PendingStates{Pending: true, Expired: true}}} {
		page, after, err := m.PendingPageForApprover(t.Context(), login, shape.states, MaxPendingPage, "")
		if err != nil || len(page) != MaxPendingPage || after == "" {
			t.Fatalf("%s first visible page = %d rows, continuation %q: %v", shape.name, len(page), after, err)
		}
		key, err := decodePendingCursor(after, login, shape.states)
		if err != nil {
			t.Fatal(err)
		}
		for _, position := range []struct {
			name string
			key  pendingKey
		}{{"first", pendingKey{}}, {"after", key}} {
			query, args := pendingPageStatement(login, m.groupApprovers(login, true), shape.states, position.key, MaxPendingPage+1)
			cases = append(cases, pendingPlanCase{name: shape.name + "_" + position.name, query: query, args: args, states: shape.states})
		}
	}
	states := PendingStates{Pending: true}
	page, after, err := m.PendingPageForApprover(t.Context(), login, states, MaxPendingPage, "")
	if err != nil || len(page) != MaxPendingPage || after == "" {
		t.Fatalf("visible_101_lookahead first visible page = %d rows, continuation %q: %v", len(page), after, err)
	}
	query, args := pendingPageStatement(login, m.groupApprovers(login, true), states, pendingKey{}, MaxPendingPage+1)
	return append(cases, pendingPlanCase{name: "visible_101_lookahead", query: query, args: args, states: states})
}

func TestThePendingListReadsFewerThanFiftyBlocks(t *testing.T) {
	t.Parallel()
	m, _, login := hotReadFixture(t)
	applyHotReadIndex(t, m)
	for _, c := range pendingPlanCases(t, m, login) {
		t.Run(c.name, func(t *testing.T) {
			for _, plan := range hotPlans(t, m, c.name, c.query, c.args) {
				requireFewerThanFiftyBlocks(t, plan.name, plan.plan)
			}
		})
	}
}

// warmedModes are the plan modes measureWarmed measures a pair in: hotPlans' three, in its order.
var warmedModes = []string{"custom", "generic", "default"}

// warmedStatement is one statement of a pair measureWarmed measures: its role in the pair ("base"
// or "head"), its SQL with the arguments a custom or a default plan binds, the parameter types and
// literals its generic plan is prepared and executed with (hotParameters), and its SHA-256
// fingerprint.
type warmedStatement struct {
	role, sql       string
	args            []any
	types, literals []string
	fingerprint     [sha256.Size]byte
}

// newWarmedStatement is sql as role of the pair label, logged once with its fingerprint and
// bindings. label picks the parameter types, as hotPlans' name does.
func newWarmedStatement(t *testing.T, label, role, sql string, args []any) warmedStatement {
	t.Helper()
	types, literals := hotParameters(label, args)
	s := warmedStatement{role: role, sql: sql, args: args, types: types, literals: literals, fingerprint: sha256.Sum256([]byte(sql))}
	t.Logf("statement=%s/%s sha256=%x SQL=%s bindings=%v", label, role, s.fingerprint, sql, literals)
	return s
}

// warmed is what measureWarmed measured of a pair in one mode: the blocks base and head read, each
// the same in both of its measured runs, and head's last plan, which a control's failure prints.
type warmed struct {
	base, head float64
	headPlan   json.RawMessage
}

// measureWarmed measures the pair base and head in plan mode mode on a connection of its own,
// which no other measurement uses. A statement's first run on a backend can read catalog blocks
// that no later run there reads again, such as those of the first sort of text on that backend,
// so a single run measures the backend's history and not the statement. So base and head run
// once each and are not judged, and then base (b1), head (h2), head (h3) and base (b4) are
// measured. Each run is logged with its slot, whether it is judged, its blocks, the backend's
// process ID and the statement's fingerprint and bindings. Where b1 and b4 or h2 and h3 differ it
// logs each plan node of each of the four judged runs, by its position, its parent's, its type
// with the relation it reads where it reads one (explaintest.Node.String) and its shared hit and
// read blocks, so the log shows which node gained the blocks; then it fails t with the
// measurement's own failure, never a statement's or a control's, and answers false.
func measureWarmed(t *testing.T, m *Machine, label, mode string, base, head warmedStatement) (warmed, bool) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.ConnectConfig(ctx, m.Store.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open %s's %s connection: %v", label, mode, err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := conn.Close(closeCtx); err != nil {
			t.Errorf("close %s's %s connection: %v", label, mode, err)
		}
	}()
	// The process ID is the one the server sent at startup (BackendKeyData), so no statement but
	// the measured ones runs on the connection.
	pid := conn.PgConn().PID()
	if pid == 0 {
		t.Fatalf("%s's %s connection names no backend process ID", label, mode)
	}
	runs := []struct {
		slot      string
		judged    bool
		statement warmedStatement
		blocks    float64
		plan      json.RawMessage
	}{
		{slot: "first_base", statement: base},
		{slot: "first_head", statement: head},
		{slot: "b1", judged: true, statement: base},
		{slot: "h2", judged: true, statement: head},
		{slot: "h3", judged: true, statement: head},
		{slot: "b4", judged: true, statement: base},
	}
	for i := range runs {
		run, s := &runs[i], runs[i].statement
		switch mode {
		case "custom":
			run.plan = explaintest.AnalyzedPlanUnder(t, ctx, conn, s.sql, []string{"set local plan_cache_mode=force_custom_plan"}, s.args...)
		case "generic":
			run.plan = explaintest.AnalyzedGenericPlan(t, ctx, conn, "hot_read_probe", s.sql, s.types, s.literals)
		case "default":
			run.plan = explaintest.AnalyzedPlanUnder(t, ctx, conn, s.sql, nil, s.args...)
		default:
			t.Fatalf("unknown plan mode %q", mode)
		}
		run.blocks = planBlocks(t, label+"/"+s.role+"/"+mode+"/"+run.slot, run.plan)
		t.Logf("case=%s mode=%s slot=%s judged=%t blocks=%.0f pid=%d statement=%s sha256=%x bindings=%v",
			label, mode, run.slot, run.judged, run.blocks, pid, s.role, s.fingerprint, s.literals)
	}
	b1, h2, h3, b4 := runs[2], runs[3], runs[4], runs[5]
	if b1.blocks != b4.blocks || h2.blocks != h3.blocks {
		// A node's blocks include its subtree's (explaintest.Node), so the node that gained them
		// is the deepest one whose counts differ between the two runs of one statement.
		for _, run := range runs {
			if !run.judged {
				continue
			}
			for at, node := range explaintest.Nodes(t, run.plan) {
				t.Logf("case=%s mode=%s slot=%s node=%d parent=%d plan_node=%q shared_hit=%.0f shared_read=%.0f",
					label, mode, run.slot, at, node.Parent, node, node.SharedHitBlocks, node.SharedReadBlocks)
			}
		}
		t.Errorf("unstable measurement of %s in %s mode on backend %d: base read %.0f blocks as b1 and %.0f as b4, head %.0f as h2 and %.0f as h3",
			label, mode, pid, b1.blocks, b4.blocks, h2.blocks, h3.blocks)
		return warmed{}, false
	}
	return warmed{base: b1.blocks, head: h2.blocks, headPlan: h3.plan}, true
}

// requireNoMoreBlocksThanBase fails t where head, the blocks the changed statement label read, is
// more than base, the blocks its actual merge-base counterpart read in the same measurement.
func requireNoMoreBlocksThanBase(t testing.TB, label string, head, base float64) {
	t.Helper()
	if head > base {
		t.Errorf("%s read %.0f blocks; actual merge-base counterpart read %.0f", label, head, base)
	}
}

// hotReadsComparisonDatabaseURLEnv names the Postgres server that only
// TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase uses. CI's leg 2 starts it as
// a second service from the shared server's image (.github/ci-notes/ci-job-envoy-go.md, "Why leg
// 2 starts a second Postgres service").
const hotReadsComparisonDatabaseURLEnv = "HOT_READS_COMPARISON_DATABASE_URL"

// serverVersion is a server's server_version and server_version_num settings.
type serverVersion struct {
	version string
	num     int
}

// major is the server's major version, server_version_num / 10000, as for every release since 10.
func (v serverVersion) major() int { return v.num / 10000 }

// readServerVersion reads server_version and server_version_num on the server databaseURL names,
// on a plain connection of its own whose connect waits until the test binary's deadline
// (testdb.WithConnectDeadline), closed before it returns. env is the variable that names the
// server, for a failure to name it.
func readServerVersion(t *testing.T, env, databaseURL string) serverVersion {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL))
	if err != nil {
		t.Fatalf("connect to the %s server: %v", env, err)
	}
	defer func() {
		if err := conn.Close(ctx); err != nil {
			t.Errorf("close the %s server's connection: %v", env, err)
		}
	}()
	var v serverVersion
	if err := conn.QueryRow(ctx, `select current_setting('server_version'), current_setting('server_version_num')::int`).Scan(&v.version, &v.num); err != nil {
		t.Fatalf("read the %s server's version: %v", env, err)
	}
	return v
}

// TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase holds each changed read, with
// the new page index dropped, to reading no more shared blocks than its actual merge-base
// counterpart in each plan mode, the two measured on one warmed connection of their own
// (measureWarmed). Two copies of the head reuse statement that read more must fail the same
// comparison under the same measurement: one without its lateral barrier, and one whose names
// join no index serves.
//
// The fixture is built on a Postgres server that no other test or test binary uses, the one
// HOT_READS_COMPARISON_DATABASE_URL names, through storetest.OpenOn: on a server the package's
// other tests share, their work beside the measurement can make repeated runs of one statement on
// one connection read different blocks. An unset or empty HOT_READS_COMPARISON_DATABASE_URL skips
// the test, and fails it on GitHub Actions (testdb.SkipOutsideCI). Before the fixture is built,
// the test reads server_version and server_version_num on that server and on the
// BROKER_TEST_DATABASE_URL one, logs both, and fails where their majors (server_version_num /
// 10000) differ: the comparison counts only on the shared server's major. The dedicated server's
// settings are logged before the fixture is built.
func TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase(t *testing.T) {
	t.Parallel()
	baseline := baselineReadQueries(t)
	dedicated := os.Getenv(hotReadsComparisonDatabaseURLEnv)
	if dedicated == "" {
		testdb.SkipOutsideCI(t, "%s must name the Postgres server that only this comparison uses", hotReadsComparisonDatabaseURLEnv)
	}
	shared := os.Getenv(storetest.DatabaseURLEnv)
	if shared == "" {
		t.Skip(storetest.DatabaseURLEnv + " must be set to run Postgres-backed broker tests")
	}
	server, err := url.Parse(dedicated)
	if err != nil {
		// url.Parse's error can quote the URL's password, so none of it is printed.
		t.Fatalf("%s does not parse", hotReadsComparisonDatabaseURLEnv)
	}
	dedicatedVersion := readServerVersion(t, hotReadsComparisonDatabaseURLEnv, dedicated)
	sharedVersion := readServerVersion(t, storetest.DatabaseURLEnv, shared)
	t.Logf("server versions: %s server_version=%q server_version_num=%d; %s server_version=%q server_version_num=%d",
		hotReadsComparisonDatabaseURLEnv, dedicatedVersion.version, dedicatedVersion.num,
		storetest.DatabaseURLEnv, sharedVersion.version, sharedVersion.num)
	if dedicatedVersion.major() != sharedVersion.major() {
		t.Fatalf("the %s server runs PostgreSQL major %d (%s) and the %s server major %d (%s): the comparison counts only on the shared server's major",
			hotReadsComparisonDatabaseURLEnv, dedicatedVersion.major(), dedicatedVersion.version,
			storetest.DatabaseURLEnv, sharedVersion.major(), sharedVersion.version)
	}
	st := storetest.OpenOn(t, *server)
	logServerSettings(t, st)
	m, holder, login := hotReadFixtureOn(t, st)
	if _, err := m.Store.Pool.Exec(t.Context(), `drop index if exists `+pendingPageIndex); err != nil {
		t.Fatal(err)
	}
	var exists bool
	if err := m.Store.Pool.QueryRow(t.Context(), `select to_regclass($1) is not null`, pendingPageIndex).Scan(&exists); err != nil || exists {
		t.Fatalf("new index absence=%t: %v", !exists, err)
	}
	t.Logf("catalog absence: %s absent", pendingPageIndex)
	if _, err := m.Store.Pool.Exec(t.Context(), `analyze grants,requests,request_secrets,enrollments,credential_requests`); err != nil {
		t.Fatal(err)
	}
	requirePendingEquality(t, m, baseline, login)
	cases := []struct {
		name, base, head   string
		baseArgs, headArgs []any
	}{
		{"reuse", baseline["reuseLookupQuery"], reuseLookupQuery, []any{holder, 900}, []any{holder, 900}},
		{"complete_legacy", baseline["pendingForApproverQuery"], pendingForApproverQuery, []any{login, "anyone", []string{}}, []any{login, "anyone", []string{}}},
		{"complete_states", baseline["pendingOrExpiredForApproverQuery"], pendingOrExpiredForApproverQuery, []any{login, "anyone", []string{}, true, true}, []any{login, "anyone", []string{}, true, true}},
	}
	for _, page := range pendingPlanCases(t, m, login) {
		var name string
		switch page.query {
		case pendingPageFirstQuery:
			name = "pendingPageFirstQuery"
		case pendingPageAfterQuery:
			name = "pendingPageAfterQuery"
		case pendingStatesPageFirstQuery:
			name = "pendingStatesPageFirstQuery"
		case pendingStatesPageAfterQuery:
			name = "pendingStatesPageAfterQuery"
		default:
			t.Fatalf("no baseline counterpart name for executed page %s", page.name)
		}
		query, paged := baseline[name]
		args := page.args
		if !paged {
			// Only a baseline without a page API uses its actual complete statement.
			// Do not add a page predicate or limit to that historical counterpart.
			name = "pendingForApproverQuery"
			args = []any{login, "anyone", m.groupApprovers(login, true)}
			if page.states != (PendingStates{}) {
				name = "pendingOrExpiredForApproverQuery"
				args = append(args, page.states.Pending, page.states.Expired)
			}
			query = baseline[name]
		}
		cases = append(cases, struct {
			name, base, head   string
			baseArgs, headArgs []any
		}{page.name, query, page.query, args, page.args})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := newWarmedStatement(t, c.name, "base", c.base, c.baseArgs)
			head := newWarmedStatement(t, c.name, "head", c.head, c.headArgs)
			for _, mode := range warmedModes {
				if w, stable := measureWarmed(t, m, c.name, mode, base, head); stable {
					requireNoMoreBlocksThanBase(t, c.name+"/head/"+mode, w.head, w.base)
				}
			}
		})
	}
	// The unindexed copy compares request_secrets' uuid as text, which no index of it keys, so each
	// matched request's names are read from every request's, the million historical ones included.
	// It must answer what the head statement answers, so that what it changes is the cost alone.
	unindexed := replaceOnce(t, "unindexed reuse names join", reuseLookupQuery, "s.request_id=r.id", "s.request_id::text=r.id::text")
	headRows := runReuseLookup(t, t.Context(), m.Store.Pool, reuseLookupQuery, holder, new(900))
	if len(headRows) == 0 {
		t.Fatal("the head reuse statement answered no row for the holder and 900, so its unindexed copy's answer would prove nothing")
	}
	if controlRows := runReuseLookup(t, t.Context(), m.Store.Pool, unindexed, holder, new(900)); !slices.EqualFunc(headRows, controlRows, reuseCandidateRow.equal) {
		t.Fatalf("the unindexed names join answered %v and the head reuse statement %v: the control must give the same answer at a higher cost", controlRows, headRows)
	}
	t.Logf("the unindexed names join answers the head reuse statement's %d rows: %v", len(headRows), headRows)
	for _, control := range []struct{ name, sql, cannotTell string }{
		{
			"reuse without its lateral barrier",
			replaceOnce(t, "removed reuse lateral barrier", reuseLookupQuery, "offset 0", ""),
			"a read of each live grant's own request from a join the planner pulls up over the enrollment's request history",
		},
		{
			"reuse with an unindexed names join",
			unindexed,
			"a keyed read of each matched request's names from a scan of every request's names, history included",
		},
	} {
		t.Run(control.name, func(t *testing.T) {
			base := newWarmedStatement(t, control.name, "base", baseline["reuseLookupQuery"], []any{holder, 900})
			head := newWarmedStatement(t, control.name, "head", control.sql, []any{holder, 900})
			for _, mode := range warmedModes {
				w, stable := measureWarmed(t, m, control.name, mode, base, head)
				if !stable {
					continue
				}
				explaintest.RequireControlFails(t, "no-index comparison/"+mode, control.name, control.cannotTell, w.headPlan, func(tb testing.TB) {
					requireNoMoreBlocksThanBase(tb, control.name+"/head/"+mode, w.head, w.base)
				})
			}
		})
	}
}
