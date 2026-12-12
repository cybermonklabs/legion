package requests

// These are the executed /v1/pending and reuse statements, not EXPLAIN stand-ins.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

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
	accountingDisableVacuum(t, st)
	m, holder, key, login := newAppFixtureOn(t, st)
	ctx := t.Context()
	stages := storetest.NewSetupStages(t, "hot_read_fixture")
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
		for _, statement := range []struct{ name, sql string }{
			{"hot_enrollments", `create table hot_enrollments with (autovacuum_enabled=false) as select 1 i,id from enrollments
		 union all select i,gen_random_uuid() id from generate_series(2,10000) i`},
			{"enrollments", `insert into enrollments (id,kind,runtime_id,operator,thumbprint,launcher_credential_id,lease_expires_at)
		 select h.id,'session','hot-history-'||h.i,e.operator,h.id::text,e.launcher_credential_id,now()+interval '1 day'
		 from hot_enrollments h cross join (select * from enrollments limit 1) e where h.i>1`},
			{"hot_history", `create table hot_history with (autovacuum_enabled=false) as select g.i,gen_random_uuid() request_id,gen_random_uuid() grant_id,h.id enrollment_id
		 from generate_series(1,1000000) g(i) join hot_enrollments h on h.i=1+((g.i-1)%10000)`},
			{"credential_requests", `insert into credential_requests (id,body,kind,approver,enrollment_id,expires_at,created_at)
		 select replace(request_id::text,'-','')||replace(grant_id::text,'-',''),'historical','agent_secret',
		 case when i%10=0 then (select approver from credential_requests limit 1) else 'history@example.com' end,
		 enrollment_id,now()-interval '1 day',now()-interval '2 days' from hot_history`},
			{"requests", `insert into requests (id,enrollment_id,record_id,reason,state,rules_version,lifetime_seconds,created_at)
		 select request_id,enrollment_id,replace(request_id::text,'-','')||replace(grant_id::text,'-',''),'hot-history','granted','v1',case when i%4=0 then 43200 else 900 end,
		 case when i%4=0 then (select applied_at from broker_schema_migrations where version=13)-interval '1 hour' else now()-interval '1 day' end from hot_history`},
			{"request_secrets", `insert into request_secrets (request_id,name,decision,source) select request_id,'HISTORY_KEY','automatic','memory' from hot_history`},
			{"grants", `insert into grants (id,request_id,enrollment_id,created_at,expires_at,revoked_at,revoked_by)
		 select grant_id,request_id,enrollment_id,now()-i*interval '1 millisecond',now()-interval '1 hour',
		 case when i%2=0 then now() end,case when i%2=0 then 'broker' end from hot_history`},
			{"bulk_fixture_affected", `insert into bulk_fixture_affected(record_id)
		 select replace(request_id::text,'-','')||replace(grant_id::text,'-','') from hot_history on conflict do nothing`},
		} {
			if err := stages.Exec(statement.name, tx, statement.sql); err != nil {
				return err
			}
		}
		return stages.Exec("expired_update", tx, `with changed as (
			update requests set pending_expires_at=now()-interval '1 hour' where record_id=any($1::text[]) returning record_id
		) insert into bulk_fixture_affected(record_id) select record_id from changed on conflict do nothing`, expired)
	})
	if err := stages.Run("initReuseSeedSequence", func() error {
		initReuseSeedSequence(t, ctx, m.Store.Pool)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := stages.Run("seedReuseGroup_live", func() error {
		seedReuseGroup(t, ctx, m.Store.Pool, holder, time.Now(), reuseSeedGroup{copies: 1, states: []string{"granted"}, lifetimes: []string{"900"}, nameSets: []string{"LIVE_A,LIVE_B"}, grantKinds: []string{"live,live_session"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := stages.Run("seedReuseGroup_history", func() error {
		seedReuseGroup(t, ctx, m.Store.Pool, holder, time.Now(), reuseSeedGroup{copies: 10000, states: []string{"granted"}, lifetimes: []string{"900"}, nameSets: []string{"HISTORY_KEY"}, grantKinds: []string{"expired"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var grants, enrollments int
	if err := stages.Run("counts", func() error {
		return m.Store.Pool.QueryRow(ctx, `select (select count(*) from grants),(select count(*) from enrollments)`).Scan(&grants, &enrollments)
	}); err != nil {
		t.Fatal(err)
	}
	if grants < 1000000 || enrollments != 10000 {
		t.Fatalf("corpus grants=%d enrollments=%d", grants, enrollments)
	}
	population := map[string]int{}
	if err := stages.Run("population", func() error {
		rows, err := m.Store.Pool.Query(ctx, `select coalesce(s.state,'none'), count(*) from credential_requests cr
		left join requests req on req.record_id=cr.id
		cross join lateral (select `+recordStateSQL+` as state offset 0) s
		where cr.approver=$1 group by 1`, login)
		if err != nil {
			return err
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
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if len(expired) != 41 || population["pending"] != 210 || population["expired"] != 41 || population["none"] != 100000 || len(population) != 3 {
		t.Fatalf("approver population = %v with %d chosen expired; want 210 pending, 41 expired and 100000 decided historical records", population, len(expired))
	}
	if err := stages.Run("analyze", func() error {
		_, err := m.Store.Pool.Exec(ctx, `analyze grants,requests,request_secrets,enrollments,credential_requests,credential_request_events,credential_request_dismissals`)
		return err
	}); err != nil {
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

func TestReuseReadsWithinTheWholeCallAllowance(t *testing.T) {
	t.Parallel()
	m, _, _ := hotReadFixture(t)
	runReusePlanCases(t, m.Store, 10000)
	reuseCallControl(t, m.Store)
}

type pendingPlanCase struct {
	name          string
	states        PendingStates
	key           pendingKey
	limit         int
	selectionOnly bool
	statements    []explaintest.Statement
}

func pendingPlanCases(t *testing.T, m *Machine, login string) []pendingPlanCase {
	t.Helper()
	groups := m.groupApprovers(login, true)
	var cases []pendingPlanCase
	for _, shape := range []struct {
		name   string
		states PendingStates
	}{{"legacy_filter", PendingStates{}}, {"pending", PendingStates{Pending: true}}, {"expired", PendingStates{Expired: true}}, {"states", PendingStates{Pending: true, Expired: true}}, {"visible_101_lookahead", PendingStates{Pending: true}}} {
		limit := MaxPendingPage
		if shape.states == (PendingStates{Expired: true}) {
			limit = 20
		}
		_, after, err := m.PendingPageForApprover(t.Context(), login, shape.states, limit, "")
		if err != nil || after == "" {
			t.Fatalf("%s first batch continuation %q: %v", shape.name, after, err)
		}
		key, err := decodePendingCursor(after, login, shape.states)
		if err != nil {
			t.Fatal(err)
		}
		for _, position := range []struct {
			name string
			key  pendingKey
		}{{"first", pendingKey{}}, {"after", key}} {
			if shape.name == "visible_101_lookahead" {
				if position.name == "after" {
					continue
				}
				// Keep the selection-only 101-candidate comparison separate from
				// the actual page's selection and authoritative loading below.
				query := pendingSelections[pendingSelectionShape{states: shape.states}]
				args := []any{pendingIdentities(login, groups), MaxPendingPage + 1, store.PendingMembershipGeneration}
				cases = append(cases, pendingPlanCase{name: shape.name + "_" + position.name, states: shape.states, key: position.key, limit: limit, selectionOnly: true, statements: []explaintest.Statement{{SQL: query, Args: args}}})
				continue
			}
			trace := &accountingTracer{active: map[uint32]bool{}}
			restore := accountingTracePool(t, m, "default", trace)
			cursor := ""
			if position.key.ID != "" {
				cursor = encodePendingCursor(position.key, login, shape.states)
			}
			_, continuation, err := m.PendingPageForApprover(t.Context(), login, shape.states, limit, cursor)
			sent := trace.take()
			restore()
			if err != nil || continuation == "" || len(sent) != 4 {
				t.Fatalf("%s/%s capture: statements=%+v continuation=%q err=%v", shape.name, position.name, sent, continuation, err)
			}
			actual := []explaintest.Statement{sent[1].Statement, sent[2].Statement}
			cases = append(cases, pendingPlanCase{name: shape.name + "_" + position.name, states: shape.states, key: position.key, limit: limit, statements: actual})
		}
	}
	return cases
}

// warmedModes are the plan modes measureWarmed measures a pair in: hotPlans' three, in its order.
var warmedModes = []string{"custom", "generic", "default"}

// warmedStatement is one actual statement of a logical base/head read. Bindings
// are encoded by explaintest using the parameter types PostgreSQL inferred.
type warmedStatement struct {
	role, sql   string
	args        []any
	fingerprint [sha256.Size]byte
}

// newWarmedStatement records SQL, fingerprint and exact bindings once.
func newWarmedStatement(t *testing.T, label, role, sql string, args []any) warmedStatement {
	t.Helper()
	s := warmedStatement{role: role, sql: sql, args: args, fingerprint: sha256.Sum256([]byte(sql))}
	bindings, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("statement=%s/%s sha256=%x SQL=%s bindings=%s", label, role, s.fingerprint, sql, bindings)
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
func measureWarmed(t *testing.T, m *Machine, observer *readCollection, label, mode string, base, head []warmedStatement) (warmed, bool) {
	t.Helper()
	ctx := t.Context()
	observer.requireStatements(t, base, head)
	conn, lifetime, err := observer.connect(ctx, m.Store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("open %s's %s connection: %s", label, mode, readObservationError(err))
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		observer.closing(lifetime)
		if err := conn.Close(closeCtx); err != nil {
			t.Errorf("close %s's %s connection: %v", label, mode, err)
		}
		observer.closed(lifetime)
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
		statement []warmedStatement
		blocks    float64
		plan      json.RawMessage
		envelopes []explaintest.Envelope
	}{
		{slot: "first_base", statement: base},
		{slot: "first_head", statement: head},
		{slot: "b1", judged: true, statement: base},
		{slot: "h2", judged: true, statement: head},
		{slot: "h3", judged: true, statement: head},
		{slot: "b4", judged: true, statement: base},
	}
	for i := range runs {
		run := &runs[i]
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		for phase, s := range run.statement {
			envelope := explaintest.ExplainEnvelopeIn(t, ctx, tx, explaintest.Statement{SQL: s.sql, Args: s.args}, accountingMode(mode), "text", 0)
			run.envelopes = append(run.envelopes, envelope)
			run.blocks += envelope.SharedBlocks()
			if phase == 0 {
				run.plan = envelope.Plan
			}
			accountingLog(t, label+"/"+s.role+"/"+mode+"/"+run.slot, fmt.Sprintf("statement_%d", phase), explaintest.Statement{SQL: s.sql, Args: s.args}, envelope)
			bindings, err := json.Marshal(s.args)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("case=%s mode=%s slot=%s judged=%t statement_ordinal=%d blocks=%.0f root=%.0f outside=%.0f planning=%.0f pid=%d statement=%s sha256=%x bindings=%s",
				label, mode, run.slot, run.judged, phase, envelope.SharedBlocks(), envelope.Root.SharedBlocks(), envelope.OutsideRoot.SharedBlocks(), envelope.Planning.SharedBlocks(), pid, s.role, s.fingerprint, bindings)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		t.Logf("case=%s mode=%s slot=%s judged=%t logical_statements=%d logical_blocks=%.0f pid=%d default_scope=fresh_prepared_auto",
			label, mode, run.slot, run.judged, len(run.statement), run.blocks, pid)
	}
	b1, h2, h3, b4 := runs[2], runs[3], runs[4], runs[5]
	samePhases := func(a, b []explaintest.Envelope) bool {
		return slices.EqualFunc(a, b, func(a, b explaintest.Envelope) bool { return a.SharedBlocks() == b.SharedBlocks() })
	}
	if b1.blocks != b4.blocks || h2.blocks != h3.blocks || !samePhases(b1.envelopes, b4.envelopes) || !samePhases(h2.envelopes, h3.envelopes) {
		// A node's blocks include its subtree's (explaintest.Node), so the node that gained them
		// is the deepest one whose counts differ between the two runs of one statement.
		for _, run := range runs {
			if !run.judged {
				continue
			}
			for phase, envelope := range run.envelopes {
				for at, node := range explaintest.Nodes(t, envelope.Plan) {
					t.Logf("case=%s mode=%s slot=%s phase=%d node=%d parent=%d plan_node=%q shared_hit=%.0f shared_read=%.0f",
						label, mode, run.slot, phase, at, node.Parent, node, node.SharedHitBlocks, node.SharedReadBlocks)
				}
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

// TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase holds each logical read,
// with every hot-read index absent, to no more shared blocks than its actual merge-base
// counterpart. Selection and loading execute in order in one snapshot and their
// complete envelopes, including serialization, are summed by measureWarmed.
// Both reuse controls must fail the same comparison: one removes the lateral
// barrier and the other changes its names join to an unindexed comparison.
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
	if query := baseline.statements["reuseLookupQuery"]; !strings.Contains(query, "broker_schema_migrations") || !strings.Contains(query, "43200") {
		t.Fatal("missing maintenance-inclusive merge-base prerequisite: reuse SQL lacks pre-0013 compatibility; no substitute baseline is permitted")
	}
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
	seedNoIndexPendingVisibility(t, m)
	for _, index := range []string{"grants_enrollment_live_expiry", "grants_request", "grants_live_expiry", "credential_requests_approver_page", "pending_memberships_stored_pending", "pending_memberships_pending", "pending_memberships_expired_stored", "pending_memberships_expired_due", "pending_memberships_uncomputed",
		"pending_membership_entries_stored_pending", "pending_membership_entries_pending", "pending_membership_entries_expired_stored", "pending_membership_entries_expired_due"} {
		if _, err := m.Store.Pool.Exec(t.Context(), `drop index if exists `+index); err != nil {
			t.Fatal(err)
		}
		var exists bool
		if err := m.Store.Pool.QueryRow(t.Context(), `select to_regclass($1) is not null`, index).Scan(&exists); err != nil || exists {
			t.Fatalf("new index %s absence=%t: %v", index, !exists, err)
		}
		t.Logf("catalog absence: %s absent", index)
	}
	// Only the membership protocol's identity keys stay; none is a hot-reads performance index.
	for _, retained := range []struct{ index, purpose string }{
		{"pending_memberships_pkey", "one anchor per record, for its lock, revision and seed conflict"},
		{"pending_membership_entries_pkey", "one active entry per record, for active maintenance's conflict"},
		{"pending_membership_generations_pkey", "one marker per derivation generation"},
	} {
		var exists bool
		if err := m.Store.Pool.QueryRow(t.Context(), `select to_regclass($1) is not null`, retained.index).Scan(&exists); err != nil || !exists {
			t.Fatalf("retained protocol key %s present=%t: %v", retained.index, exists, err)
		}
		t.Logf("catalog retained: %s (%s)", retained.index, retained.purpose)
	}
	if _, err := m.Store.Pool.Exec(t.Context(), `analyze grants,requests,request_secrets,enrollments,credential_requests`); err != nil {
		t.Fatal(err)
	}
	requireNoIndexPendingEquality(t, m, baseline.statements, login)
	cases := []struct {
		name       string
		base, head []warmedStatement
	}{
		{"reuse", []warmedStatement{newWarmedStatement(t, "reuse", "base", baseline.statements["reuseLookupQuery"], []any{holder, 900})}, []warmedStatement{newWarmedStatement(t, "reuse", "head", reuseLookupQuery, []any{holder, 900})}},
		{
			"complete_legacy",
			[]warmedStatement{newWarmedStatement(t, "complete_legacy", "base", baseline.statements["pendingForApproverQuery"], []any{login, "anyone", []string{}})},
			[]warmedStatement{newWarmedStatement(t, "complete_legacy", "head", pendingForApproverQuery, []any{login, "anyone", []string{}})},
		},
		{
			"complete_states",
			[]warmedStatement{newWarmedStatement(t, "complete_states", "base", baseline.statements["pendingOrExpiredForApproverQuery"], []any{login, "anyone", []string{}, true, true})},
			[]warmedStatement{newWarmedStatement(t, "complete_states", "head", pendingOrExpiredForApproverQuery, []any{login, "anyone", []string{}, true, true})},
		},
	}
	for _, shape := range accountingLists {
		queryName := "pendingForApproverQuery"
		args := []any{login, "anyone", m.groupApprovers(login, true)}
		if shape.states != (PendingStates{}) {
			queryName = "pendingOrExpiredForApproverQuery"
			args = append(args, shape.states.Pending, shape.states.Expired)
		}
		headSQL := pendingForApproverQuery
		if shape.states != (PendingStates{}) {
			headSQL = pendingOrExpiredForApproverQuery
		}
		name := "complete_" + shape.name
		cases = append(cases, struct {
			name       string
			base, head []warmedStatement
		}{name, []warmedStatement{newWarmedStatement(t, name, "base", baseline.statements[queryName], args)}, []warmedStatement{newWarmedStatement(t, name, "head", headSQL, args)}})
	}
	for _, page := range pendingPlanCases(t, m, login) {
		var base []warmedStatement
		for ordinal, statement := range baseline.pendingPlanStatements(t, m, login, page) {
			base = append(base, newWarmedStatement(t, page.name, fmt.Sprintf("base_%d", ordinal), statement.SQL, statement.Args))
		}
		var head []warmedStatement
		for ordinal, statement := range page.statements {
			head = append(head, newWarmedStatement(t, page.name, fmt.Sprintf("head_%d", ordinal), statement.SQL, statement.Args))
		}
		cases = append(cases, struct {
			name       string
			base, head []warmedStatement
		}{page.name, base, head})
	}
	observer := startReadCollection(t, m.Store.Pool.Config().ConnConfig, append(slices.Clone(readFixtureRelations), "hot_enrollments", "hot_history"))
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, mode := range warmedModes {
				if w, stable := measureWarmed(t, m, observer, c.name, mode, c.base, c.head); stable {
					requireNoMoreBlocksThanBase(t, c.name+"/head/"+mode, w.head, w.base)
				}
			}
		})
	}
	observer.finish(t)
	t.Log("unobserved interval: the two original pool reuse lookups between the main collection and measurement-control collections; no pool PID exemption")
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
			observer := startReadCollection(t, m.Store.Pool.Config().ConnConfig, append(slices.Clone(readFixtureRelations), "hot_enrollments", "hot_history"))
			defer observer.finish(t)
			base := newWarmedStatement(t, control.name, "base", baseline.statements["reuseLookupQuery"], []any{holder, 900})
			head := newWarmedStatement(t, control.name, "head", control.sql, []any{holder, 900})
			for _, mode := range warmedModes {
				w, stable := measureWarmed(t, m, observer, control.name, mode, []warmedStatement{base}, []warmedStatement{head})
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

// This small-corpus regression tests the accounting mechanism, not Q3's
// million-grant no-index comparison. A selection-only counterpart must cost less
// than that same selection plus the actual authoritative loading statement.
func TestLogicalReadEnvelopeIncludesEveryStatement(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	accountingDisableVacuum(t, st)
	m, holder, key, login := newAppFixtureOn(t, st)
	req, err := m.Create(t.Context(), holder, signRequest(t, m, key, "logical read accounting", "DEEL_API_KEY"), "")
	if err != nil || req.RecordID == nil {
		t.Fatalf("pending seed: %+v %v", req, err)
	}
	trace := &accountingTracer{active: map[uint32]bool{}}
	restore := accountingTracePool(t, m, "default", trace)
	_, next, err := m.PendingPageForApprover(t.Context(), login, PendingStates{}, 100, "")
	sent := trace.take()
	restore()
	if err != nil || next != "" || len(sent) != 4 {
		t.Fatalf("actual page capture: statements=%+v continuation=%q err=%v", sent, next, err)
	}
	selection := newWarmedStatement(t, "logical read", "selection", sent[1].SQL, sent[1].Args)
	loading := newWarmedStatement(t, "logical read", "loading", sent[2].SQL, sent[2].Args)
	baseline := evaluateReadQueries(t, currentReadQuerySources(t))
	page := pendingPlanCase{limit: MaxPendingPage}
	baselineStatements := baseline.pendingPlanStatements(t, m, login, page)
	if !reflect.DeepEqual(baselineStatements, []explaintest.Statement{sent[1].Statement, sent[2].Statement}) {
		t.Fatalf("source-derived baseline must retain its selector and loader with their own exact bindings: got=%+v want=%+v", baselineStatements, sent[1:3])
	}
	page.selectionOnly = true
	if lookahead := baseline.pendingPlanStatements(t, m, login, page); !reflect.DeepEqual(lookahead, baselineStatements[:1]) {
		t.Fatalf("selection-only baseline must contain exactly its selector: got=%+v want=%+v", lookahead, baselineStatements[:1])
	}
	var baselineRead []warmedStatement
	for ordinal, statement := range baselineStatements {
		baselineRead = append(baselineRead, newWarmedStatement(t, "generated baseline", fmt.Sprintf("base_%d", ordinal), statement.SQL, statement.Args))
	}
	observer := startReadCollection(t, m.Store.Pool.Config().ConnConfig, readFixtureRelations)
	for _, mode := range warmedModes {
		if w, stable := measureWarmed(t, m, observer, "generated baseline complete read", mode, baselineRead, []warmedStatement{selection, loading}); stable {
			requireNoMoreBlocksThanBase(t, "generated baseline complete read/"+mode, w.head, w.base)
		}
		if w, stable := measureWarmed(t, m, observer, "generated baseline loading control", mode, baselineRead[:1], baselineRead); stable {
			explaintest.RequireControlFails(t, "generated baseline logical-read accounting/"+mode, "omitted baseline loader", "baseline selection alone from baseline selection plus its loader", w.headPlan, func(tb testing.TB) {
				requireNoMoreBlocksThanBase(tb, "generated baseline loading control", w.head, w.base)
			})
		}
		w, stable := measureWarmed(t, m, observer, "selection plus loading", mode, []warmedStatement{selection}, []warmedStatement{selection, loading})
		if !stable {
			continue
		}
		explaintest.RequireControlFails(t, "whole logical-read accounting/"+mode, "selection-only baseline", "selection alone from selection plus loading", w.headPlan, func(tb testing.TB) {
			requireNoMoreBlocksThanBase(tb, "selection plus loading", w.head, w.base)
		})
	}
	observer.finish(t)
	seedNoIndexPendingVisibility(t, m)
	requireNoIndexPendingEquality(t, m, map[string]string{
		"pendingForApproverQuery":          pendingForApproverQuery,
		"pendingOrExpiredForApproverQuery": pendingOrExpiredForApproverQuery,
	}, login)
}

// Visibility changes the answer after loading, never the charged candidate set.
// Q3 keeps these signed anyone/group/private candidates beside sparse live rows,
// pre-0013 requests and the historical corpus.
func seedNoIndexPendingVisibility(t *testing.T, m *Machine) {
	t.Helper()
	directory := groupstest.New()
	directory.Set(approversGroup, fixtureOperator)
	fixtureStore(m).Put(policytest.Secret("ACCOUNTING_TEAM", approversForm, policy.TierHuman, "team"))
	loader := policytest.Loader(fixtureStore(m), fixtureService)
	loader.Groups = directory
	current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	m.Policy, m.Groups = current, directory
	for _, seed := range []struct{ name, person, secret, reason string }{
		{"anyone", alice, "SHARED_KEY", "other responsible person"},
		{"group", alice, "ACCOUNTING_TEAM", "group other responsible person"},
		{"private", fixtureOperator, "DEEL_API_KEY", "PRIV-1 private reason"},
	} {
		enrollment, key := newEnrollment(t, m.Store, "session", "no-index-"+seed.name, new(seed.person), nil)
		req, err := m.Create(t.Context(), enrollment, signRequest(t, m, key, seed.reason, seed.secret), "")
		if err != nil || req.RecordID == nil || req.State != "pending" {
			t.Fatalf("visibility seed %s: %+v %v", seed.name, req, err)
		}
		ids := storetest.ClonePendingRecords(t, m.Store, *req.RecordID, 12)
		if _, err := m.Store.Pool.Exec(t.Context(), `update requests set pending_expires_at=now()-interval '1 hour' where record_id=any($1::text[])`, ids[6:]); err != nil {
			t.Fatal(err)
		}
	}
	m.Projects = &accountingAccess{trace: &accountingTracer{active: map[uint32]bool{}}, t: t}
}

// Compare both candidate membership and complete visible payloads. The older
// all-visible fixture's equality helper cannot compare hidden raw SQL candidates
// directly with a visible response. Here each selected baseline statement runs
// through the same unchanged decoding/visibility rules as the complete reader.
func requireNoIndexPendingEquality(t *testing.T, m *Machine, statements map[string]string, login string) {
	t.Helper()
	for _, shape := range accountingLists {
		name := "pendingForApproverQuery"
		args := []any{login, "anyone", m.groupApprovers(login, true)}
		if shape.states != (PendingStates{}) {
			name = "pendingOrExpiredForApproverQuery"
			args = append(args, shape.states.Pending, shape.states.Expired)
		}
		baseCandidates := frozenPendingRows(t, m, statements[name], login, shape.states)
		byState := shape.states != (PendingStates{})
		if !slices.IsSortedFunc(baseCandidates, func(a, b PendingSummary) int { return pendingPrimaryCompare(a, b, byState) }) {
			t.Fatal("baseline lost its primary order")
		}
		slices.SortFunc(baseCandidates, func(a, b PendingSummary) int {
			if primary := pendingPrimaryCompare(a, b, byState); primary != 0 {
				return primary
			}
			return strings.Compare(b.RecordID, a.RecordID)
		})
		head := accountingOracle(t, m, login, shape.name, shape.states)
		if !reflect.DeepEqual(baseCandidates, head.candidates) {
			t.Fatalf("%s baseline/head candidate membership, states or order differ", shape.name)
		}
		base, err := m.pendingRows(t.Context(), login, shape.states, statements[name], args, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.IsSortedFunc(base, func(a, b PendingSummary) int { return pendingPrimaryCompare(a, b, byState) }) {
			t.Fatal("baseline visible answer lost its primary order")
		}
		slices.SortFunc(base, func(a, b PendingSummary) int {
			if primary := pendingPrimaryCompare(a, b, byState); primary != 0 {
				return primary
			}
			return strings.Compare(b.RecordID, a.RecordID)
		})
		equal := func(a, b PendingSummary) bool { return reflect.DeepEqual(a, b) }
		if !slices.EqualFunc(base, head.complete, equal) {
			t.Fatalf("%s baseline/head complete visible payloads differ", shape.name)
		}
		var joined []PendingSummary
		after := ""
		for calls := 0; ; calls++ {
			if calls > len(head.candidates)+1 {
				t.Fatal("pending traversal did not advance")
			}
			page, next, err := m.PendingPageForApprover(t.Context(), login, shape.states, 100, after)
			if err != nil {
				t.Fatalf("pending page: continuation=%q err=%v", next, err)
			}
			joined = append(joined, page...)
			if next == "" {
				break
			}
			after = next
		}
		if !slices.EqualFunc(joined, base, equal) {
			t.Fatalf("%s paged payloads differ from the actual baseline visible answer", shape.name)
		}
	}
}
