// holds_for_its_session_test.go holds the two checks of holdsForItsSession's grant test
// (dispatch://INFRA-7767 R5): that the probe answers as main's text did for every shape of
// enrollment, and that its plan reads an enrollment's grants through grants_enrollment_live_expiry
// and passes over none of the expired grants the enrollment has piled up, where main's text reads
// every one of them before its first live grant.
package enroll

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// mainHoldsForItsSession is holdsForItsSession as main wrote it before dispatch://INFRA-7767 R5,
// frozen as a literal so a later edit of the constant cannot move the oracle.
const mainHoldsForItsSession = `exists (select 1 from grants g where g.enrollment_id=e.id and g.revoked_at is null and (g.expires_at is null or g.expires_at > now()))
				or exists (select 1 from requests r where r.enrollment_id=e.id and r.state='pending')`

// holdsProbe is rule, a holdsForItsSession text, read over one enrollment, $1.
func holdsProbe(rule string) string {
	return `select ` + rule + ` from enrollments e where e.id=$1`
}

// insertProbeEnrollment inserts a live enrollment of credential directly, named runtimeID.
func insertProbeEnrollment(t *testing.T, svc *Service, credential uuid.UUID, runtimeID string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := svc.Store.Pool.Exec(context.Background(), `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1, 'session', $2, 'ada@example.com', $3, $4, now() + interval '1 hour')`, id, runtimeID, "tp-"+runtimeID, credential); err != nil {
		t.Fatalf("insert enrollment %s: %v", runtimeID, err)
	}
	return id
}

// insertProbeGrants writes count granted requests under enrollment, each with one grant of kind:
// live (an hour left), session (no expiry: until its session ends), expired (a minute ago) or
// revoked (an hour left, revoked). The grants are written in one statement, as a batch, so their
// expiry follows their insert order across calls.
func insertProbeGrants(t *testing.T, svc *Service, enrollment uuid.UUID, count int, kind string) {
	t.Helper()
	if _, err := svc.Store.Pool.Exec(context.Background(), `with req as (
			insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds)
			select gen_random_uuid(), $1, 'holds-for-its-session', 'granted', 'v1', 3600 from generate_series(1, $2::int)
			returning id
		)
		insert into grants (id, request_id, enrollment_id, expires_at, revoked_at, revoked_by)
		select gen_random_uuid(), id, $1,
			case $3 when 'live' then now() + interval '1 hour' when 'expired' then now() - interval '1 minute'
				when 'revoked' then now() + interval '1 hour' end,
			case when $3 = 'revoked' then now() end,
			case when $3 = 'revoked' then 'broker' end
		from req`, enrollment, count, kind); err != nil {
		t.Fatalf("insert %d %s grants under %s: %v", count, kind, enrollment, err)
	}
}

// probeHolds runs probe over enrollment.
func probeHolds(t *testing.T, svc *Service, probe string, enrollment uuid.UUID) bool {
	t.Helper()
	var holds bool
	if err := svc.Store.Pool.QueryRow(context.Background(), probe, enrollment).Scan(&holds); err != nil {
		t.Fatalf("probe %s: %v\n%s", enrollment, err, probe)
	}
	return holds
}

// TestHoldsForItsSessionAnswersAsMainDoes is the oracle of holdsForItsSession's grant test
// (dispatch://INFRA-7767 R5): over an enrollment holding a live timed grant, one holding a grant
// that lasts until its session ends, one holding only expired grants, one holding only revoked
// grants, one holding only a pending request and one holding nothing, the probe answers what
// main's text answered, and what each shape should answer. A control without the expiry test must
// answer otherwise.
func TestHoldsForItsSessionAnswersAsMainDoes(t *testing.T) {
	t.Parallel()
	svc := newService(t)
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")
	shapes := []struct {
		name  string
		seed  func(uuid.UUID)
		holds bool
	}{
		{"a live timed grant", func(id uuid.UUID) {
			insertProbeGrants(t, svc, id, 2, "expired")
			insertProbeGrants(t, svc, id, 1, "live")
		}, true},
		{"a grant until its session ends", func(id uuid.UUID) {
			insertProbeGrants(t, svc, id, 2, "revoked")
			insertProbeGrants(t, svc, id, 1, "session")
		}, true},
		{"only expired grants", func(id uuid.UUID) { insertProbeGrants(t, svc, id, 3, "expired") }, false},
		{"only revoked grants", func(id uuid.UUID) { insertProbeGrants(t, svc, id, 3, "revoked") }, false},
		{"a pending request only", func(id uuid.UUID) { insertPendingRequest(t, svc, id) }, true},
		{"nothing", func(uuid.UUID) {}, false},
	}
	ids := make([]uuid.UUID, len(shapes))
	for i, s := range shapes {
		ids[i] = insertProbeEnrollment(t, svc, cred.ID, fmt.Sprintf("holds-%d", i))
		s.seed(ids[i])
	}

	probe := holdsProbe(holdsForItsSession)
	for i, s := range shapes {
		got, main := probeHolds(t, svc, probe, ids[i]), probeHolds(t, svc, holdsProbe(mainHoldsForItsSession), ids[i])
		if got != main || got != s.holds {
			t.Errorf("an enrollment holding %s: holdsForItsSession = %v, main's = %v, want %v", s.name, got, main, s.holds)
		}
	}

	expiry := " and coalesce(g.expires_at, 'infinity'::timestamptz) > now()"
	if n := strings.Count(holdsForItsSession, expiry); n != 1 {
		t.Fatalf("holdsForItsSession holds %q %d times, want once:\n%s", expiry, n, holdsForItsSession)
	}
	control := holdsProbe(strings.Replace(holdsForItsSession, expiry, "", 1))
	differs := false
	for i := range shapes {
		if probeHolds(t, svc, control, ids[i]) != probeHolds(t, svc, holdsProbe(mainHoldsForItsSession), ids[i]) {
			differs = true
		}
	}
	if !differs {
		t.Errorf("the control without the expiry test answers as main's text on every shape; the oracle must catch it")
	}
}

// probeGrantsReads is the rows each scan of grants in plan read, counted as loops * (rows + rows
// removed by filter + rows removed by index recheck), a Bitmap Index Scan against the relation of
// the Bitmap Heap Scan above it (requests' measureReusePlanReads counts them the same way).
func probeGrantsReads(t testing.TB, plan json.RawMessage) map[string]float64 {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	reads := map[string]float64{}
	for _, node := range nodes {
		relation := node.Relation
		if node.Type == "Bitmap Index Scan" {
			for at := node.Parent; relation == "" && at >= 0; at = nodes[at].Parent {
				relation = nodes[at].Relation
			}
		}
		if relation == "grants" {
			reads[node.String()] += node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
		}
	}
	return reads
}

// requireProbeReadsAtMost fails tb where some scan of grants in plan read more than limit rows, or
// where plan scans no grants at all.
func requireProbeReadsAtMost(tb testing.TB, subject string, plan json.RawMessage, reads map[string]float64, limit float64) {
	tb.Helper()
	if len(reads) == 0 {
		tb.Errorf("%s: plan scanned no grants:\n%s", subject, plan)
	}
	for node, rows := range reads {
		if rows > limit {
			tb.Errorf("%s: %s read %.0f rows of grants, want at most %.0f:\n%s", subject, node, rows, limit, plan)
		}
	}
}

// TestHoldsForItsSessionReadsNoExpiredGrant pins holdsForItsSession's plan (dispatch://INFRA-7767
// R5): over an enrollment holding 3,000 expired grants and one live one, written in that order so
// expiry follows insert order, beside other enrollments holding expired and live grants of their
// own, the probe's generic plan reads grants through an index condition, and its analyzed custom,
// generic and planner-default plans read at most the enrollment's one live grant; main's text
// reads the expired ones before it, and fails the same bound on every plan.
func TestHoldsForItsSessionReadsNoExpiredGrant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := newService(t)
	pool := svc.Store.Pool
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")
	const (
		others         = 20
		otherExpired   = 500
		otherLive      = 20
		callerExpired  = 3000
		callerLiveRows = 1
	)
	seedOthers := func(from, to int) {
		for i := from; i < to; i++ {
			other := insertProbeEnrollment(t, svc, cred.ID, fmt.Sprintf("plan-other-%d", i))
			insertProbeGrants(t, svc, other, otherExpired, "expired")
			insertProbeGrants(t, svc, other, otherExpired, "revoked")
			insertProbeGrants(t, svc, other, otherLive, "live")
		}
	}
	seedOthers(0, others/2)
	caller := insertProbeEnrollment(t, svc, cred.ID, "plan-caller")
	insertProbeGrants(t, svc, caller, callerExpired, "expired")
	insertProbeGrants(t, svc, caller, callerLiveRows, "live")
	seedOthers(others/2, others)
	if _, err := pool.Exec(ctx, `analyze grants, requests, enrollments`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if !probeHolds(t, svc, holdsProbe(holdsForItsSession), caller) {
		t.Fatalf("the caller holds a live grant, but holdsForItsSession answers false")
	}

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire connection for generic plans: %v", err)
	}
	defer conn.Release()
	seqScanOff := "set local enable_seqscan = off"
	params, literals := []string{"uuid"}, []string{"'" + caller.String() + "'"}

	generic := explaintest.GenericPlan(t, ctx, conn, "holds_generic", holdsProbe(holdsForItsSession), params, literals, seqScanOff)
	for _, node := range explaintest.Nodes(t, generic) {
		indexScan := node.Type == "Index Scan" || node.Type == "Index Only Scan" || node.Type == "Bitmap Index Scan"
		if node.Relation == "grants" && (node.Type == "Seq Scan" || indexScan && node.IndexCond == "") {
			t.Errorf("holdsForItsSession's generic plan reads grants with no index condition (%s):\n%s", node, explaintest.Outline(t, generic))
		}
	}

	type namedPlan struct {
		name string
		plan json.RawMessage
	}
	analyzedPlans := func(label, preparedName, probe string) []namedPlan {
		custom, _ := explaintest.AnalyzedPlan(t, ctx, pool, probe, caller)
		genericRun := explaintest.AnalyzedGenericPlan(t, ctx, conn, preparedName, probe, params, literals, seqScanOff)
		planner := explaintest.AnalyzedPlanUnder(t, ctx, pool, probe, nil, caller)
		return []namedPlan{
			{label + " (AnalyzedPlan, seqscan off)", custom},
			{label + " (AnalyzedGenericPlan, seqscan off)", genericRun},
			{label + " (AnalyzedPlanUnder, planner defaults)", planner},
		}
	}
	for _, p := range analyzedPlans("holdsForItsSession", "holds_new", holdsProbe(holdsForItsSession)) {
		reads := probeGrantsReads(t, p.plan)
		t.Logf("%s grants reads: %v", p.name, reads)
		requireProbeReadsAtMost(t, p.name, p.plan, reads, callerLiveRows)
	}
	for _, p := range analyzedPlans("main's holdsForItsSession", "holds_main", holdsProbe(mainHoldsForItsSession)) {
		reads := probeGrantsReads(t, p.plan)
		t.Logf("%s grants reads: %v", p.name, reads)
		explaintest.RequireControlFails(t, p.name, "main's text",
			"a probe that reads the enrollment's live grants from one that reads every expired grant before them", p.plan,
			func(tb testing.TB) { requireProbeReadsAtMost(tb, p.name, p.plan, reads, callerLiveRows) })
	}
}
