package requests

// These are the executed /v1/pending and reuse statements, not EXPLAIN stand-ins.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const pendingPageIndex = "credential_requests_approver_page"

// hotReadFixture deliberately retains the million grants and ten thousand
// enrollments. Never run these cases on a developer pod's small PostgreSQL.
func hotReadFixture(t *testing.T) (*Machine, string, string) {
	t.Helper()
	m, holder, key, login := newFixture(t)
	ctx := t.Context()
	request, err := m.Create(ctx, holder, signRequest(t, m, key, "read the deployment key", "DEEL_API_KEY"), "")
	if err != nil || request.RecordID == nil {
		t.Fatalf("pending seed: %+v %v", request, err)
	}
	pendingIDs := storetest.ClonePendingRecords(t, m.Store, *request.RecordID, 251)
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
		if _, err := m.Store.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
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
	// Sparse clock-expired rows coexist with pending rows at equal timestamps.
	// Every sixth signed pending record, by page order, passes its deadline:
	// 41 expired and 210 pending. The million historical records stay granted.
	var expired []string
	for i := 5; i < len(pendingIDs); i += 6 {
		expired = append(expired, pendingIDs[i])
	}
	if _, err := m.Store.Pool.Exec(ctx, `update requests set pending_expires_at=now()-interval '1 hour' where record_id=any($1::text[])`, expired); err != nil {
		t.Fatal(err)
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

// hotPlans measures generic/custom/default settings without forcing an index or
// disabling sequential scans. All three retain every measured join/predicate.
func hotPlans(t *testing.T, m *Machine, name, query string, args []any) []namedPlan {
	t.Helper()
	types, literals := make([]string, len(args)), make([]string, len(args))
	for i, arg := range args {
		types[i], literals[i] = sqlParameter(arg)
	}
	if strings.Contains(name, "reuse") {
		types[0] = "uuid"
	}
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

func TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase(t *testing.T) {
	t.Parallel()
	baseline := baselineReadQueries(t)
	m, holder, login := hotReadFixture(t)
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
			basePlans, headPlans := hotPlans(t, m, c.name+"/base", c.base, c.baseArgs), hotPlans(t, m, c.name+"/head", c.head, c.headArgs)
			for i, head := range headPlans {
				old := planBlocks(t, basePlans[i].name, basePlans[i].plan)
				now := planBlocks(t, head.name, head.plan)
				if now > old {
					t.Errorf("%s read %.0f blocks; actual merge-base counterpart read %.0f", head.name, now, old)
				}
			}
		})
	}
	controlSQL := replaceOnce(t, "removed reuse lateral barrier", reuseLookupQuery, "offset 0", "")
	control := explaintest.AnalyzedPlanUnder(t, context.Background(), m.Store.Pool, controlSQL, nil, holder, 900)
	base := explaintest.AnalyzedPlanUnder(t, context.Background(), m.Store.Pool, baseline["reuseLookupQuery"], nil, holder, 900)
	bound := planBlocks(t, "baseline control counterpart", base)
	explaintest.RequireControlFails(t, "no-index comparison", "removed lateral barrier", "bounded reuse from an unindexed history join", control, func(tb testing.TB) {
		if got := planBlocks(tb, "removed barrier", control); got > bound {
			tb.Errorf("control read %.0f blocks, baseline %.0f", got, bound)
		}
	})
}
