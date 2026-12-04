// reuse_lookup_test.go holds the two checks for reuseLiveGrant's candidate lookup
// (reuseLookupQuery, dispatch://INFRA-7767): that it answers the same rows in the same order as
// main's pre-index statement on every state a broker writer produces, with the one named
// difference when a grant's own enrollment_id is edited away from its request's, and that its
// generic, custom and planner-default plans read only the caller's live grants through
// grants_enrollment_live_expiry, their requests and those requests' names.
package requests

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// mainReuseLookupQuery is the statement reuseLiveGrant ran on main before dispatch://INFRA-7767,
// frozen as a literal with writtenBeforeMigration13("r") and grantUnexpired("g") written out so a
// later edit of either helper cannot move the oracle.
const mainReuseLookupQuery = `select r.id, g.id::text, array_agg(s.name) from requests r
		join request_secrets s on s.request_id=r.id
		join grants g on g.request_id=r.id
		where r.enrollment_id=$1 and (
			r.lifetime_seconds is not distinct from $2 or ($2::int is null and (r.lifetime_seconds = 43200 and r.created_at < (select applied_at from broker_schema_migrations where version = 13)))
		) and r.state='granted' and g.revoked_at is null and (g.expires_at is null or g.expires_at > now())
		group by r.id, g.id order by g.created_at desc`

// reuseQueryCapture records every SQL statement run over a traced pool so these tests judge the
// exact statement Machine.reuseLiveGrant actually executes rather than only a package variable it
// could drift from.
type reuseQueryCapture struct {
	mu      sync.Mutex
	queries []string
}

func (c *reuseQueryCapture) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	c.queries = append(c.queries, data.SQL)
	c.mu.Unlock()
	return ctx
}

func (c *reuseQueryCapture) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// captureReuseLookupQuery calls reuseLiveGrant once for emptyEnrollmentID, which holds no grant,
// over a traced pool on st's database, and returns the one SQL statement reuseLiveGrant ran.
func captureReuseLookupQuery(t *testing.T, st *store.Store, emptyEnrollmentID string) string {
	t.Helper()
	ctx := context.Background()
	capture := &reuseQueryCapture{}
	config := st.Pool.Config()
	config.ConnConfig.Tracer = capture
	traced, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open traced pool for reuseLiveGrant: %v", err)
	}
	defer traced.Close()

	probe := &Machine{Store: &store.Store{Pool: traced}}
	_, ok, err := probe.reuseLiveGrant(ctx, enrollmentRow{ID: emptyEnrollmentID}, []string{"NO_SUCH_SECRET"}, nil, nil, record.Target{}, projectFacts{}, nil)
	if err != nil {
		t.Fatalf("probe reuseLiveGrant: %v", err)
	}
	if ok {
		t.Fatalf("probe reuseLiveGrant matched a grant on empty enrollment %s", emptyEnrollmentID)
	}
	capture.mu.Lock()
	defer capture.mu.Unlock()
	if len(capture.queries) != 1 {
		t.Fatalf("reuseLiveGrant ran %d statements on an empty enrollment, want 1: %v", len(capture.queries), capture.queries)
	}
	return capture.queries[0]
}

// reuseCandidateRow is one row a reuse lookup answers, with its secret names sorted because
// array_agg without ORDER BY fixes no element order and matchingRequests sorts before comparing.
type reuseCandidateRow struct {
	requestID string
	grantID   string
	names     []string
}

func (r reuseCandidateRow) equal(other reuseCandidateRow) bool {
	return r.requestID == other.requestID && r.grantID == other.grantID && slices.Equal(r.names, other.names)
}

func (r reuseCandidateRow) String() string {
	return fmt.Sprintf("(%s, %s, %q)", r.requestID, r.grantID, r.names)
}

func runReuseLookup(t *testing.T, ctx context.Context, pool *pgxpool.Pool, query, enrollmentID string, lifetime *int) []reuseCandidateRow {
	t.Helper()
	rows, err := pool.Query(ctx, query, enrollmentID, lifetime)
	if err != nil {
		t.Fatalf("run reuse lookup (enrollment=%s, lifetime=%v): %v\nquery:\n%s", enrollmentID, formatLifetime(lifetime), err, query)
	}
	defer rows.Close()
	var out []reuseCandidateRow
	for rows.Next() {
		var row reuseCandidateRow
		if err := rows.Scan(&row.requestID, &row.grantID, &row.names); err != nil {
			t.Fatalf("scan reuse lookup row: %v", err)
		}
		sort.Strings(row.names)
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate reuse lookup rows: %v", err)
	}
	return out
}

func formatLifetime(lifetime *int) string {
	if lifetime == nil {
		return "nil"
	}
	return fmt.Sprintf("%d", *lifetime)
}

// namedEnrollment pairs an enrollment id with a short label for failure messages.
type namedEnrollment struct {
	label string
	id    string
}

// reuseLookupDifferences runs oracle and candidate for every (enrollment, lifetime) pair and
// returns one line for each pair whose answers differ in length, row content or row order. It also
// returns the total rows oracle answered so a caller can hold the fixture to being non-empty.
func reuseLookupDifferences(
	t *testing.T,
	ctx context.Context,
	pool *pgxpool.Pool,
	oracle, candidate string,
	enrollments []namedEnrollment,
	lifetimes []*int,
) (diffs []string, oracleRows int) {
	t.Helper()
	for _, enr := range enrollments {
		for _, lt := range lifetimes {
			want := runReuseLookup(t, ctx, pool, oracle, enr.id, lt)
			got := runReuseLookup(t, ctx, pool, candidate, enr.id, lt)
			oracleRows += len(want)
			if len(want) != len(got) {
				diffs = append(diffs, fmt.Sprintf("%s lifetime=%s: got %d rows, want %d (first got=%v, first want=%v)",
					enr.label, formatLifetime(lt), len(got), len(want), firstReuseRow(got), firstReuseRow(want)))
				continue
			}
			for i := range want {
				if !want[i].equal(got[i]) {
					diffs = append(diffs, fmt.Sprintf("%s lifetime=%s row %d: got %s, want %s",
						enr.label, formatLifetime(lt), i, got[i], want[i]))
					break
				}
			}
		}
	}
	return diffs, oracleRows
}

func firstReuseRow(rows []reuseCandidateRow) string {
	if len(rows) == 0 {
		return "<none>"
	}
	return rows[0].String()
}

// reuseSeedGroup describes one set-based batch of requests, their secret names and their grants to
// insert under an enrollment. Every grant across every call on the same database takes a distinct
// created_at from a sequence so order by g.created_at desc is strictly defined.
type reuseSeedGroup struct {
	copies     int
	states     []string // requests.state values
	lifetimes  []string // "null", "900", "43200", or "pre13" (43200 with created_at before migration 13)
	nameSets   []string // comma-separated secret names; "" inserts no request_secrets row
	grantKinds []string // comma-separated grant kinds per request: "live", "live_session", "revoked", "revoked_session", "revoked_expired", "expired", or "" for no grant
}

// initReuseSeedSequence creates a sequence in the test database so every grant inserted by
// seedReuseGroup gets a distinct microsecond offset from origin and no two grants ever tie on
// created_at.
func initReuseSeedSequence(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `create sequence if not exists reuse_seed_grant_seq`); err != nil {
		t.Fatalf("create reuse_seed_grant_seq: %v", err)
	}
}

func seedReuseGroup(t *testing.T, ctx context.Context, pool *pgxpool.Pool, enrollmentID string, origin time.Time, g reuseSeedGroup) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		with m13 as (
			select applied_at from broker_schema_migrations where version = 13
		),
		shapes as (
			select
				gen_random_uuid() as request_id,
				st.state,
				case lt.kind
					when 'null' then null::int
					when 'pre13' then 43200
					else lt.kind::int
				end as lifetime_seconds,
				case lt.kind
					when 'pre13' then (select applied_at from m13) - interval '1 hour'
					else (select applied_at from m13) + interval '1 hour'
				end as request_created_at,
				ns.names,
				gk.grants
			from generate_series(1, $2::int) as n(i)
			cross join unnest($3::text[]) as st(state)
			cross join unnest($4::text[]) as lt(kind)
			cross join unnest($5::text[]) as ns(names)
			cross join unnest($6::text[]) as gk(grants)
		),
		ins_req as (
			insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds, created_at)
			select request_id, $1::uuid, 'reuse-lookup-seed', state, 'v1', lifetime_seconds, request_created_at
			from shapes
			returning id
		),
		ins_sec as (
			insert into request_secrets (request_id, name, decision, source)
			select s.request_id, name, 'automatic', 'memory'
			from shapes s
			cross join lateral unnest(string_to_array(s.names, ',')) as name
			where s.names <> ''
		)
		insert into grants (id, request_id, enrollment_id, created_at, expires_at, revoked_at, revoked_by)
		select
			gen_random_uuid(),
			s.request_id,
			$1::uuid,
			$7::timestamptz - make_interval(secs => nextval('reuse_seed_grant_seq') * 0.001),
			case kind
				when 'live' then now() + interval '1 hour'
				when 'live_session' then null
				when 'revoked' then now() + interval '1 hour'
				when 'revoked_session' then null
				when 'revoked_expired' then now() - interval '1 minute'
				when 'expired' then now() - interval '1 minute'
			end,
			case when kind like 'revoked%' then now() - interval '30 seconds' end,
			case when kind like 'revoked%' then 'broker' end
		from shapes s
		cross join lateral unnest(string_to_array(s.grants, ',')) as kind
		where s.grants <> ''
	`, enrollmentID, g.copies, g.states, g.lifetimes, g.nameSets, g.grantKinds, origin); err != nil {
		t.Fatalf("seed reuse group for %s: %v", enrollmentID, err)
	}
}

// replaceOnce replaces old with replacement in sql and fails t unless old appears exactly once, so
// a control variant cannot silently be identical to the statement under test.
func replaceOnce(t *testing.T, label, sql, old, replacement string) string {
	t.Helper()
	if n := strings.Count(sql, old); n != 1 {
		t.Fatalf("control %s: expected %q once in statement, found %d:\n%s", label, old, n, sql)
	}
	return strings.Replace(sql, old, replacement, 1)
}

// TestReuseLiveGrantLookupMatchesMainsAnswer is the oracle for reuseLiveGrant's lookup
// (dispatch://INFRA-7767, check cb-same): over a fixture covering every request state, lifetime
// (including the pre-migration-13 43200s bridge and session-long grants with null expiry), grant
// state, secret name set (including requests with no request_secrets row), another enrollment and
// a moved session, reuseLiveGrant's statement answers the same rows in the same order as main's
// frozen statement. Its second subtest pins the one named difference (a grant whose enrollment_id
// was updated away from its request's), and its third holds the comparison itself to failing when
// a statement drops, adds or reorders candidates.
func TestReuseLiveGrantLookupMatchesMainsAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, holder, _, _ := newFixture(t)
	other, _ := newEnrollment(t, m.Store, "session", "other-"+t.Name(), new(fixtureOperator), nil)
	movedFrom, _ := newEnrollment(t, m.Store, "session", "moved-from-"+t.Name(), new(fixtureOperator), nil)
	movedTo, _ := newEnrollment(t, m.Store, "session", "moved-to-"+t.Name(), new(fixtureOperator), nil)
	empty, _ := newEnrollment(t, m.Store, "session", "empty-"+t.Name(), new(fixtureOperator), nil)

	statement := captureReuseLookupQuery(t, m.Store, empty)

	initReuseSeedSequence(t, ctx, m.Store.Pool)
	origin := time.Now().UTC().Add(-24 * time.Hour)

	fullMatrix := reuseSeedGroup{
		copies:    1,
		states:    []string{"granted", "denied", "pending", "cancelled", "expired"},
		lifetimes: []string{"null", "900", "43200", "pre13"},
		nameSets:  []string{"", "ALPHA", "ALPHA,BETA", "GAMMA"},
		grantKinds: []string{
			"",
			"live",
			"live_session",
			"revoked",
			"revoked_session",
			"revoked_expired",
			"expired",
			"live,live_session",
			"live,revoked",
		},
	}

	seedReuseGroup(t, ctx, m.Store.Pool, holder, origin, fullMatrix)
	seedReuseGroup(t, ctx, m.Store.Pool, other, origin, reuseSeedGroup{
		copies:     1,
		states:     []string{"granted", "pending"},
		lifetimes:  []string{"null", "900", "43200", "pre13"},
		nameSets:   []string{"ALPHA", "ALPHA,BETA"},
		grantKinds: []string{"live", "live_session", "revoked", "expired"},
	})
	seedReuseGroup(t, ctx, m.Store.Pool, movedFrom, origin, reuseSeedGroup{
		copies:     1,
		states:     []string{"granted", "pending", "denied"},
		lifetimes:  []string{"null", "900", "43200", "pre13"},
		nameSets:   []string{"ALPHA", "ALPHA,BETA"},
		grantKinds: []string{"live", "live_session", "revoked", "expired"},
	})
	moveSession(t, m, movedFrom, movedTo)

	var totalGrants, distinctTimestamps int
	if err := m.Store.Pool.QueryRow(ctx, `select count(*), count(distinct created_at) from grants`).Scan(&totalGrants, &distinctTimestamps); err != nil {
		t.Fatalf("check grant created_at distinctness: %v", err)
	}
	if totalGrants == 0 || totalGrants != distinctTimestamps {
		t.Fatalf("fixture has %d grants with %d distinct created_at values; every grant must carry a distinct created_at", totalGrants, distinctTimestamps)
	}

	enrollments := []namedEnrollment{
		{"holder", holder},
		{"other", other},
		{"moved-from", movedFrom},
		{"moved-to", movedTo},
		{"empty", empty},
	}
	lifetimes := []*int{nil, new(900), new(43200), new(600)}

	t.Run("matches_main_on_every_enrollment_and_lifetime", func(t *testing.T) {
		diffs, oracleRows := reuseLookupDifferences(t, ctx, m.Store.Pool, mainReuseLookupQuery, statement, enrollments, lifetimes)
		if oracleRows == 0 {
			t.Fatalf("oracle answered 0 rows across every enrollment and lifetime; the fixture must exercise live candidates")
		}
		if len(diffs) > 0 {
			t.Fatalf("reuseLiveGrant lookup disagrees with main's statement:\n  %s", strings.Join(diffs, "\n  "))
		}
		// Spot-check that the moved session carries its live grants onto movedTo and leaves none on movedFrom.
		if got := runReuseLookup(t, ctx, m.Store.Pool, statement, movedFrom, new(900)); len(got) != 0 {
			t.Fatalf("movedFrom still answers %d rows after moveSession, want 0", len(got))
		}
		if got := runReuseLookup(t, ctx, m.Store.Pool, statement, movedTo, new(900)); len(got) == 0 {
			t.Fatalf("movedTo answers 0 rows after moveSession, want its moved live grants")
		}
	})

	t.Run("named_difference_when_grant_enrollment_differs_from_request", func(t *testing.T) {
		reqEnr, _ := newEnrollment(t, m.Store, "session", "mismatch-req-"+t.Name(), new(fixtureOperator), nil)
		grantEnr, _ := newEnrollment(t, m.Store, "session", "mismatch-grant-"+t.Name(), new(fixtureOperator), nil)
		seedReuseGroup(t, ctx, m.Store.Pool, reqEnr, origin, reuseSeedGroup{
			copies:     1,
			states:     []string{"granted"},
			lifetimes:  []string{"900"},
			nameSets:   []string{"MISMATCH_SECRET"},
			grantKinds: []string{"live"},
		})
		if _, err := m.Store.Pool.Exec(ctx, `update grants set enrollment_id = $2 where enrollment_id = $1`, reqEnr, grantEnr); err != nil {
			t.Fatalf("repoint grant to another enrollment: %v", err)
		}

		mainForReq := runReuseLookup(t, ctx, m.Store.Pool, mainReuseLookupQuery, reqEnr, new(900))
		newForReq := runReuseLookup(t, ctx, m.Store.Pool, statement, reqEnr, new(900))
		if len(mainForReq) != 1 {
			t.Fatalf("main lookup for request enrollment = %d rows, want 1", len(mainForReq))
		}
		if len(newForReq) != 0 {
			t.Fatalf("new lookup for request enrollment = %d rows (%v), want 0 when grant belongs to another enrollment", len(newForReq), newForReq)
		}

		mainForGrant := runReuseLookup(t, ctx, m.Store.Pool, mainReuseLookupQuery, grantEnr, new(900))
		newForGrant := runReuseLookup(t, ctx, m.Store.Pool, statement, grantEnr, new(900))
		if len(mainForGrant) != 0 || len(newForGrant) != 0 {
			t.Fatalf("grant enrollment answers: main=%d, new=%d; want 0 for both", len(mainForGrant), len(newForGrant))
		}
	})

	t.Run("oracle_control_fails_on_added_dropped_and_reordered_candidates", func(t *testing.T) {
		controls := []struct {
			name    string
			variant string
		}{
			{
				name:    "without_expiry_predicate_adds_expired_grants",
				variant: replaceOnce(t, "without_expiry", statement, " and "+grantUnexpiredIndexed("g"), ""),
			},
			{
				name:    "without_null_expiry_coalesce_drops_session_grants",
				variant: replaceOnce(t, "without_coalesce", statement, grantUnexpiredIndexed("g"), "g.expires_at > now()"),
			},
			{
				name:    "ascending_order_reorders_candidates",
				variant: replaceOnce(t, "ascending_order", statement, "order by g.created_at desc", "order by g.created_at asc"),
			},
			{
				name:    "without_names_not_null_adds_secretless_request",
				variant: replaceOnce(t, "without_names_not_null", statement, " and n.names is not null", ""),
			},
		}
		for _, c := range controls {
			diffs, _ := reuseLookupDifferences(t, ctx, m.Store.Pool, mainReuseLookupQuery, c.variant, enrollments, lifetimes)
			if len(diffs) == 0 {
				t.Errorf("control %s passed the oracle comparison with 0 differences; the oracle must catch it", c.name)
			}
		}
	})
}

// indexRelations caches which table each index belongs to in Postgres's catalog so a Bitmap Index
// Scan (whose EXPLAIN node reports IndexName and no RelationName) is counted against its table.
type indexRelations struct {
	pool  *pgxpool.Pool
	cache map[string]string
}

func (r *indexRelations) tableOf(t *testing.T, ctx context.Context, index string) string {
	t.Helper()
	if table, ok := r.cache[index]; ok {
		return table
	}
	var table string
	if err := r.pool.QueryRow(ctx, `
		select tbl.relname
		from pg_index ix
		join pg_class idx on idx.oid = ix.indexrelid
		join pg_class tbl on tbl.oid = ix.indrelid
		where idx.relname = $1
		limit 1
	`, index).Scan(&table); err != nil {
		t.Fatalf("resolve relation of index %q: %v", index, err)
	}
	r.cache[index] = table
	return table
}

// reuseScanRead is the rows one scan node of an analyzed plan read, counted as
// loops * (rows + rowsRemovedByFilter + rowsRemovedByIndexRecheck).
type reuseScanRead struct {
	relation string
	node     string
	rows     float64
}

func measureReusePlanReads(t *testing.T, ctx context.Context, rels *indexRelations, plan json.RawMessage) []reuseScanRead {
	t.Helper()
	var reads []reuseScanRead
	for _, node := range explaintest.Nodes(t, plan) {
		relation := node.Relation
		if relation == "" && node.Type == "Bitmap Index Scan" && node.Index != "" {
			relation = rels.tableOf(t, ctx, node.Index)
		}
		if relation != "grants" && relation != "requests" && relation != "request_secrets" {
			continue
		}
		rows := node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
		reads = append(reads, reuseScanRead{
			relation: relation,
			node:     node.String(),
			rows:     rows,
		})
	}
	return reads
}

func formatReuseReads(reads []reuseScanRead) string {
	parts := make([]string, len(reads))
	for i, r := range reads {
		parts[i] = fmt.Sprintf("%s [%s]=%.0f", r.relation, r.node, r.rows)
	}
	return strings.Join(parts, ", ")
}

func requireReuseRowBounds(t testing.TB, subject string, plan json.RawMessage, reads []reuseScanRead, bounds map[string]float64) {
	t.Helper()
	seen := map[string]bool{}
	for _, r := range reads {
		seen[r.relation] = true
		limit, ok := bounds[r.relation]
		if !ok {
			continue
		}
		if r.rows > limit {
			t.Errorf("%s: %s (relation %s) read %.0f rows, want at most %.0f:\n%s", subject, r.node, r.relation, r.rows, limit, plan)
		}
	}
	for rel := range bounds {
		if !seen[rel] {
			t.Errorf("%s: plan scanned no %s:\n%s", subject, rel, plan)
		}
	}
}

// TestReuseLiveGrantLookupReadsOnlyLiveGrantsThroughItsIndex pins reuseLiveGrant's plan and row
// work (dispatch://INFRA-7767, check cb-plan): on an enrollment holding 10,000 revoked or expired
// grants beside 3 live grants (plus denied and pending requests, and another enrollment holding
// live grants), the generic plan has no unkeyed scan and reads grants through
// grants_enrollment_live_expiry; the analyzed custom, generic and planner-default plans each read
// at most the 3 live grants, their 3 requests and those requests' 6 secret-name rows; and main's
// frozen statement fails the same row-bound check on every plan.
func TestReuseLiveGrantLookupReadsOnlyLiveGrantsThroughItsIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t)
	caller, _ := newEnrollment(t, st, "session", "plan-caller-"+t.Name(), new(fixtureOperator), nil)
	other, _ := newEnrollment(t, st, "session", "plan-other-"+t.Name(), new(fixtureOperator), nil)
	empty, _ := newEnrollment(t, st, "session", "plan-empty-"+t.Name(), new(fixtureOperator), nil)

	statement := captureReuseLookupQuery(t, st, empty)

	initReuseSeedSequence(t, ctx, st.Pool)
	origin := time.Now().UTC().Add(-24 * time.Hour)

	const (
		revokedGrants    = 5000
		expiredGrants    = 5000
		liveTimedGrants  = 2
		liveSessionGrant = 1
		liveTotal        = liveTimedGrants + liveSessionGrant
		namesPerRequest  = 2
		liveSecretNames  = liveTotal * namesPerRequest
	)

	// Another enrollment holding live grants, split before and after caller's rows so grants is not
	// physically sorted by enrollment_id when random UUID caller sorts before other (correlation = 1
	// lets Postgres's generic-plan cost model prefer an Index Scan on the single-column
	// grants_enrollment_live with sequential heap I/O over grants_enrollment_live_expiry).
	otherBatch := reuseSeedGroup{
		copies:     500,
		states:     []string{"granted"},
		lifetimes:  []string{"900"},
		nameSets:   []string{"LIVE_A,LIVE_B"},
		grantKinds: []string{"live", "live_session"},
	}
	seedReuseGroup(t, ctx, st.Pool, other, origin, otherBatch)
	// 5,000 revoked grants (both timed and session-long) and 5,000 expired grants on caller.
	seedReuseGroup(t, ctx, st.Pool, caller, origin, reuseSeedGroup{
		copies:     revokedGrants / 2,
		states:     []string{"granted"},
		lifetimes:  []string{"900"},
		nameSets:   []string{"SECRET_A,SECRET_B"},
		grantKinds: []string{"revoked", "revoked_session"},
	})
	seedReuseGroup(t, ctx, st.Pool, caller, origin, reuseSeedGroup{
		copies:     expiredGrants,
		states:     []string{"granted"},
		lifetimes:  []string{"900"},
		nameSets:   []string{"SECRET_A,SECRET_B"},
		grantKinds: []string{"expired"},
	})
	// 3 live grants on caller (2 timed + 1 session-long with null expiry).
	seedReuseGroup(t, ctx, st.Pool, caller, origin, reuseSeedGroup{
		copies:     liveTimedGrants,
		states:     []string{"granted"},
		lifetimes:  []string{"900"},
		nameSets:   []string{"LIVE_A,LIVE_B"},
		grantKinds: []string{"live"},
	})
	seedReuseGroup(t, ctx, st.Pool, caller, origin, reuseSeedGroup{
		copies:     liveSessionGrant,
		states:     []string{"granted"},
		lifetimes:  []string{"900"},
		nameSets:   []string{"LIVE_A,LIVE_B"},
		grantKinds: []string{"live_session"},
	})
	// Denied and pending requests beside them on caller.
	seedReuseGroup(t, ctx, st.Pool, caller, origin, reuseSeedGroup{
		copies:     500,
		states:     []string{"denied", "pending"},
		lifetimes:  []string{"900"},
		nameSets:   []string{"OTHER_A,OTHER_B"},
		grantKinds: []string{""},
	})
	// Second half of the other enrollment's live grants, after caller's rows.
	seedReuseGroup(t, ctx, st.Pool, other, origin, otherBatch)

	if _, err := st.Pool.Exec(ctx, `analyze grants, requests, request_secrets`); err != nil {
		t.Fatalf("analyze grants, requests, request_secrets: %v", err)
	}

	if got := runReuseLookup(t, ctx, st.Pool, statement, caller, new(900)); len(got) != liveTotal {
		t.Fatalf("caller lookup returned %d live grants, want %d", len(got), liveTotal)
	}

	conn, err := st.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire connection for generic plans: %v", err)
	}
	defer conn.Release()

	params := []string{"uuid", "int"}
	literals := []string{"'" + caller + "'", "900"}
	seqScanOff := "set local enable_seqscan = off"

	genericPlan := explaintest.GenericPlan(t, ctx, conn, "reuse_lookup_generic", statement, params, literals, seqScanOff)
	if unkeyed := explaintest.ScansWithoutIndexCond(t, genericPlan); len(unkeyed) > 0 {
		t.Errorf("reuseLookupQuery generic plan has unkeyed scans %v:\n%s", unkeyed, genericPlan)
	}
	keys := explaintest.NewIndexKeys(st.Pool)
	keys.RequireIndexKeyed(t, genericPlan, "grants_enrollment_live_expiry", "reuseLookupQuery generic plan", explaintest.CondRequired)
	t.Logf("new generic plan outline:\n%s", explaintest.Outline(t, genericPlan))

	bounds := map[string]float64{
		"grants":          liveTotal,
		"requests":        liveTotal,
		"request_secrets": liveSecretNames,
	}
	rels := &indexRelations{pool: st.Pool, cache: map[string]string{}}

	analyzedCustom, _ := explaintest.AnalyzedPlan(t, ctx, st.Pool, statement, caller, 900)
	analyzedGeneric := explaintest.AnalyzedGenericPlan(t, ctx, conn, "reuse_lookup_analyzed_generic", statement, params, literals, seqScanOff)
	analyzedDefault := explaintest.AnalyzedPlanUnder(t, ctx, st.Pool, statement, nil, caller, 900)

	newPlans := []struct {
		name string
		plan json.RawMessage
	}{
		{"new statement (AnalyzedPlan, seqscan off)", analyzedCustom},
		{"new statement (AnalyzedGenericPlan, seqscan off)", analyzedGeneric},
		{"new statement (AnalyzedPlanUnder, planner defaults)", analyzedDefault},
	}
	for _, p := range newPlans {
		reads := measureReusePlanReads(t, ctx, rels, p.plan)
		t.Logf("%s reads: %s", p.name, formatReuseReads(reads))
		requireReuseRowBounds(t, p.name, p.plan, reads, bounds)
	}

	// Control: main's frozen statement over the same fixture must fail the row bound on every plan.
	mainCustom, _ := explaintest.AnalyzedPlan(t, ctx, st.Pool, mainReuseLookupQuery, caller, 900)
	mainGeneric := explaintest.AnalyzedGenericPlan(t, ctx, conn, "reuse_lookup_main_generic", mainReuseLookupQuery, params, literals, seqScanOff)
	mainDefault := explaintest.AnalyzedPlanUnder(t, ctx, st.Pool, mainReuseLookupQuery, nil, caller, 900)

	controlPlans := []struct {
		name string
		plan json.RawMessage
	}{
		{"main control (AnalyzedPlan, seqscan off)", mainCustom},
		{"main control (AnalyzedGenericPlan, seqscan off)", mainGeneric},
		{"main control (AnalyzedPlanUnder, planner defaults)", mainDefault},
	}
	for _, p := range controlPlans {
		reads := measureReusePlanReads(t, ctx, rels, p.plan)
		t.Logf("%s reads: %s", p.name, formatReuseReads(reads))
		explaintest.RequireControlFails(
			t,
			p.name,
			"main's pre-index lookup",
			"a live-grant index lookup from scanning all of the enrollment's requests and grants",
			p.plan,
			func(tb testing.TB) {
				requireReuseRowBounds(tb, p.name, p.plan, reads, bounds)
			},
		)
	}
}
