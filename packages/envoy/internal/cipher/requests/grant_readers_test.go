package requests

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/oidc"
)

// mainEnrollmentRequestsQuery preserves main's grant expiry test. The pending arm captures the
// listing contract: this enrollment's unexpired, pending requests only.
const mainEnrollmentRequestsQuery = `select g.id, g.request_id, g.approver, g.expires_at, coalesce(nullif(e.session_id, ''), nullif(r.session_id, '')), r.reason, g.created_at from grants g
		join enrollments e on e.id=g.enrollment_id
		join requests r on r.id=g.request_id
		where g.enrollment_id=$1 and g.revoked_at is null and (g.expires_at is null or g.expires_at > now())
		and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at)
		and (g.expires_at is null or g.expires_at > clock_timestamp())
		union all
		select null, r.id, null, null, coalesce(nullif(e.session_id, ''), nullif(r.session_id, '')), r.reason, r.created_at
		from requests r join enrollments e on e.id=r.enrollment_id
		where r.enrollment_id=$1 and r.state='pending' and r.pending_expires_at > clock_timestamp()
		and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at)
		order by expires_at nulls last, created_at, request_id`

// mainProxyGrantsOfEnrollmentQuery is ProxyGrantsOfEnrollment's statement on main, with e.issuer
// among its columns, and p.name and p.slot after g.id in its order by, as the statement orders
// them: with g.id alone the rows of one grant tie, and two plans can answer them in two orders.
const mainProxyGrantsOfEnrollmentQuery = `select g.id, g.request_id, g.expires_at, r.reason, coalesce(r.decided_by, ''),
		p.name, p.slot, p.placeholder,
		e.runtime_id, coalesce(e.session_id, ''), coalesce(e.operator, ''), e.kind, e.operator, e.subject, e.issuer, e.projects, c.service
		from grants g
		join enrollments e on e.id = g.enrollment_id
		join requests r on r.id = g.request_id
		join airlock_placeholders p on p.grant_id = g.id
		left join launcher_credentials c on c.id = e.launcher_credential_id
		where g.enrollment_id = $1 and g.id::text <> $2 and g.revoked_at is null and (g.expires_at is null or g.expires_at > now()) and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at)
		and exists (select 1 from airlock_placeholders b where b.grant_id = g.id and b.name = any($3))
		order by g.id, p.name, p.slot`

// frozenGrantsForApproverQuery is GrantsForApprover's statement, which selects a person's grants
// by three relationships alone: the grant's approver is $1, the person, or one of $2, the person's
// group approvers, or its enrollment records $1 as its operator. It selects e.issuer, enr.issuer
// and the service of each enrollment's login among its columns, which decide whom a person's pod
// of a role namespace acts for. grantsForApproverQuery is the same text with whether each
// enrollment holds a managed recipient beside those columns; grants_live_expiry is the index that
// serves its expiry test.
const frozenGrantsForApproverQuery = `select g.id, r.record_id, e.kind, e.runtime_id, coalesce(e.operator,''), e.slot, coalesce(g.approver,''), coalesce(r.decided_by,''), g.expires_at, g.created_at,
		coalesce((select array_agg(rs.name order by rs.name) from request_secrets rs where rs.request_id=r.id and rs.decision<>'deny'), '{}'),
		coalesce(e.projects, '{}'), e.subject, e.issuer, (select c.service from launcher_credentials c where c.id = e.launcher_credential_id), r.reason, coalesce(enr.kind, ''), enr.operator, enr.subject, enr.issuer, coalesce(enr.projects, '{}'), (select c.service from launcher_credentials c where c.id = enr.launcher_credential_id)
		from grants g
		join requests r on r.id=g.request_id
		join enrollments e on e.id=g.enrollment_id
		left join credential_requests cr on cr.id=r.record_id
		left join enrollments enr on enr.id=cr.enrollment_id
		where g.revoked_at is null and (g.expires_at is null or g.expires_at > now())
		and (g.approver=$1 or e.operator=$1 or g.approver = any($2::text[]))
		order by g.created_at desc`

// mainGetRequestQuery is Get's first statement on main.
const mainGetRequestQuery = `select r.id, r.state, r.enrollment_id, r.lifetime_seconds, r.decided_at, r.decided_by, r.decision_detail, r.record_id, cr.approver,
		(select g.id::text from grants g where g.request_id=r.id and g.revoked_at is null limit 1), r.state='pending' and coalesce(r.judge_until > now(), false)
		from requests r left join credential_requests cr on cr.id = r.record_id where r.id=$1`

// mainWithholdReadQuery is withhold's read on main.
const mainWithholdReadQuery = `select
			array(select name from request_secrets where request_id=$2 and decision=$3),
			array(select name from withheld_secrets where enrollment_id=$1),
			array(select distinct a.name from grants g join request_secrets a on a.request_id=g.request_id and a.decision=$3
				where g.enrollment_id=$1 and g.revoked_at is null and (g.expires_at is null or g.expires_at > now()))`

// mainWithholdWriteQuery is withhold's write on main.
const mainWithholdWriteQuery = `with withheld as (
			insert into withheld_secrets (enrollment_id, name) select $1, unnest($4::text[])
			on conflict do nothing
			returning name
		), ended as (
			update grants g set revoked_at=now(), revoked_by=$2
			where g.enrollment_id=$1 and g.revoked_at is null and (g.expires_at is null or g.expires_at > now())
			and exists (select 1 from request_secrets a where a.request_id=g.request_id and a.decision=$3 and a.name=any($5::text[]))
			returning g.id, g.request_id
		), audited as (
			insert into audit (kind, enrollment_id, request_id, grant_id, actor, detail)
			select 'grant.revoked', $1, e.request_id, e.id, $2, jsonb_build_object('withheld', (select jsonb_agg(a.name order by a.name)
				from request_secrets a where a.request_id=e.request_id and a.decision=$3 and a.name=any($5::text[])))
			from ended e
			returning grant_id, request_id, detail
		)
		select coalesce((select jsonb_agg(name order by name) from withheld), '[]'::jsonb),
			coalesce((select jsonb_agg(jsonb_build_object('grant', grant_id, 'request', request_id, 'detail', detail) order by grant_id) from audited), '[]'::jsonb)`

// mainHoldsForItsSessionProbe is enrollmentHoldsForItsSession as main wrote it, read over one
// enrollment as wouldGoDormant reads the rule.
const mainHoldsForItsSessionProbe = `select exists (select 1 from grants g where g.enrollment_id=e.id and g.revoked_at is null and (g.expires_at is null or g.expires_at > now()))
				or exists (select 1 from requests r where r.enrollment_id=e.id and r.state='pending') from enrollments e where e.id=$1`

// holdsForItsSessionProbe is enrollmentHoldsForItsSession read over one enrollment, the way
// wouldGoDormant reads the rule.
var holdsForItsSessionProbe = `select ` + enrollmentHoldsForItsSession + ` from enrollments e where e.id=$1`

const (
	// grantReaderMappedAccount is the service account of a person's pod enrolled for
	// fixtureOperator, as BROKER_POD_OPERATORS maps one.
	grantReaderMappedAccount = "system:serviceaccount:legion:sami-pod"
	// grantReaderUnmappedAccount is the service account of a person's pod enrolled for
	// otherPerson.
	grantReaderUnmappedAccount = "system:serviceaccount:legion:alice-pod"
	// grantReaderGroup is a group approver, as a grant records one.
	grantReaderGroup = record.GroupPrefix + "infra@example.com"
)

// grantReader is one statement under test beside its reference: its name, the reference's frozen
// text, the text the code runs, whether its answer's arrays carry no order (an array(select ...)
// without order by), which the comparison then sorts, and the deliberately wrong variant of the
// new text the comparison must catch.
type grantReader struct {
	name, main, statement string
	sortArrays            bool
	control               grantReaderControl
}

// grantReaderControl names a wrong variant of a statement: old, which must appear exactly once in
// it, replaced by replacement.
type grantReaderControl struct {
	name, old, replacement string
}

// grantReaderCall is one argument set a statement is run with, labelled for failure messages.
type grantReaderCall struct {
	label string
	args  []any
}

// runGrantReader runs query with args in a transaction of its own that it rolls back, so a write
// is measured and leaves nothing behind, and answers each row as text (formatGrantReaderValue)
// without the columns at the positions in added, counted from 0.
func runGrantReader(t *testing.T, ctx context.Context, pool *pgxpool.Pool, query string, sortArrays bool, args []any, added []int) []string {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		t.Fatalf("run %v: %v\nquery:\n%s", args, err, query)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read a row of %v: %v", args, err)
		}
		parts := make([]string, 0, len(values))
		for i, v := range values {
			if !slices.Contains(added, i) {
				parts = append(parts, formatGrantReaderValue(v, sortArrays))
			}
		}
		out = append(out, "("+strings.Join(parts, ", ")+")")
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %v: %v\nquery:\n%s", args, err, query)
	}
	return out
}

// formatGrantReaderValue spells one value of a row: a uuid as a uuid, null as <null>, and an array
// element by element, sorted where sortArrays is set, since an array(select ...) without order by
// fixes no element order.
func formatGrantReaderValue(v any, sortArrays bool) string {
	switch v := v.(type) {
	case nil:
		return "<null>"
	case [16]byte:
		return uuid.UUID(v).String()
	case []any:
		parts := make([]string, len(v))
		for i, e := range v {
			parts[i] = formatGrantReaderValue(e, sortArrays)
		}
		if sortArrays {
			sort.Strings(parts)
		}
		return "[" + strings.Join(parts, " ") + "]"
	}
	return fmt.Sprint(v)
}

// grantReaderDifferences runs oracle and candidate for every call and answers one line for each
// call whose answers differ in length, row content or row order, the rows oracle answered over all
// calls, and how many distinct answers it gave, so a caller can hold the fixture to telling states
// apart. It leaves out candidate's columns at the positions in added, which oracle does not have.
func grantReaderDifferences(t *testing.T, ctx context.Context, pool *pgxpool.Pool, oracle, candidate string, sortArrays bool, added []int, calls []grantReaderCall) (diffs []string, oracleRows, distinctAnswers int) {
	t.Helper()
	answers := map[string]bool{}
	for _, c := range calls {
		want := runGrantReader(t, ctx, pool, oracle, sortArrays, c.args, nil)
		got := runGrantReader(t, ctx, pool, candidate, sortArrays, c.args, added)
		oracleRows += len(want)
		answers[strings.Join(want, "\n")] = true
		if slices.Equal(want, got) {
			continue
		}
		at := 0
		for at < len(want) && at < len(got) && want[at] == got[at] {
			at++
		}
		diffs = append(diffs, fmt.Sprintf("%s: got %d rows, want %d; first difference at row %d: got %s, want %s",
			c.label, len(got), len(want), at, rowAt(got, at), rowAt(want, at)))
	}
	return diffs, oracleRows, len(answers)
}

func rowAt(rows []string, at int) string {
	if at >= len(rows) {
		return "<none>"
	}
	return rows[at]
}

// setGrantApprovers gives enrollmentID's grants, in created_at order, approvers in turn from
// approvers, "" writing null (a grant the policy gave without asking).
func setGrantApprovers(t *testing.T, ctx context.Context, pool *pgxpool.Pool, enrollmentID string, approvers []string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update grants g set approver = nullif(($2::text[])[1 + (n.rn % cardinality($2::text[]))], '')
		from (select id, row_number() over (order by created_at) as rn from grants where enrollment_id = $1) n
		where g.id = n.id`, enrollmentID, approvers); err != nil {
		t.Fatalf("set the approvers of %s's grants: %v", enrollmentID, err)
	}
}

// recordEveryOtherRequest gives every other request of enrollmentID a credential-request record
// approver decided, asked by askedBy, as a request that needed a person carries one.
func recordEveryOtherRequest(t *testing.T, ctx context.Context, pool *pgxpool.Pool, enrollmentID, askedBy, approver string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into credential_requests (id, body, kind, approver, enrollment_id, expires_at)
		select 'grant-readers-' || r.id, '{}', 'agent_secret', $2, $3, now() + interval '1 day'
		from (select id, row_number() over (order by id) as rn from requests where enrollment_id = $1) r
		where r.rn % 2 = 0`, enrollmentID, approver, askedBy); err != nil {
		t.Fatalf("insert the records of %s's requests: %v", enrollmentID, err)
	}
	if _, err := pool.Exec(ctx, `update requests r set record_id = cr.id, decided_by = case when r.state <> 'pending' then $2 end
		from credential_requests cr where cr.id = 'grant-readers-' || r.id and r.enrollment_id = $1`, enrollmentID, approver); err != nil {
		t.Fatalf("point %s's requests at their records: %v", enrollmentID, err)
	}
}

// placeEveryNamedGrant writes an airlock placeholder for each name but skip of every grant of
// enrollmentID, one slot each, as a release writes them.
func placeEveryNamedGrant(t *testing.T, ctx context.Context, pool *pgxpool.Pool, enrollmentID, skip string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into airlock_placeholders (placeholder_sha256, placeholder, grant_id, name, slot, expires_at)
		select md5(g.id::text || s.name), 'placeholder-' || g.id || '-' || s.name, g.id, s.name, 'value', g.expires_at
		from grants g join request_secrets s on s.request_id = g.request_id
		where g.enrollment_id = $1 and s.name <> $2`, enrollmentID, skip); err != nil {
		t.Fatalf("place the grants of %s: %v", enrollmentID, err)
	}
}

// TestGrantReadersAnswerAsMainDoes is the oracle of the statements that read grants for one
// enrollment, one request or a person's grants among the broker's live grants: over grants live
// until a time and until the session ends, expired, revoked while live and revoked once expired,
// requests pending, denied, cancelled and expired, grants with and without placeholders, records
// asked by another enrollment, approvers that are a person, record.AnyoneApprover, a group and
// none (automatic grants of a service's pod and of persons' pods), an ended enrollment, one whose
// lease lapsed and a moved session, each statement answers the same rows in the same order as its
// frozen reference statement for every argument set. A control per statement holds the comparison
// to failing when the new statement is deliberately wrong. An enrollment reader's control drops
// its expiry test written literally as grants_enrollment_live_expiry keys it, so a statement that
// does not write that text fails here as well as in the plan test. ProxyGrantsOfEnrollment's and
// GrantsForApprover's statements also answer whether an enrollment holds a managed recipient, which
// main did not read: the comparison leaves those columns out, and
// TestTheGrantReadersDecideAManagedRecipientsPodByTheManagedRosterRule holds them through the
// readers themselves.
// If this test fails because it is brittle, delete it.
func TestGrantReadersAnswerAsMainDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, holder, _, _ := newFixture(t)
	st := m.Store
	pool := st.Pool
	session := func(label, operator string) string {
		id, _ := newEnrollment(t, st, "session", label+"-"+t.Name(), new(operator), nil)
		return id
	}
	other := session("other", fixtureOperator)
	alices := session("alice", otherPerson)
	servicePod, _ := newServiceEnrollment(t, st, fixtureService, fixtureSubject, "service-pod-"+t.Name())
	mappedPod, _ := insertEnrollment(t, st, "pod", "mapped-pod-"+t.Name(), new(fixtureOperator), new(fixtureService), new(grantReaderMappedAccount))
	unmappedPod, _ := insertEnrollment(t, st, "pod", "unmapped-pod-"+t.Name(), new(otherPerson), new(fixtureService), new(grantReaderUnmappedAccount))
	ended := session("ended", fixtureOperator)
	lapsed := session("lapsed", fixtureOperator)
	movedFrom := session("moved-from", fixtureOperator)
	movedTo := session("moved-to", fixtureOperator)
	expiredOnly := session("expired-only", fixtureOperator)
	revokedOnly := session("revoked-only", fixtureOperator)
	pendingOnly := session("pending-only", fixtureOperator)
	empty := session("empty", fixtureOperator)

	initReuseSeedSequence(t, ctx, pool)
	origin := time.Now().UTC().Add(-24 * time.Hour)
	seedReuseGroup(t, ctx, pool, holder, origin, reuseSeedGroup{
		copies:     1,
		states:     []string{"granted", "denied", "pending", "cancelled", "expired"},
		lifetimes:  []string{"null", "900"},
		nameSets:   []string{"", "ALPHA", "ALPHA,BETA", "GAMMA"},
		grantKinds: []string{"", "live", "live_session", "revoked", "revoked_session", "revoked_expired", "expired"},
	})
	small := reuseSeedGroup{
		copies:     1,
		states:     []string{"granted", "pending"},
		lifetimes:  []string{"900"},
		nameSets:   []string{"ALPHA", "ALPHA,BETA", "GAMMA"},
		grantKinds: []string{"live", "live_session", "revoked", "expired"},
	}
	for _, enr := range []string{other, alices, servicePod, mappedPod, unmappedPod, ended, lapsed, movedFrom} {
		seedReuseGroup(t, ctx, pool, enr, origin, small)
	}
	seedReuseGroup(t, ctx, pool, expiredOnly, origin, reuseSeedGroup{
		copies: 1, states: []string{"granted"}, lifetimes: []string{"900"},
		nameSets: []string{"ALPHA", "ALPHA,BETA"}, grantKinds: []string{"expired"},
	})
	seedReuseGroup(t, ctx, pool, revokedOnly, origin, reuseSeedGroup{
		copies: 1, states: []string{"granted"}, lifetimes: []string{"900"},
		nameSets: []string{"ALPHA", "ALPHA,BETA"}, grantKinds: []string{"revoked", "revoked_session", "revoked_expired"},
	})
	seedReuseGroup(t, ctx, pool, pendingOnly, origin, reuseSeedGroup{
		copies: 1, states: []string{"pending"}, lifetimes: []string{"900"},
		nameSets: []string{"ALPHA"}, grantKinds: []string{""},
	})

	approvers := map[string][]string{
		holder:      {"", fixtureOperator, otherPerson, record.AnyoneApprover, grantReaderGroup},
		other:       {fixtureOperator, record.AnyoneApprover},
		alices:      {otherPerson, grantReaderGroup, ""},
		servicePod:  {"", record.AnyoneApprover},
		mappedPod:   {"", fixtureOperator},
		unmappedPod: {"", otherPerson},
		ended:       {"", fixtureOperator},
		lapsed:      {"", fixtureOperator},
		movedFrom:   {"", fixtureOperator},
		expiredOnly: {"", fixtureOperator, record.AnyoneApprover},
		revokedOnly: {"", fixtureOperator, record.AnyoneApprover},
	}
	for enr, names := range approvers {
		setGrantApprovers(t, ctx, pool, enr, names)
	}
	if _, err := pool.Exec(ctx, `update request_secrets set decision = case name when 'BETA' then 'approval' when 'GAMMA' then 'deny' else decision end`); err != nil {
		t.Fatalf("vary the decisions: %v", err)
	}
	recordEveryOtherRequest(t, ctx, pool, holder, other, fixtureOperator)
	recordEveryOtherRequest(t, ctx, pool, movedFrom, movedFrom, otherPerson)
	if _, err := pool.Exec(ctx, `update requests set decision_detail = 'fixture denial detail' where state = 'denied'`); err != nil {
		t.Fatalf("seed denial detail: %v", err)
	}
	if _, err := pool.Exec(ctx, `update requests set judge_until = now() + interval '1 hour' where enrollment_id = $1 and state = 'pending' and lifetime_seconds is null`, holder); err != nil {
		t.Fatalf("hold the holder's pending requests for the judge: %v", err)
	}
	for _, enr := range []string{holder, other, alices, servicePod, mappedPod, unmappedPod, ended, lapsed, movedFrom, expiredOnly, revokedOnly} {
		placeEveryNamedGrant(t, ctx, pool, enr, "GAMMA")
	}
	moveSession(t, m, movedFrom, movedTo)
	if _, err := pool.Exec(ctx, `update enrollments set revoked_at = now() where id = $1`, ended); err != nil {
		t.Fatalf("end enrollment %s: %v", ended, err)
	}
	lapseLease(t, m, lapsed)
	withholdFrom(t, ctx, pool, holder, "BETA")

	var totalGrants, distinctTimestamps int
	if err := pool.QueryRow(ctx, `select count(*), count(distinct created_at) from grants`).Scan(&totalGrants, &distinctTimestamps); err != nil {
		t.Fatalf("check grant created_at distinctness: %v", err)
	}
	if totalGrants == 0 || totalGrants != distinctTimestamps {
		t.Fatalf("fixture has %d grants with %d distinct created_at values; every grant must carry a distinct created_at", totalGrants, distinctTimestamps)
	}

	enrollments := []namedEnrollment{
		{"holder", holder}, {"other", other}, {"alice's", alices}, {"service pod", servicePod},
		{"mapped pod", mappedPod}, {"unmapped pod", unmappedPod}, {"ended", ended}, {"lapsed", lapsed},
		{"moved-from", movedFrom}, {"moved-to", movedTo}, {"expired-only", expiredOnly},
		{"revoked-only", revokedOnly}, {"pending-only", pendingOnly}, {"empty", empty},
	}
	var holderLiveGrant, holderRequest string
	if err := pool.QueryRow(ctx, `select g.id::text, g.request_id::text from grants g join airlock_placeholders p on p.grant_id = g.id
		where g.enrollment_id = $1 and g.revoked_at is null and g.expires_at > now() order by g.created_at limit 1`, holder).Scan(&holderLiveGrant, &holderRequest); err != nil {
		t.Fatalf("read a live grant of the holder: %v", err)
	}
	var requestIDs []string
	if err := pool.QueryRow(ctx, `select array_agg(id::text order by id) from requests`).Scan(&requestIDs); err != nil {
		t.Fatalf("read the request ids: %v", err)
	}

	var liveCalls, proxyCalls, getCalls, withholdReadCalls, withholdWriteCalls, probeCalls []grantReaderCall
	for _, enr := range enrollments {
		liveCalls = append(liveCalls, grantReaderCall{enr.label, []any{enr.id}})
		probeCalls = append(probeCalls, grantReaderCall{enr.label, []any{enr.id}})
		for _, names := range [][]string{{"ALPHA"}, {"BETA"}, {"GAMMA"}, {"ALPHA", "BETA"}} {
			for _, except := range []string{"", holderLiveGrant} {
				proxyCalls = append(proxyCalls, grantReaderCall{fmt.Sprintf("%s names=%v except=%q", enr.label, names, except), []any{enr.id, except, names}})
			}
		}
		for _, request := range []string{holderRequest, uuid.NewString()} {
			withholdReadCalls = append(withholdReadCalls, grantReaderCall{fmt.Sprintf("%s request=%s", enr.label, request), []any{enr.id, request, policy.Automatic}})
		}
		for _, names := range []struct{ fresh, covered []string }{
			{[]string{"ALPHA"}, []string{"ALPHA"}},
			{[]string{}, []string{"ALPHA", "BETA"}},
			{[]string{"GAMMA"}, []string{}},
		} {
			withholdWriteCalls = append(withholdWriteCalls, grantReaderCall{fmt.Sprintf("%s fresh=%v covered=%v", enr.label, names.fresh, names.covered),
				[]any{enr.id, "grant-readers-actor", policy.Automatic, names.fresh, names.covered}})
		}
	}
	for _, id := range append(requestIDs, uuid.NewString()) {
		getCalls = append(getCalls, grantReaderCall{"request " + id, []any{id}})
	}
	approverCalls := []grantReaderCall{
		{"the operator", []any{fixtureOperator, []string{}}},
		{"alice in the group", []any{otherPerson, []string{grantReaderGroup}}},
		{"alice alone", []any{otherPerson, []string{}}},
		{"a member of the group alone", []any{"bob@example.com", []string{grantReaderGroup}}},
		{"a person nothing names", []any{"carol@example.com", []string{}}},
	}

	const expiry = " and coalesce(g.expires_at, 'infinity'::timestamptz) > now()"
	const originalGetColumns = `select id, state, enrollment_id, lifetime_seconds, decided_at, decided_by, detail, record_id, approver, grant_id, judge_deciding from (`
	const originalGetAliases = `) as r(id, state, enrollment_id, lifetime_seconds, decided_at, decided_by, detail, record_id, approver, grant_id, judge_deciding)`
	readers := []struct {
		grantReader
		calls []grantReaderCall
	}{
		{grantReader{"EnrollmentRequests", mainEnrollmentRequestsQuery, enrollmentRequestsQuery, false,
			grantReaderControl{"without_expiry_adds_expired_grants",
				expiry + " and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at) and (g.expires_at is null or g.expires_at > clock_timestamp())",
				" and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at)"}}, liveCalls},
		{grantReader{"ProxyGrantsOfEnrollment", mainProxyGrantsOfEnrollmentQuery, proxyGrantsOfEnrollmentQuery, false,
			grantReaderControl{"without_expiry_adds_expired_grants", expiry, ""}}, proxyCalls},
		{grantReader{"GrantsForApprover", frozenGrantsForApproverQuery, grantsForApproverQuery, false,
			grantReaderControl{"without_expiry_adds_expired_grants", " and (g.expires_at is null or g.expires_at > now())", ""}}, approverCalls},
		{grantReader{"Get", mainGetRequestQuery, originalGetColumns + getRequestQuery + originalGetAliases, false,
			grantReaderControl{"without_revoked_test_answers_revoked_grants", " and g.revoked_at is null limit 1", " limit 1"}}, getCalls},
		{grantReader{"withhold read", mainWithholdReadQuery, withholdReadQuery, true,
			grantReaderControl{"without_expiry_adds_expired_grants_names", expiry, ""}}, withholdReadCalls},
		{grantReader{"withhold write", mainWithholdWriteQuery, withholdWriteQuery, false,
			grantReaderControl{"without_expiry_revokes_expired_grants", expiry, ""}}, withholdWriteCalls},
		{grantReader{"enrollmentHoldsForItsSession", mainHoldsForItsSessionProbe, holdsForItsSessionProbe, false,
			grantReaderControl{"without_expiry_holds_for_expired_grants", expiry, ""}}, probeCalls},
	}
	added := map[string][]int{"ProxyGrantsOfEnrollment": {17}, "GrantsForApprover": {15, 23}}
	for _, r := range readers {
		t.Run(strings.ReplaceAll(r.name, " ", "_"), func(t *testing.T) {
			diffs, oracleRows, distinct := grantReaderDifferences(t, ctx, pool, r.main, r.statement, r.sortArrays, added[r.name], r.calls)
			if oracleRows == 0 || distinct < 2 {
				t.Fatalf("the reference of %s answered %d rows in %d distinct answers over %d calls; the fixture must tell states apart", r.name, oracleRows, distinct, len(r.calls))
			}
			if len(diffs) > 0 {
				t.Fatalf("%s disagrees with its reference statement on %d of %d calls:\n  %s", r.name, len(diffs), len(r.calls), strings.Join(diffs, "\n  "))
			}
			variant := replaceOnce(t, r.control.name, r.statement, r.control.old, r.control.replacement)
			if diffs, _, _ := grantReaderDifferences(t, ctx, pool, r.main, variant, r.sortArrays, added[r.name], r.calls); len(diffs) == 0 {
				t.Errorf("control %s of %s passed the oracle comparison with 0 differences; the oracle must catch it", r.control.name, r.name)
			}
		})
	}
	t.Run("GetRequester", func(t *testing.T) {
		const reason = "fixture requester reason"
		created := origin.Truncate(time.Microsecond)
		for _, tc := range []struct {
			name, enrollmentSession, requestSession string
			want                                    *string
		}{
			{"enrollment takes precedence", "fixture-enrollment-session", "fixture-body-session", new("fixture-enrollment-session")},
			{"body is the fallback", "", "fixture-body-session", new("fixture-body-session")},
			{"neither names a session", "", "", nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := pool.Exec(ctx, `update enrollments set session_id = nullif($2, '') where id = $1`, holder, tc.enrollmentSession); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `update requests set session_id = nullif($2, ''), reason = $3, created_at = $4 where id = $1`, holderRequest, tc.requestSession, reason, created); err != nil {
					t.Fatal(err)
				}
				got, err := m.Get(ctx, holderRequest)
				if err != nil {
					t.Fatal(err)
				}
				if (got.SessionID == nil) != (tc.want == nil) || deref(got.SessionID) != deref(tc.want) ||
					got.Reason != reason || !got.CreatedAt.Equal(created) {
					t.Errorf("Get requester = (%q, %q, %v), want (%q, %q, %v)",
						deref(got.SessionID), got.Reason, got.CreatedAt, deref(tc.want), reason, created)
				}
			})
		}
	})
}

// withholdFrom withholds name from enrollmentID, as a withhold writes it.
func withholdFrom(t *testing.T, ctx context.Context, pool *pgxpool.Pool, enrollmentID, name string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into withheld_secrets (enrollment_id, name) values ($1, $2)`, enrollmentID, name); err != nil {
		t.Fatalf("withhold %s from %s: %v", name, enrollmentID, err)
	}
}

// TestTheGrantReadersDecideAManagedRecipientsPodByTheManagedRosterRule: two pods of engineering's
// one account, enrolled for fixtureOperator under the person login service while engineering's
// roster lists fixtureOperator, each hold a live grant the proxy carries. One pod then holds a
// managed recipient that no managed worker of its issuer runs, so the managed roster rule has it
// act for nobody; the other holds none and acts for fixtureOperator, whom the roster lists. The
// enrollment that holds a grant decides two readers. ProxyGrantsOfEnrollment carries the ordinary
// pod's grant and refuses the managed pod's as the grant of a pod that acts for nobody.
// GrantsForApprover lists the ordinary pod's grant to fixtureOperator and not the managed pod's.
// The enrollment that asked for a grant decides what a group's member outside a private project
// sees: two pods of a service each hold a grant that a group listing outsider approved, one asked
// by each person's pod, and both person's pods name PRIV, which does not list outsider. outsider sees the grant the managed
// pod asked, whose credential acts for nobody and so names no project, and not the grant the
// ordinary pod asked for fixtureOperator, whose credential names PRIV.
// If this test fails because it is brittle, delete it.
func TestTheGrantReadersDecideAManagedRecipientsPodByTheManagedRosterRule(t *testing.T) {
	t.Parallel()
	const roster = "engineering@example.com"
	ctx := t.Context()
	m, _, _, _ := newPlaceholderFixture(t, bound(rule("AWS_KEY", "aws")))
	retag(t, m, policytest.Secret("AWS_KEY", policy.OwnerShared, policy.TierAgent, `{"acc`+`ess_key_id":"AKI`+`AONE","sec`+`ret_acc`+`ess_key":"real-secret"}`))
	m.Issuers = []oidc.NamedIssuer{{Name: "central", URL: "https://central.issuer.example"}}
	directory := groupstest.New()
	directory.Set(roster, fixtureOperator)
	m.Persons.Persons = &podperson.Persons{
		Issuer: "central", Rosters: map[string]string{"engineering": roster}, Domain: "example.com", Groups: directory,
	}
	pod := personPod{person: fixtureOperator, service: podperson.LoginService, account: "system:serviceaccount:engineering:agent-session"}
	carried := func(enr string, key *ecdsa.PrivateKey) string {
		t.Helper()
		_, grantID := grantOf(t, m, enr, key, "carried by the airlock", "AWS_KEY")
		if release, err := m.Values(ctx, grantID, enr, ReleaseCall{}); err != nil || release.Airlock == nil || release.Airlock.ProxyPassword == "" {
			t.Fatalf("Values(AWS_KEY) of %s = %+v, %v; want a placeholder release", enr, release, err)
		}
		return grantID
	}
	ordinary, ordinaryKey := pod.enroll(t, m.Store, "ordinary-pod-"+t.Name())
	managed, managedKey := pod.enroll(t, m.Store, "managed-pod-"+t.Name())
	ordinaryGrant, managedGrant := carried(ordinary, ordinaryKey), carried(managed, managedKey)
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set managed_recipient = jsonb_build_object('pod_uid', 'managed-pod') where id = $1`, managed); err != nil {
		t.Fatalf("give the managed pod its managed recipient: %v", err)
	}

	got, err := m.ProxyGrantsOfEnrollment(ctx, ordinary, "", []string{"AWS_KEY"})
	if err != nil || !slices.Equal(grantIDs(got), []string{ordinaryGrant}) {
		t.Errorf("ProxyGrantsOfEnrollment(the ordinary pod) = %v, %v; want its grant %s", grantIDs(got), err, ordinaryGrant)
	}
	got, err = m.ProxyGrantsOfEnrollment(ctx, managed, "", []string{"AWS_KEY"})
	if !errors.Is(err, ErrGrantNotLive) || !errors.Is(err, errPersonPodActsForNobody) || len(got) != 0 {
		t.Errorf("ProxyGrantsOfEnrollment(the managed pod) = %v, %v; want no grant, refused as a pod that acts for nobody", grantIDs(got), err)
	}
	if listed := approverGrants(t, m, fixtureOperator); !slices.Equal(listed, []string{ordinaryGrant}) {
		t.Errorf("GrantsForApprover(%s) = %v; want the ordinary pod's grant %s alone, not the managed pod's %s", fixtureOperator, listed, ordinaryGrant, managedGrant)
	}

	askedBy := func(asker string) string {
		t.Helper()
		service, serviceKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "asked-by-"+asker)
		_, grantID := grantOf(t, m, service, serviceKey, "service work", "SERVICE_KEY")
		linked, err := m.Store.Pool.Exec(ctx, `with chosen as (
				select request_id from grants where id = $1
			), added as (
				insert into credential_requests (id, body, kind, approver, enrollment_id, expires_at)
				select 'grant-readers-asked-' || request_id, '{}', 'agent_secret', $2, $3, now() + interval '1 day'
				from chosen returning id
			)
			update requests r set record_id = added.id from chosen, added where r.id = chosen.request_id`,
			grantID, approversForm, asker)
		if err != nil || linked.RowsAffected() != 1 {
			t.Fatalf("record %s as the asker of grant %s: %d rows, %v", asker, grantID, linked.RowsAffected(), err)
		}
		if _, err := m.Store.Pool.Exec(ctx, `update grants set approver = $2 where id = $1`, grantID, approversForm); err != nil {
			t.Fatalf("record %s as the approver of grant %s: %v", approversForm, grantID, err)
		}
		return grantID
	}
	askedByOrdinary, askedByManaged := askedBy(ordinary), askedBy(managed)
	directory.Set(approversGroup, outsider)
	m.Groups = directory
	nameProjects(t, m, ordinary, privProject)
	nameProjects(t, m, managed, privProject)
	stand := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{privProject: privateTeam(fixtureOperator)},
		map[string]string{fixtureOperator: projectaccess.MemberFull, outsider: projectaccess.MemberFull})
	m.Projects = projectaccess.New(stand.URL, stand.Account, nil)
	if listed := approverGrants(t, m, outsider); !slices.Equal(listed, []string{askedByManaged}) {
		t.Errorf("GrantsForApprover(%s) = %v; want the grant the managed pod asked, %s, alone, not the one the ordinary pod asked, %s", outsider, listed, askedByManaged, askedByOrdinary)
	}
}

// TestGrantReadersReadOnlyTheGrantsTheyAnswerFor pins the plans of the statements that read grants
// for one enrollment, one request or a person's grants among the broker's live grants. The caller
// holds thousands of expired and revoked grants beside 3 live ones, each grant holding the
// placeholders of the names its live grants hold, and 40 other enrollments hold thousands more
// expired and revoked grants beside 25 live ones each; every grant's expiry follows its insert
// order. For each statement the generic plan reads grants through an index condition, and its
// analyzed custom, generic and planner-default plans read at most the grants the statement
// answers for: the caller's live grants, the broker's live grants (GrantsForApprover, which
// selects a person's among them), or the request's one grant (Get). withhold's read and write
// read at most the live grants' names from request_secrets too. No plan of a read keyed by the
// enrollment reads through grants_live_expiry, the broker-wide index, LiveGrants' order by
// expires_at included. Each reference statement fails the same bound on every plan; Get's is
// main's own text and GrantsForApprover's is the code's own, so their controls are that text
// without the index migration 0057 builds for it (grants_request, grants_live_expiry), dropped in
// the transaction the plan is measured in and rolled back with it. A last control rebuilds
// grants_live_expiry on grantUnexpiredIndexed's expression and holds some plan of the enrollment
// readers to failing its bound under it, so the bounds catch the broker-wide index keyed that way.
// If this test fails because it is brittle, delete it.
func TestGrantReadersReadOnlyTheGrantsTheyAnswerFor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t)
	pool := st.Pool
	caller, _ := newEnrollment(t, st, "session", "plan-caller-"+t.Name(), new(fixtureOperator), nil)
	const (
		callerRevoked    = 1000
		callerExpired    = 2000
		liveTimedGrants  = 2
		liveSessionGrant = 1
		liveTotal        = liveTimedGrants + liveSessionGrant
		namesPerRequest  = 2
		liveSecretNames  = liveTotal * namesPerRequest
		piledEnrollments = 40
		piledPerKind     = 1000
		piledLive        = 25
	)

	initReuseSeedSequence(t, ctx, pool)
	origin := time.Now().UTC().Add(-24 * time.Hour)

	piled := make([]string, piledEnrollments)
	for i := range piled {
		piled[i], _ = newEnrollment(t, st, "session", fmt.Sprintf("plan-piled-%d-%s", i, t.Name()), new(otherPerson), nil)
	}
	seedPiled := func(half []string) {
		for _, enr := range half {
			seedReuseGroup(t, ctx, pool, enr, origin, reuseSeedGroup{
				copies:     piledPerKind,
				states:     []string{"granted"},
				lifetimes:  []string{"900"},
				nameSets:   []string{""},
				grantKinds: []string{"expired", "revoked_expired"},
			})
			seedReuseGroup(t, ctx, pool, enr, origin, reuseSeedGroup{
				copies:     piledLive,
				states:     []string{"granted"},
				lifetimes:  []string{"900"},
				nameSets:   []string{"LIVE_A"},
				grantKinds: []string{"live"},
			})
		}
	}
	callerGroup := func(copies int, states, kinds []string, names string) reuseSeedGroup {
		return reuseSeedGroup{copies: copies, states: states, lifetimes: []string{"900"}, nameSets: []string{names}, grantKinds: kinds}
	}
	seedPiled(piled[:piledEnrollments/2])
	seedReuseGroup(t, ctx, pool, caller, origin, callerGroup(callerRevoked/2, []string{"granted"}, []string{"revoked", "revoked_session"}, "LIVE_A,LIVE_B"))
	seedReuseGroup(t, ctx, pool, caller, origin, callerGroup(callerExpired, []string{"granted"}, []string{"expired"}, "LIVE_A,LIVE_B"))
	seedReuseGroup(t, ctx, pool, caller, origin, callerGroup(liveTimedGrants, []string{"granted"}, []string{"live"}, "LIVE_A,LIVE_B"))
	seedReuseGroup(t, ctx, pool, caller, origin, callerGroup(liveSessionGrant, []string{"granted"}, []string{"live_session"}, "LIVE_A,LIVE_B"))
	seedReuseGroup(t, ctx, pool, caller, origin, callerGroup(500, []string{"denied", "pending"}, []string{""}, "OTHER_A,OTHER_B"))
	seedPiled(piled[piledEnrollments/2:])
	placeEveryNamedGrant(t, ctx, pool, caller, "")
	for _, enr := range piled {
		placeEveryNamedGrant(t, ctx, pool, enr, "")
	}

	if _, err := pool.Exec(ctx, `analyze grants, requests, request_secrets, enrollments, airlock_placeholders`); err != nil {
		t.Fatalf("analyze: %v", err)
	}

	var brokerLive int
	var liveRequest, pendingRequest string
	if err := pool.QueryRow(ctx, `select (select count(*) from grants where revoked_at is null and (expires_at is null or expires_at > now())),
		(select request_id::text from grants where enrollment_id = $1 and revoked_at is null and expires_at > now() order by created_at limit 1),
		(select id::text from requests where enrollment_id = $1 and state = 'pending' limit 1)`, caller).Scan(&brokerLive, &liveRequest, &pendingRequest); err != nil {
		t.Fatalf("read the fixture's live grants: %v", err)
	}
	if _, err := pool.Exec(ctx, `update requests set pending_expires_at = clock_timestamp() + interval '1 hour' where id=$1`, pendingRequest); err != nil {
		t.Fatalf("give the listing's pending control a live deadline: %v", err)
	}
	if want := liveTotal + piledEnrollments*piledLive; brokerLive != want {
		t.Fatalf("the broker holds %d live grants, want %d", brokerLive, want)
	}
	if got, pending, err := (&Machine{Store: st}).EnrollmentRequests(ctx, caller); err != nil || len(got) != liveTotal || len(pending) != 1 || pending[0].RequestID != pendingRequest {
		t.Fatalf("EnrollmentRequests(caller) = %d grants, pending %+v, %v; want %d grants and pending %s", len(got), pending, err, liveTotal, pendingRequest)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire connection for generic plans: %v", err)
	}
	defer conn.Release()
	quote := func(s string) string { return "'" + s + "'" }

	type planCase struct {
		name, main, statement string
		params, literals      []string
		args                  []any
		bounds                map[string]float64
		mainSchema            []string
		enrollmentKeyed       bool
	}
	enrollmentLive := map[string]float64{"grants": liveTotal}
	withoutGrantsRequest := []string{"drop index grants_request"}
	cases := []planCase{
		{"EnrollmentRequests", mainEnrollmentRequestsQuery, enrollmentRequestsQuery,
			[]string{"uuid"}, []string{quote(caller)}, []any{caller}, enrollmentLive, nil, true},
		{"ProxyGrantsOfEnrollment", mainProxyGrantsOfEnrollmentQuery, proxyGrantsOfEnrollmentQuery,
			[]string{"uuid", "text", "text[]"}, []string{quote(caller), "''", "'{LIVE_A}'"}, []any{caller, "", []string{"LIVE_A"}}, enrollmentLive, nil, true},
		{"GrantsForApprover", frozenGrantsForApproverQuery, grantsForApproverQuery,
			[]string{"text", "text[]"},
			[]string{quote(fixtureOperator), "'{}'"},
			[]any{fixtureOperator, []string{}},
			map[string]float64{"grants": float64(brokerLive)}, []string{"drop index grants_live_expiry"}, false},
		{"Get (a live grant's request)", mainGetRequestQuery, getRequestQuery,
			[]string{"uuid"}, []string{quote(liveRequest)}, []any{liveRequest}, map[string]float64{"grants": 1}, withoutGrantsRequest, false},
		{"Get (a pending request)", mainGetRequestQuery, getRequestQuery,
			[]string{"uuid"}, []string{quote(pendingRequest)}, []any{pendingRequest}, map[string]float64{"grants": 1}, withoutGrantsRequest, false},
		{"withhold read", mainWithholdReadQuery, withholdReadQuery,
			[]string{"uuid", "uuid", "text"}, []string{quote(caller), quote(liveRequest), quote(policy.Automatic)},
			[]any{caller, liveRequest, policy.Automatic}, map[string]float64{"grants": liveTotal, "request_secrets": liveSecretNames}, nil, true},
		{"withhold write", mainWithholdWriteQuery, withholdWriteQuery,
			[]string{"uuid", "text", "text", "text[]", "text[]"},
			[]string{quote(caller), "'grant-readers-actor'", quote(policy.Automatic), "'{LIVE_A}'", "'{LIVE_A}'"},
			[]any{caller, "grant-readers-actor", policy.Automatic, []string{"LIVE_A"}, []string{"LIVE_A"}},
			map[string]float64{"grants": liveTotal, "request_secrets": liveSecretNames}, nil, true},
		{"enrollmentHoldsForItsSession", mainHoldsForItsSessionProbe, holdsForItsSessionProbe,
			[]string{"uuid"}, []string{quote(caller)}, []any{caller}, enrollmentLive, nil, true},
	}

	requireNotBrokerWide := func(t *testing.T, subject string, plan json.RawMessage) {
		t.Helper()
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Index == "grants_live_expiry" {
				t.Errorf("%s reads grants through grants_live_expiry, the broker-wide index:\n%s", subject, explaintest.Outline(t, plan))
				return
			}
		}
	}
	for i, c := range cases {
		t.Run(strings.NewReplacer(" ", "_", "(", "", ")", "", "'", "").Replace(c.name), func(t *testing.T) {
			generic := explaintest.GenericPlan(t, ctx, conn, fmt.Sprintf("grant_reader_generic_%d", i), c.statement, c.params, c.literals, seqScanOff)
			if unkeyed := explaintest.ScansWithoutIndexCondOf(t, generic, "grants"); len(unkeyed) > 0 {
				t.Errorf("%s generic plan reads grants with no index condition %v:\n%s", c.name, unkeyed, explaintest.Outline(t, generic))
			}
			if c.enrollmentKeyed {
				requireNotBrokerWide(t, c.name+" generic plan", generic)
			}
			for _, p := range analyzedPlans(t, ctx, pool, conn, "new "+c.name, fmt.Sprintf("grant_reader_new_%d", i), c.statement, c.params, c.literals, c.args) {
				reads := explaintest.ScanReads(t, p.plan)
				t.Logf("%s reads: %v", p.name, reads)
				requireReuseRowBounds(t, p.name, p.plan, reads, c.bounds)
				if c.enrollmentKeyed {
					requireNotBrokerWide(t, p.name, p.plan)
				}
			}
			for _, p := range analyzedPlans(t, ctx, pool, conn, "main "+c.name, fmt.Sprintf("grant_reader_main_%d", i), c.main, c.params, c.literals, c.args, c.mainSchema...) {
				reads := explaintest.ScanReads(t, p.plan)
				t.Logf("%s reads: %v", p.name, reads)
				explaintest.RequireControlFails(t, p.name, "main's statement",
					"a read of only the grants the statement answers for from a read of every expired or revoked one", p.plan,
					func(tb testing.TB) { requireReuseRowBounds(tb, p.name, p.plan, reads, c.bounds) })
			}
		})
	}

	t.Run("control_broker_index_keyed_on_the_enrollment_expression", func(t *testing.T) {
		for _, ddl := range []string{
			"drop index grants_live_expiry",
			"create index grants_live_expiry on grants (coalesce(expires_at, 'infinity'::timestamptz)) where revoked_at is null",
			"analyze grants",
		} {
			if _, err := pool.Exec(ctx, ddl); err != nil {
				t.Fatalf("%s: %v", ddl, err)
			}
		}
		type measured struct {
			name   string
			plan   json.RawMessage
			reads  []explaintest.ScanRead
			bounds map[string]float64
		}
		var plans []measured
		for i, c := range cases {
			if !c.enrollmentKeyed {
				continue
			}
			for _, p := range analyzedPlans(t, ctx, pool, conn, "expression-keyed "+c.name, fmt.Sprintf("grant_reader_expression_%d", i), c.statement, c.params, c.literals, c.args) {
				reads := explaintest.ScanReads(t, p.plan)
				t.Logf("%s reads: %v", p.name, reads)
				plans = append(plans, measured{p.name, p.plan, reads, c.bounds})
			}
		}
		explaintest.RequireControlFails(t, "the enrollment readers' plans", "a grants_live_expiry keyed on grantUnexpiredIndexed's expression",
			"an enrollment reader that reads its enrollment's live grants from one that reads the broker's", plans[0].plan,
			func(tb testing.TB) {
				for _, p := range plans {
					requireReuseRowBounds(tb, p.name, p.plan, p.reads, p.bounds)
				}
			})
	})
}
