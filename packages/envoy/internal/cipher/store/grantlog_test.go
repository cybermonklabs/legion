package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The period the seeded rows below fall in, and the two moments outside it: an access review
// reads a closed period, so a row a second before it and a row an hour after it are both out.
var (
	grantLogSince  = time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	grantLogUntil  = grantLogSince.Add(time.Hour)
	grantLogBefore = grantLogSince.Add(-time.Second)
	grantLogAfter  = grantLogUntil.Add(time.Hour)
)

// grantLogSeed is what seedGrantLog wrote, so each assertion names the row it is about.
type grantLogSeed struct {
	enrollment, otherEnrollment string
	request, grant, credential  string
}

// seedGrantLogSources writes the live source rows from which the real audit writers freeze
// facts. Keeping them separate lets the reader tests exercise inline and legacy facts.
func seedGrantLogSources(t *testing.T, st *store.Store) grantLogSeed {
	t.Helper()
	seed := grantLogSeed{
		enrollment:      uuid.NewString(),
		otherEnrollment: uuid.NewString(),
		request:         uuid.NewString(),
		grant:           uuid.NewString(),
		credential:      uuid.NewString(),
	}
	exec := func(sql string, args ...any) { grantLogExec(t, st, sql, args...) }
	exec(`insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1,'ada@example.com','example-service','devbox',$2,'{}'::jsonb, now() + interval '30 days')`,
		seed.credential, uuid.NewString())
	exec(`insert into enrollments (id, kind, runtime_id, operator, session_id, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1,'pod','pod-uid-1','ada@example.com','sess-1','tp-1',$2, now() + interval '1 hour')`,
		seed.enrollment, seed.credential)
	exec(`insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1,'session','box-2','tp-2',$2, now() + interval '1 hour')`,
		seed.otherEnrollment, seed.credential)
	exec(`insert into requests (id, enrollment_id, reason, state, allowed_approver, rules_version, lifetime_seconds, decided_by, decision_detail)
		values ($1,$2,'ship the release','granted','ada@example.com','v1',3600,'ada@example.com','approved on the page')`,
		seed.request, seed.enrollment)
	exec(`insert into request_secrets (request_id, name, decision, source) values
		($1,'ZEBRA_KEY','approval','aws:zebra'), ($1,'ALPHA_KEY','automatic','aws:alpha')`, seed.request)
	exec(`insert into grants (id, request_id, enrollment_id, approver, expires_at)
		values ($1,$2,$3,'ada@example.com', now() + interval '1 hour')`, seed.grant, seed.request, seed.enrollment)
	return seed
}

func grantLogExec(t *testing.T, st *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := st.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// seedGrantLog dates legacy audit rows explicitly, then freezes their facts with the expansion's
// real producer. The audit rows are written oldest first, which is also id order, and two fall
// outside the period. No fixture reconstructs the live join's facts as JSON.
func seedGrantLog(t *testing.T, st *store.Store) grantLogSeed {
	t.Helper()
	seed := seedGrantLogSources(t, st)
	exec := func(sql string, args ...any) { grantLogExec(t, st, sql, args...) }

	audit := func(at time.Time, kind string, enrollment, request, grant any, actor, detail string) {
		t.Helper()
		exec(`insert into audit (at, kind, enrollment_id, request_id, grant_id, actor, detail) values ($1,$2,$3,$4,$5,$6,$7::jsonb)`,
			at, kind, enrollment, request, grant, actor, detail)
	}
	// One request.created row per request, as insertRequest writes it: the row before the period
	// is an enrollment's, so the period's own rows still read their service off the one creation
	// row their request has.
	audit(grantLogBefore, "enrollment.created", seed.enrollment, nil, nil, "launcher:"+seed.credential, `{"kind":"pod"}`)
	audit(grantLogSince, "request.created", seed.enrollment, seed.request, nil, "session:"+seed.enrollment,
		`{"state":"granted","secrets":["ZEBRA_KEY","ALPHA_KEY"],"person":"ada@example.com","service":"example-service"}`)
	audit(grantLogSince.Add(time.Minute), "request.granted", seed.enrollment, seed.request, seed.grant, "human:ada@example.com", `{"detail":""}`)
	audit(grantLogSince.Add(2*time.Minute), "grant.used", seed.enrollment, seed.request, seed.grant, "session:"+seed.enrollment, `{"secrets":["ALPHA_KEY"]}`)
	audit(grantLogSince.Add(3*time.Minute), "grant.moved", seed.otherEnrollment, nil, seed.grant, "broker",
		`{"from":"`+seed.enrollment+`","to":"`+seed.otherEnrollment+`"}`)
	audit(grantLogSince.Add(4*time.Minute), "launcher_credential.token_login", nil, nil, nil, "launcher:"+seed.credential, `{"host":"devbox"}`)
	audit(grantLogAfter, "grant.revoked", seed.enrollment, seed.request, seed.grant, "broker", `{}`)
	backfillGrantLog(t, st)
	return seed
}

func backfillGrantLog(t *testing.T, st *store.Store) {
	t.Helper()
	if pass, err := store.BackfillAuditFacts(context.Background(), st); err != nil || !pass.Complete() {
		t.Fatalf("freeze the legacy fixture's facts: %+v, %v", pass, err)
	}
}

// grantLogPage is the limit the reads below pass when they are not pinning paging itself: a page
// far larger than the handful of rows seedGrantLog writes, so one read answers the whole seeded
// period. ReadGrantLog requires a positive limit (store.ErrGrantLogLimit), so no read here can
// leave it out.
const grantLogPage = 100

// readGrantLog is ReadGrantLog over the seeded period under grantLogPage, failing t on an error.
// A query of its own period or its own limit keeps them.
func readGrantLog(t *testing.T, st *store.Store, q store.GrantLogQuery) []store.GrantLogEvent {
	t.Helper()
	if q.Since.IsZero() {
		q.Since, q.Until = grantLogSince, grantLogUntil
	}
	if q.Limit == 0 {
		q.Limit = grantLogPage
	}
	events, err := store.ReadGrantLog(context.Background(), st, q)
	if err != nil {
		t.Fatalf("ReadGrantLog: %v", err)
	}
	return events
}

// sameJSON reports whether two JSON documents say the same thing, whatever order Postgres's jsonb
// holds their keys in.
func sameJSON(t *testing.T, got json.RawMessage, want string) bool {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatalf("decode %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatalf("decode %s: %v", want, err)
	}
	return reflect.DeepEqual(a, b)
}

// TestGrantLogReadsEveryRowOfThePeriodWithItsOwnIdentity pins what the access review reads: every
// audit row of the period in id order, each naming the session it was written under, that
// session's person, the service the broker verified for the request, the secrets and their
// decisions, and the decision itself. A row that names no enrollment leaves the identity fields
// empty and still carries its own detail, and a grant.moved row names a grant and no request.
func TestGrantLogReadsEveryRowOfThePeriodWithItsOwnIdentity(t *testing.T) {
	st := storetest.Open(t)
	seed := seedGrantLog(t, st)

	events := readGrantLog(t, st, store.GrantLogQuery{})
	kinds := make([]string, len(events))
	for i, ev := range events {
		kinds[i] = ev.Kind
	}
	want := []string{"request.created", "request.granted", "grant.used", "grant.moved", "launcher_credential.token_login"}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("the period reads as %v, want %v: rows outside [Since, Until) must not be answered, and ids must come in order", kinds, want)
	}
	for i := 1; i < len(events); i++ {
		if events[i].ID <= events[i-1].ID {
			t.Fatalf("row %d has id %d, not past the previous row's %d", i, events[i].ID, events[i-1].ID)
		}
		if events[i].At.Before(grantLogSince) || !events[i].At.Before(grantLogUntil) {
			t.Fatalf("row %d is at %s, outside [%s, %s)", i, events[i].At, grantLogSince, grantLogUntil)
		}
	}

	created := events[0]
	if created.EnrollmentID != seed.enrollment || created.RequestID != seed.request || created.GrantID != "" {
		t.Fatalf("request.created names enrollment %q, request %q, grant %q; want %q, %q and none",
			created.EnrollmentID, created.RequestID, created.GrantID, seed.enrollment, seed.request)
	}
	if created.Person != "ada@example.com" {
		t.Fatalf("request.created names person %q, want the enrollment's operator", created.Person)
	}
	if created.Service != "example-service" {
		t.Fatalf("request.created names service %q, want the service its own request.created detail records as verified", created.Service)
	}
	if created.ClaimedService != "example-service" {
		t.Fatalf("request.created names claimed_service %q, want the launcher credential's own claim", created.ClaimedService)
	}
	if (created.Session != store.GrantLogSession{Kind: "pod", SessionID: "sess-1", RuntimeID: "pod-uid-1"}) {
		t.Fatalf("request.created names session %+v, want the enrollment's kind, session id and runtime id", created.Session)
	}
	wantSecrets := []store.GrantLogSecret{{Name: "ALPHA_KEY", Decision: "automatic"}, {Name: "ZEBRA_KEY", Decision: "approval"}}
	if !reflect.DeepEqual(created.Secrets, wantSecrets) {
		t.Fatalf("request.created names secrets %+v, want %+v in name order", created.Secrets, wantSecrets)
	}
	if created.State != "granted" || created.Approver != "ada@example.com" || created.DecidedBy != "ada@example.com" {
		t.Fatalf("request.created reads state %q, approver %q, decided_by %q; want granted, ada@example.com and ada@example.com",
			created.State, created.Approver, created.DecidedBy)
	}
	if created.LifetimeSeconds != 3600 || created.Reason != "ship the release" || created.Detail != "approved on the page" {
		t.Fatalf("request.created reads lifetime %d, reason %q, detail %q; want 3600, the request's reason and its decision_detail",
			created.LifetimeSeconds, created.Reason, created.Detail)
	}
	if !sameJSON(t, created.Raw, `{"state":"granted","secrets":["ZEBRA_KEY","ALPHA_KEY"],"person":"ada@example.com","service":"example-service"}`) {
		t.Fatalf("request.created carries raw %s, want its own audit detail", created.Raw)
	}

	moved := events[3]
	if moved.GrantID != seed.grant || moved.RequestID != "" {
		t.Fatalf("grant.moved names grant %q and request %q, want %q and no request", moved.GrantID, moved.RequestID, seed.grant)
	}
	if moved.State != "" || len(moved.Secrets) != 0 || moved.Approver != "" {
		t.Fatalf("grant.moved reads state %q, secrets %+v, approver %q; a row that names no request has none of them",
			moved.State, moved.Secrets, moved.Approver)
	}
	if (moved.Session != store.GrantLogSession{Kind: "session", RuntimeID: "box-2"}) || moved.Person != "" {
		t.Fatalf("grant.moved names session %+v and person %q, want the successor enrollment's own identity and no operator", moved.Session, moved.Person)
	}

	login := events[4]
	if login.EnrollmentID != "" || login.Person != "" || login.Service != "" || login.ClaimedService != "" || (login.Session != store.GrantLogSession{}) {
		t.Fatalf("a launcher_credential row reads enrollment %q, person %q, service %q/%q and session %+v; a row with no enrollment has none of them",
			login.EnrollmentID, login.Person, login.Service, login.ClaimedService, login.Session)
	}
	if !sameJSON(t, login.Raw, `{"host":"devbox"}`) {
		t.Fatalf("a launcher_credential row carries raw %s, want its own detail, so a kind the route does not know is still readable", login.Raw)
	}
	if login.Actor != "launcher:"+seed.credential {
		t.Fatalf("a launcher_credential row names actor %q, want the credential that logged in", login.Actor)
	}
}

// TestGrantLogPagingAnswersEveryRowOnceAndNoneTwice pins the cursor the route pages a closed
// period with: each page resumes after the last row's id, every row of the period comes back
// exactly once, and a short page is the end.
func TestGrantLogPagingAnswersEveryRowOnceAndNoneTwice(t *testing.T) {
	st := storetest.Open(t)
	seedGrantLog(t, st)

	whole := readGrantLog(t, st, store.GrantLogQuery{})
	var paged []store.GrantLogEvent
	var after int64
	for pages := 0; ; pages++ {
		if pages > len(whole)+1 {
			t.Fatalf("paging did not end after %d pages for %d rows", pages, len(whole))
		}
		page := readGrantLog(t, st, store.GrantLogQuery{After: after, Limit: 2})
		paged = append(paged, page...)
		if len(page) < 2 {
			break
		}
		after = page[len(page)-1].ID
	}
	if len(paged) != len(whole) {
		t.Fatalf("paging read %d rows, want the period's %d", len(paged), len(whole))
	}
	seen := map[int64]int{}
	for i, ev := range paged {
		if ev.ID != whole[i].ID || ev.Kind != whole[i].Kind {
			t.Fatalf("paged row %d is %d/%s, want %d/%s", i, ev.ID, ev.Kind, whole[i].ID, whole[i].Kind)
		}
		seen[ev.ID]++
	}
	for id, times := range seen {
		if times != 1 {
			t.Fatalf("row %d came back %d times", id, times)
		}
	}
}

// TestGrantLogReadsNothingOutsideItsPeriod pins the half-open period itself: a row written at
// Until belongs to the next period, and one written before Since to the last.
func TestGrantLogReadsNothingOutsideItsPeriod(t *testing.T) {
	st := storetest.Open(t)
	seedGrantLog(t, st)

	for _, tc := range []struct {
		name         string
		since, until time.Time
		want         int
	}{
		{"the whole seeded period", grantLogSince, grantLogUntil, 5},
		{"the moment before it", grantLogBefore, grantLogSince, 1},
		{"its first minute", grantLogSince, grantLogSince.Add(time.Minute), 1},
		{"after everything", grantLogAfter.Add(time.Hour), grantLogAfter.Add(2 * time.Hour), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := readGrantLog(t, st, store.GrantLogQuery{Since: tc.since, Until: tc.until})
			if len(events) != tc.want {
				kinds := make([]string, len(events))
				for i, ev := range events {
					kinds[i] = ev.Kind
				}
				t.Fatalf("[%s, %s) reads %d rows %v, want %d", tc.since, tc.until, len(events), kinds, tc.want)
			}
		})
	}
}

// TestGrantLogRefusesAPageOfNoSize pins that the page's size is the caller's to state: a limit of
// zero or less is refused, and the read answers no rows at all rather than a whole period's.
func TestGrantLogRefusesAPageOfNoSize(t *testing.T) {
	st := storetest.Open(t)
	seedGrantLog(t, st)

	for _, limit := range []int{0, -1} {
		events, err := store.ReadGrantLog(context.Background(), st, store.GrantLogQuery{
			Since: grantLogSince, Until: grantLogUntil, Limit: limit,
		})
		if !errors.Is(err, store.ErrGrantLogLimit) || events != nil {
			t.Errorf("ReadGrantLog(limit %d) = %d events, %v; want no events and ErrGrantLogLimit", limit, len(events), err)
		}
	}
}

// TestGrantLogAnswersThePeriodWhateverPageTheCallerNames pins that the page's size bounds the
// answer and nothing else: a limit far past anything the route sends — and far past the page
// the store allocates for — still reads the period's rows, all of them and in the same order as
// the ordinary page above. The store sizes its own allocation; the limit stays the SQL's.
func TestGrantLogAnswersThePeriodWhateverPageTheCallerNames(t *testing.T) {
	st := storetest.Open(t)
	seedGrantLog(t, st)

	whole := readGrantLog(t, st, store.GrantLogQuery{})
	for _, limit := range []int{grantLogPage, 10_000_000, math.MaxInt32} {
		events := readGrantLog(t, st, store.GrantLogQuery{Limit: limit})
		if len(events) != len(whole) {
			t.Fatalf("a limit of %d reads %d rows, want the period's %d", limit, len(events), len(whole))
		}
		for i, ev := range events {
			if ev.ID != whole[i].ID || ev.Kind != whole[i].Kind {
				t.Fatalf("a limit of %d reads row %d as %d/%s, want %d/%s",
					limit, i, ev.ID, ev.Kind, whole[i].ID, whole[i].Kind)
			}
		}
	}
}

// legacyHighIDs are the audit ids TestLegacyPagingKeepsExactOrderAboveTwoToThe53 writes: the
// carry from the low 32 bits into the high ones at 2^32, the last id float8 holds exactly,
// 2^53 - 1, with the two past it, and the three largest bigints. Each group is written largest
// first, so it stands first on the index's one leaf page, and of two ids a GiST distance scan
// ties, that scan queues and answers the one it met first.
var legacyHighIDs = []int64{
	4294967297, 4294967296, 4294967295,
	9007199254740993, 9007199254740992, 9007199254740991,
	math.MaxInt64, math.MaxInt64 - 1, math.MaxInt64 - 2,
}

// legacyHighCursors are the cursors that test pages from: the period's start, the largest id
// below 2^32, the last id float8 holds exactly and the largest bigint but two.
var legacyHighCursors = []int64{0, 4294967295, 9007199254740991, math.MaxInt64 - 2}

// statementTrace is a pgx.QueryTracer that keeps each statement a store's connections start,
// with its arguments, so a test explains the statement ReadGrantLog sent, with the values it sent,
// rather than a copy of its SQL.
type statementTrace struct {
	mu   sync.Mutex
	sent []pgx.TraceQueryStartData
}

func (s *statementTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, data)
	return ctx
}

func (*statementTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take answers the statements started since the last take, and forgets them.
func (s *statementTrace) take() []pgx.TraceQueryStartData {
	s.mu.Lock()
	defer s.mu.Unlock()
	sent := s.sent
	s.sent = nil
	return sent
}

// explainLegacyPage is the plan of sql with args on pool, where the page it explains runs.
func explainLegacyPage(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) json.RawMessage {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(context.Background(), "explain (format json) "+sql, args...).Scan(&raw); err != nil {
		t.Fatalf("explain the page: %v", err)
	}
	return explaintest.OnePlan(t, raw)
}

// legacyGiSTScan is the one scan of audit in plan, which must be a GiST distance scan of
// audit_legacy_id_gist: the scan whose order chooses a page's rows. A plan that reads audit any
// other way fails t, since the test would then hold the page to an order no GiST scan made.
func legacyGiSTScan(t *testing.T, subject string, plan json.RawMessage) explaintest.Node {
	t.Helper()
	var scans []explaintest.Node
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation == "audit" {
			scans = append(scans, node)
		}
	}
	if len(scans) != 1 || (scans[0].Type != "Index Scan" && scans[0].Type != "Index Only Scan") ||
		scans[0].Index != "audit_legacy_id_gist" || scans[0].OrderBy == "" {
		t.Fatalf("%s reads audit by %v, want one scan of audit_legacy_id_gist in its distance order:\n%s",
			subject, scans, explaintest.Outline(t, plan))
	}
	return scans[0]
}

// pageLegacyHighIDs pages from the cursor from with page, which reads the page after a cursor,
// moving the cursor to each page's last id, until a page comes back empty, and answers every id
// the pages read in the order they read them.
func pageLegacyHighIDs(t *testing.T, from int64, page func(after int64) []int64) []int64 {
	t.Helper()
	var read []int64
	after := from
	for pages := 0; ; pages++ {
		if pages > len(legacyHighIDs) {
			t.Fatalf("paging from after=%d did not end after %d pages", from, pages)
		}
		ids := page(after)
		read = append(read, ids...)
		if len(ids) == 0 {
			return read
		}
		after = ids[len(ids)-1]
	}
}

// requireLegacyPages fails tb, through Errorf alone, unless read holds every legacy high id past
// the cursor from once, in ascending order.
func requireLegacyPages(tb testing.TB, subject string, from int64, read []int64) {
	tb.Helper()
	var want []int64
	for _, id := range legacyHighIDs {
		if id > from {
			want = append(want, id)
		}
	}
	slices.Sort(want)
	if !slices.Equal(read, want) {
		tb.Errorf("%s from after=%d paged %v, want each id past the cursor once, in ascending order: %v", subject, from, read, want)
	}
}

// TestLegacyPagingKeepsExactOrderAboveTwoToThe53 pages the legacy grant log one row at a time
// through ReadGrantLog from each of legacyHighCursors, over ids at 2^32, around 2^53 and at the
// top of bigint, and requires every id past the cursor once, in ascending order.
//
// btree_gist's float8 distance can lose that order only inside a GiST distance scan: a
// sequential scan and a sort compare the exact bigint <->. So the test's store sorts nothing it
// can read another way (enable_sort off) and plans each statement for its own values
// (plan_cache_mode force_custom_plan), and each page's statement, explained with the values
// ReadGrantLog sent, must read audit by a scan of audit_legacy_id_gist alone. The control is
// that statement with the plain `id <-> after` order, run on the same rows by the same scan: it
// must skip or misorder a row, or the rows here could not tell the two orders apart.
func TestLegacyPagingKeepsExactOrderAboveTwoToThe53(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	trace := &statementTrace{}
	st, err := store.Open(ctx, storetest.URL(t, "enable_sort=off", "plan_cache_mode=force_custom_plan"),
		func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	if err != nil {
		t.Fatalf("open a store: %v", err)
	}
	t.Cleanup(st.Close)
	work, err := st.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range legacyHighIDs {
		grantLogExec(t, st, `insert into audit (id, at, kind, actor, detail, facts) values ($1, $2, $3, 'broker', '{"host":"devbox"}', '{}')`,
			id, grantLogSince, string(audit.KindCredentialTokenLogin))
	}

	var pageSQL string
	for _, from := range legacyHighCursors {
		read := pageLegacyHighIDs(t, from, func(after int64) []int64 {
			trace.take()
			events := readGrantLog(t, st, store.GrantLogQuery{After: after, Limit: 1})
			sent := trace.take()
			if len(sent) != 1 {
				t.Fatalf("ReadGrantLog after %d sent %d statements, want its one page", after, len(sent))
			}
			pageSQL = sent[0].SQL
			plan := explainLegacyPage(t, work, pageSQL, sent[0].Args...)
			scan := legacyGiSTScan(t, fmt.Sprintf("ReadGrantLog's page after %d", after), plan)
			if after == 0 {
				t.Logf("ReadGrantLog's page after 0 reads:\n%s\nIndex Cond: %s\nOrder By: %s", explaintest.Outline(t, plan), scan.IndexCond, scan.OrderBy)
			}
			ids := make([]int64, len(events))
			for i, ev := range events {
				ids[i] = ev.ID
			}
			return ids
		})
		requireLegacyPages(t, "ReadGrantLog", from, read)
	}

	t.Run("control: the plain id <-> after order skips or misorders a row", func(t *testing.T) {
		control := explaintest.Spliced(t, pageSQL, explaintest.Part{
			Name: "the plain id <-> after order", Opens: "order by (id >> 32)", Closes: "\n\t\tlimit $4",
			Text: "order by id <-> $3::bigint",
		})
		read := map[int64][]int64{}
		var plan json.RawMessage
		for _, from := range legacyHighCursors {
			read[from] = pageLegacyHighIDs(t, from, func(after int64) []int64 {
				args := []any{grantLogSince, grantLogUntil, after, 1}
				plan = explainLegacyPage(t, work, control, args...)
				scan := legacyGiSTScan(t, fmt.Sprintf("the control's page after %d", after), plan)
				if after == 0 {
					t.Logf("the control's page after 0 reads:\n%s\nIndex Cond: %s\nOrder By: %s", explaintest.Outline(t, plan), scan.IndexCond, scan.OrderBy)
				}
				rows, err := work.Query(ctx, control, args...)
				if err != nil {
					t.Fatalf("the control's page after %d: %v", after, err)
				}
				ids, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (int64, error) {
					values, err := row.Values()
					if err != nil {
						return 0, err
					}
					return values[0].(int64), nil
				})
				if err != nil {
					t.Fatalf("the control's page after %d: %v", after, err)
				}
				return ids
			})
		}
		explaintest.RequireControlFails(t, "the plain id <-> after order's pages", "the control",
			"an order that keeps ids above 2^53 apart from one that ties them", plan,
			func(tb testing.TB) {
				for _, from := range legacyHighCursors {
					requireLegacyPages(tb, "the plain id <-> after order", from, read[from])
				}
			})
	})
}

// appendInlineGrantLog uses the real writer, with only audit.at's default moved into the
// fixture's closed period as closeGrantLogPeriod in the API tests does.
func appendInlineGrantLog(t *testing.T, st *store.Store, event audit.Event) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, fmt.Sprintf(`alter table audit alter column at set default '%s'::timestamptz`, grantLogSince.Add(5*time.Minute).Format(time.RFC3339))); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendAudit(ctx, tx, nil, event); err != nil {
		t.Fatalf("append inline facts: %v", err)
	}
	var id int64
	if err := tx.QueryRow(ctx, `select max(id) from audit`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return id
}

func changeGrantLogSources(t *testing.T, st *store.Store, seed grantLogSeed) {
	t.Helper()
	grantLogExec(t, st, `update requests set state='denied', reason='changed reason',
		allowed_approver='other@example.com', decided_by='other@example.com',
		decision_detail='changed detail', lifetime_seconds=42 where id=$1`, seed.request)
	grantLogExec(t, st, `update enrollments set operator='other@example.com', session_id='changed-session',
		runtime_id='changed-runtime' where id=$1`, seed.enrollment)
	grantLogExec(t, st, `update request_secrets set name='CHANGED_' || name, decision='deny' where request_id=$1`, seed.request)
	grantLogExec(t, st, `update launcher_credentials set service='changed-service' where id=$1`, seed.credential)
}

func grantLogBytes(t *testing.T, events []store.GrantLogEvent) []byte {
	t.Helper()
	raw, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func grantLogEventFacts(t *testing.T, event store.GrantLogEvent) audit.Facts {
	t.Helper()
	var facts audit.Facts
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &facts); err != nil {
		t.Fatal(err)
	}
	return facts
}

func requireMissingGrantLogFacts(t *testing.T, st *store.Store, after, id int64, generation string) {
	t.Helper()
	events, err := store.ReadGrantLog(context.Background(), st, store.GrantLogQuery{
		Since: grantLogSince, Until: grantLogUntil, After: after, Limit: grantLogPage,
	})
	if !errors.Is(err, store.ErrAuditFactsMissing) || events != nil {
		t.Fatalf("missing facts: got %d events, %v; want nil events and ErrAuditFactsMissing", len(events), err)
	}
	// The id is a whole number of its own, not digits of the generation's UUID, and "private" is
	// the actor and detail TestMissingFactsNeverUseALiveJoin wrote the row with.
	msg := err.Error()
	numbers := strings.FieldsFunc(strings.Replace(msg, generation, "", 1), func(r rune) bool { return r < '0' || r > '9' })
	if !strings.Contains(msg, generation) || !slices.Contains(numbers, fmt.Sprint(id)) || strings.Contains(msg, "private") {
		t.Fatalf("missing-facts error = %q, want it to name generation %s and id %d and no private actor or detail", err, generation, id)
	}
}

// The pre-change live join ignores both forms of stored facts and never refuses a missing row.
// In particular it would fill the JSON-null row from live sources, omit the legacy freeze time,
// change the answers after changeGrantLogSources, and return events for the final missing row.
func TestMissingFactsNeverUseALiveJoin(t *testing.T) {
	st := storetest.Open(t)
	seed := seedGrantLog(t, st)
	legacy := readGrantLog(t, st, store.GrantLogQuery{})[0]
	inlineID := appendInlineGrantLog(t, st, audit.TokenLogin{
		Actor: "launcher:" + seed.credential, CredentialID: seed.credential,
		Expires: grantLogUntil, TokenExpires: grantLogUntil,
	})
	// JSON null is intentionally not a shape a real writer produces. It is present facts,
	// unlike SQL NULL, even though decoding it into audit.Facts leaves its fields empty.
	var nullID int64
	if err := st.Pool.QueryRow(context.Background(), `insert into audit
		(at, kind, actor, enrollment_id, request_id, detail, facts)
		values ($1,'request.granted','broker',$2,$3,'{}'::jsonb,'null'::jsonb) returning id`,
		grantLogSince.Add(6*time.Minute), seed.enrollment, seed.request).Scan(&nullID); err != nil {
		t.Fatal(err)
	}
	// The side table is append-only, so conflicting winners are inserted as the test's owner.
	// Their populated facts come from the real backfill producer, not a copied live join.
	grantLogExec(t, st, `insert into audit_facts_backfill (source_generation, audit_id, at, facts, frozen_at)
		select a.source_generation, a.id, a.at, b.facts, b.frozen_at
		from audit a cross join audit_facts_backfill b
		where a.id = any($1::bigint[]) and b.audit_id=$2`, []int64{inlineID, nullID}, legacy.ID)

	before := readGrantLog(t, st, store.GrantLogQuery{})
	seen := map[int64]bool{}
	for _, ev := range before {
		seen[ev.ID] = true
		if ev.SourceGeneration != legacy.SourceGeneration || ev.SourceGeneration == "" {
			t.Fatalf("row %d generation = %q, want the row's generation %q", ev.ID, ev.SourceGeneration, legacy.SourceGeneration)
		}
		if ev.ID == inlineID || ev.ID == nullID {
			if facts := grantLogEventFacts(t, ev); !reflect.DeepEqual(facts, audit.Facts{}) || !ev.FactsFrozenAt.IsZero() {
				t.Fatalf("inline row %d = facts %+v, frozen at %s; want empty inline facts with no backfill time", ev.ID, facts, ev.FactsFrozenAt)
			}
		}
	}
	if !seen[inlineID] || !seen[nullID] {
		t.Fatalf("the page omitted inline rows %d or %d", inlineID, nullID)
	}
	var frozenAt time.Time
	var frozen []byte
	if err := st.Pool.QueryRow(context.Background(), `select facts, frozen_at from audit_facts_backfill
		where source_generation=$1 and audit_id=$2 and at=$3`, legacy.SourceGeneration, legacy.ID, legacy.At).
		Scan(&frozen, &frozenAt); err != nil {
		t.Fatal(err)
	}
	var want audit.Facts
	if err := json.Unmarshal(frozen, &want); err != nil {
		t.Fatal(err)
	}
	if got := grantLogEventFacts(t, legacy); !reflect.DeepEqual(got, want) || !legacy.FactsFrozenAt.Equal(frozenAt) ||
		want.Person != "ada@example.com" || want.State != "granted" {
		t.Fatalf("legacy row = %+v at %s; want producer's facts %+v at %s", got, legacy.FactsFrozenAt, want, frozenAt)
	}
	changeGrantLogSources(t, st, seed)
	if after := readGrantLog(t, st, store.GrantLogQuery{}); !reflect.DeepEqual(before, after) {
		t.Fatal("changing requests, enrollments, request_secrets and launcher_credentials changed frozen answers")
	}

	var missingID int64
	var generation string
	if err := st.Pool.QueryRow(context.Background(), `insert into audit
		(at, kind, actor, enrollment_id, request_id, detail)
		values ($1,'request.granted','private actor',$2,$3,'{"private":"detail"}'::jsonb)
		returning id, source_generation::text`, grantLogSince.Add(7*time.Minute), seed.enrollment, seed.request).
		Scan(&missingID, &generation); err != nil {
		t.Fatal(err)
	}
	// The missing row is first on one page and follows valid rows on the other: neither read
	// may return even the valid prefix.
	requireMissingGrantLogFacts(t, st, missingID-1, missingID, generation)
	requireMissingGrantLogFacts(t, st, 0, missingID, generation)
}

// The old reader ignores the side table's identity altogether: it would never report either
// foreign winner missing, and it would omit the valid winner's facts_frozen_at.
func TestTheFrozenReaderJoinsBackfillByGenerationAndID(t *testing.T) {
	for _, mismatch := range []string{"none", "generation", "at"} {
		t.Run(mismatch, func(t *testing.T) {
			st := storetest.Open(t)
			seed := seedGrantLog(t, st)
			source := readGrantLog(t, st, store.GrantLogQuery{})[0]
			if mismatch == "none" {
				if source.Person != "ada@example.com" || source.SourceGeneration == "" || source.FactsFrozenAt.IsZero() {
					t.Fatalf("matching (generation, at, id) did not supply frozen facts: %+v", source)
				}
				return
			}
			var id int64
			var generation string
			at := grantLogSince.Add(8 * time.Minute)
			if err := st.Pool.QueryRow(context.Background(), `insert into audit
				(at, kind, actor, enrollment_id, request_id, detail)
				values ($1,'request.granted','broker',$2,$3,'{}'::jsonb)
				returning id, source_generation::text`, at, seed.enrollment, seed.request).Scan(&id, &generation); err != nil {
				t.Fatal(err)
			}
			foreignGeneration, foreignAt := generation, at
			if mismatch == "generation" {
				foreignGeneration = uuid.NewString()
				grantLogExec(t, st, `insert into audit_generations (id, predecessor, state, sealed_at)
					values ($1,$2,'sealed',now())`, foreignGeneration, generation)
			} else {
				foreignAt = at.Add(time.Microsecond)
			}
			// UPDATE and DELETE are refused by the append-only trigger. Insert a foreign row
			// as the test's owner, taking its facts from a real producer's existing winner.
			grantLogExec(t, st, `insert into audit_facts_backfill (source_generation, audit_id, at, facts, frozen_at)
				select $1,$2,$3,b.facts,b.frozen_at from audit_facts_backfill b
				where b.source_generation=$4 and b.audit_id=$5`,
				foreignGeneration, id, foreignAt, source.SourceGeneration, source.ID)
			requireMissingGrantLogFacts(t, st, 0, id, generation)
		})
	}
}

// The old SQL would re-read each changed live value below on the second read. Both inline and
// backfill facts must instead produce identical JSON bytes, including their freeze provenance.
func TestAPeriodReadTwiceGivesTheSameBytes(t *testing.T) {
	st := storetest.Open(t)
	seed := seedGrantLog(t, st)
	inlineID := appendInlineGrantLog(t, st, audit.RequestCreated{
		EnrollmentID: seed.enrollment, RequestID: seed.request, Actor: "session:" + seed.enrollment,
		Detail: audit.RequestCreatedDetail{Person: "ada@example.com", Service: "example-service",
			Secrets: []string{"ALPHA_KEY", "ZEBRA_KEY"}, State: "granted"},
	})
	first := readGrantLog(t, st, store.GrantLogQuery{})
	var inline, backfill bool
	for _, ev := range first {
		if ev.ID == inlineID {
			inline = ev.FactsFrozenAt.IsZero() && ev.Person == "ada@example.com" && ev.Service == "example-service"
		} else if !ev.FactsFrozenAt.IsZero() && ev.RequestID == seed.request {
			backfill = true
		}
	}
	if !inline || !backfill {
		t.Fatal("the period does not exercise both populated inline and populated backfill facts")
	}
	before := grantLogBytes(t, first)
	changeGrantLogSources(t, st, seed)
	after := grantLogBytes(t, readGrantLog(t, st, store.GrantLogQuery{}))
	if string(before) != string(after) {
		t.Fatal("the same period marshaled to different bytes after live source changes")
	}
}

// publicEventRow is one audit row TestPublicEventCodecKeepsLegacyValues writes directly: its kind,
// detail and facts as JSON text (facts nil for SQL NULL), the facts a backfill row freezes for
// it (nil for none), whether it names the seeded enrollment, request and grant, and the codec's
// error code where the grant log refuses the row.
type publicEventRow struct {
	name, kind, detail string
	facts, backfill    *string
	ids                bool
	fails              string
}

// publicBackfillFrozenAt is when the backfill row a publicEventRow names was frozen.
var publicBackfillFrozenAt = time.Date(2026, 1, 2, 5, 6, 7, int(120*time.Millisecond), time.FixedZone("UTC+2", 2*3600))

// publicEventRows are the facts cases and command branches of the public codec's recipe, each a
// row of its own, and the facts the grant log refuses.
func publicEventRows() []publicEventRow {
	token := "xo" + "xb-fixture!"
	list := func(args ...any) string {
		raw, err := json.Marshal(args)
		if err != nil {
			panic(err)
		}
		return string(raw)
	}
	args := []any{"git", nil, strings.Repeat("a", 300), strings.Repeat("b", 255) + "雪tail", strings.Repeat("c", 249) + "AK" + "IA"}
	for i := len(args); i < 40; i++ {
		args = append(args, fmt.Sprintf("arg-%d", i))
	}
	afterTheLast := make([]any, 0, 34)
	for range 33 {
		afterTheLast = append(afterTheLast, strings.Repeat("d", 300)+token)
	}
	afterTheLast = append(afterTheLast, 5)
	const empty = `{"person":"p"}`
	rows := []publicEventRow{
		{name: "every member", kind: "request.created", ids: true,
			detail: `{"state":"granted","secrets":["ZEBRA_KEY"],"person":"ada@example.com","service":"example-service","note":"` + token + `"}`,
			facts: new(`{"session":{"kind":"pod","session_id":"sess-1","runtime_id":"pod-uid-1"},"person":"ada@example.com",` +
				`"service":"example-service","claimed_service":"claimed-service",` +
				`"secrets":[{"name":"ZEBRA_KEY","decision":"approval"},{"name":"ALPHA_KEY","decision":"automatic"}],` +
				`"state":"granted","approver":"ada@example.com","decided_by":"ada@example.com","lifetime_seconds":3600,` +
				`"reason":"ship <it> & ` + token + `","detail":"approved ` + token + `"}`)},
		{name: "unknown keys", facts: new(`{"x":{"y":[1,{"z":null}]},"session":{"kind":"session","extra":[1],"runtime_id":"box"},` +
			`"secrets":[{"name":"A","decision":"automatic","why":{"a":1}}],"zz":true}`)},
		{name: "an empty session", facts: new(`{"session":{}}`)},
		{name: "an unknown-only session", facts: new(`{"session":{"unknown":"x"}}`)},
		{name: "a null session", facts: new(`{"session":null}`)},
		{name: "a session of empty and null members", facts: new(`{"session":{"kind":"","runtime_id":null}}`)},
		{name: "null secrets and secret members", facts: new(`{"secrets":[null,{"name":"A"},{"decision":null,"name":null}]}`)},
		{name: "missing secrets", facts: new(empty)},
		{name: "null secrets", facts: new(`{"secrets":null}`)},
		{name: "empty secrets", facts: new(`{"secrets":[]}`)},
		{name: "a zero integer", facts: new(`{"lifetime_seconds":0}`)},
		{name: "a negative zero integer", facts: new(`{"lifetime_seconds":-0}`)},
		{name: "a null integer", facts: new(`{"lifetime_seconds":null}`)},
		{name: "the largest int", facts: new(`{"lifetime_seconds":9223372036854775807}`)},
		{name: "a negative integer", facts: new(`{"lifetime_seconds":-5}`)},
		{name: "an integer in an exponent", facts: new(`{"lifetime_seconds":1e2}`)},
		{name: "empty and null strings", facts: new(`{"person":"","state":null,"reason":"","detail":null}`)},
		{name: "JSON null facts", facts: new(`null`)},
		{name: "empty facts", facts: new(`{}`)},
		{name: "aliases", facts: new(`{"PERSON":"p","Lifetime_Seconds":7,"ſervice":"s","SESSION":{"\u212aind":"k","Session_ID":"i"},` +
			`"lifetime-seconds":9,"Secrets":[{"NAME":"n","Decision":"d"}],"person ":"q","claimedservice":"c"}`)},
		{name: "a null session keeps the earlier object", facts: new(`{"Session":{"kind":"pod","session_id":"s"},"session":null}`)},
		{name: "duplicate aliases", facts: new(`{"Person":"a","person":null,"Session":{"kind":"pod"},"session":{"runtime_id":"r"},` +
			`"SECRETS":[{"name":"a","decision":"b"},{"name":"c","decision":"d"}],"Secrets":[{"name":"e"}],"secrets":[{"name":"f"},null]}`)},
		{name: "a later empty alias", facts: new(`{"Service":"s","service":"","DECIDED_BY":"x","decided_by":"y"}`)},
		{name: "an empty secrets array between aliases", facts: new(`{"SECRETS":[{"name":"a","decision":"b"}],"Secrets":[],"secrets":[{"name":"c"}]}`)},
		{name: "a shorter secrets array between aliases", facts: new(`{"SECRETS":[{"name":"a","decision":"b"},{"name":"c","decision":"d"},` +
			`{"name":"x","decision":"y"}],"Secrets":[{"name":"e"}],"secrets":[{"name":"f"},{"name":"g"},{},{}]}`)},
		{name: "a later null integer alias", facts: new(`{"Lifetime_Seconds":5,"lifetime_seconds":null}`)},
		{name: "backfilled facts", backfill: new(`{"PERSON":"backfilled","secrets":[null],"session":{"kind":"pod"},"lifetime_seconds":60}`)},
		{name: "a recorded command", kind: "grant.used", facts: new(empty),
			detail: `{"command":` + list(args...) + `,"names":["A"],"reason":"` + token + `","airlock":true}`},
		{name: "a command with a number after argument 32", kind: "grant.used", facts: new(empty),
			detail: `{"command":` + list(afterTheLast...) + `}`},
		{name: "a nested command", kind: "grant.used", facts: new(empty), detail: `{"command":[["a"],"` + token + `"]}`},
		{name: "a null command", kind: "grant.used", facts: new(empty), detail: `{"command":null}`},
		{name: "a string command", kind: "grant.used", facts: new(empty), detail: `{"command":"x ` + token + `"}`},
		{name: "an empty command", kind: "grant.used", facts: new(empty), detail: `{"command":[]}`},
		{name: "judged calls", kind: "request.judged", facts: new(empty),
			detail: `{"calls":[{"key":"k","reason":"` + token + `"},null],"model":"m","reason":"` + token + `"}`},
		{name: "numbers and an unknown kind", kind: "legacy.kind", facts: new(empty),
			detail: `{"n":[1.0,-0,1e2,123456789012345678901234567890.5],"deep":{"s":"` + token + `"}}`},
		{name: "a JSON null detail", kind: "legacy.kind", facts: new(empty), detail: `null`},
		{name: "a string detail", kind: "legacy.kind", facts: new(empty), detail: `"note ` + token + `"`},
		{name: "missing facts", fails: "facts_missing"},
	}
	for _, facts := range []string{
		`{"person":5}`, `{"Person":5,"person":"a"}`, `{"lifetime_seconds":1.5}`, `{"lifetime_seconds":1.0}`,
		`{"lifetime_seconds":9223372036854775808}`, `{"lifetime_seconds":"5"}`, `{"session":"x"}`, `{"session":{"kind":5}}`,
		`{"secrets":{}}`, `{"secrets":[5]}`, `{"secrets":[{"name":true}]}`, `[]`, `"x"`, `5`, `true`,
	} {
		rows = append(rows, publicEventRow{name: "refused " + facts, facts: new(facts), fails: "facts"})
	}
	for i := range rows {
		if rows[i].kind == "" {
			rows[i].kind = "request.granted"
		}
		if rows[i].detail == "" {
			rows[i].detail = `{"reason":"r"}`
		}
	}
	return rows
}

// TestPublicEventCodecKeepsLegacyValues reads each row, the seeded ones whose facts the real
// backfill producer froze among them, through ReadGrantLog, the value reference, and through the
// public event codec from the row's own columns as PostgreSQL renders them, and holds every member
// of the codec's event to the grant log's value. Each row lies in a closed period of its own, so a
// row the grant log refuses fails no other.
func TestPublicEventCodecKeepsLegacyValues(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	seed := seedGrantLog(t, st)
	at := grantLogAfter.Add(time.Hour)
	written := map[int64]publicEventRow{}
	for i, row := range publicEventRows() {
		var enrollment, request, grant *string
		if row.ids {
			enrollment, request, grant = &seed.enrollment, &seed.request, &seed.grant
		}
		var id int64
		if err := st.Pool.QueryRow(ctx, `insert into audit (at, kind, actor, enrollment_id, request_id, grant_id, detail, facts)
			values ($1, $2, 'session:fixture', $3::text::uuid, $4::text::uuid, $5::text::uuid, $6::text::jsonb, $7::text::jsonb) returning id`,
			at.Add(time.Duration(i)*time.Second), row.kind, enrollment, request, grant, row.detail, row.facts).Scan(&id); err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if row.backfill != nil {
			// The side table is append-only, so its row is inserted as the test's owner.
			grantLogExec(t, st, `insert into audit_facts_backfill (source_generation, audit_id, at, facts, frozen_at)
				select source_generation, id, at, $2::text::jsonb, $3 from audit where id = $1`, id, *row.backfill, publicBackfillFrozenAt)
		}
		written[id] = row
	}
	rows, err := st.Pool.Query(ctx, `select id from audit order by id`)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if rows.Close(); rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	if len(ids) != len(written)+7 {
		t.Fatalf("the table holds %d rows, want the 7 seeded and the %d written", len(ids), len(written))
	}
	for _, id := range ids {
		row, ok := written[id]
		if !ok {
			row.name = fmt.Sprintf("seeded row %d", id)
		}
		t.Run(row.name, func(t *testing.T) {
			publicEventMatchesTheGrantLog(t, st, id, row.fails)
		})
	}
}

// publicEventMatchesTheGrantLog holds the codec's event of the audit row id to ReadGrantLog's,
// or, where fails names the codec's error code, holds both to refusing the row.
func publicEventMatchesTheGrantLog(t *testing.T, st *store.Store, id int64, fails string) {
	t.Helper()
	ctx := context.Background()
	var identity audit.ProjectionIdentity
	var kind, actor, detail string
	var enrollment, request, grant, facts *string
	var frozenAt *time.Time
	if err := st.Pool.QueryRow(ctx, `select a.source_generation, a.id, a.at, a.kind, a.actor,
			a.enrollment_id::text, a.request_id::text, a.grant_id::text, a.detail::text, coalesce(a.facts, b.facts)::text, b.frozen_at
		from audit a left join audit_facts_backfill b on a.facts is null
			and (b.source_generation, b.audit_id, b.at) = (a.source_generation, a.id, a.at)
		where a.id = $1`, id).Scan(&identity.SourceGeneration, &identity.AuditID, &identity.At, &kind, &actor,
		&enrollment, &request, &grant, &detail, &facts, &frozenAt); err != nil {
		t.Fatal(err)
	}
	columns := map[audit.ProjectionSegment]json.RawMessage{audit.SegmentDetail: json.RawMessage(detail)}
	if facts != nil {
		columns[audit.SegmentFacts] = json.RawMessage(*facts)
	}
	for segment, text := range map[audit.ProjectionSegment]*string{
		audit.SegmentKind: &kind, audit.SegmentActor: &actor,
		audit.SegmentEnrollmentID: enrollment, audit.SegmentRequestID: request, audit.SegmentGrantID: grant,
	} {
		if text != nil {
			encoded, err := json.Marshal(*text)
			if err != nil {
				t.Fatal(err)
			}
			columns[segment] = encoded
		}
	}
	var frozen time.Time
	if frozenAt != nil {
		frozen = *frozenAt
	}
	events, err := store.ReadGrantLog(ctx, st, store.GrantLogQuery{Since: identity.At, Until: identity.At.Add(time.Microsecond), Limit: 2})
	if fails != "" {
		if err == nil || fails == "facts_missing" && !errors.Is(err, store.ErrAuditFactsMissing) {
			t.Fatalf("the grant log answers %d events and %v; want its refusal", len(events), err)
		}
		if code := publicEventFailure(t, store.NewMemorySpanSource(t, columns, 3, 2), identity, frozen); code != fails {
			t.Fatalf("the codec fails with %q, want %q", code, fails)
		}
		return
	}
	if err != nil || len(events) != 1 || events[0].ID != id {
		t.Fatalf("the grant log answers %d events and %v; want row %d", len(events), err, id)
	}
	var got []byte
	for i, size := range []struct{ piece, batch, window int }{{audit.MaxProjectionPayloadBytes, 16, 1 << 20}, {3, 2, 7}, {1, 1, 1}} {
		read := publicEventBytes(t, store.NewMemorySpanSource(t, columns, size.piece, size.batch), identity, frozen, size.window)
		if i == 0 {
			got = read
		} else if !bytes.Equal(read, got) {
			t.Fatalf("pieces of %d bytes, batches of %d and windows of %d read\n%s\nnot\n%s", size.piece, size.batch, size.window, read, got)
		}
	}
	want, err := json.Marshal(events[0])
	if err != nil {
		t.Fatal(err)
	}
	members, order := publicEventMembers(t, got)
	reference, _ := publicEventMembers(t, want)
	for _, name := range []string{"at", "facts_frozen_at"} {
		codec, ok := members[name].(string)
		value, present := reference[name].(string)
		if ok != present {
			t.Fatalf("the codec writes %s %q, the grant log %q:\n%s\n%s", name, codec, value, got, want)
		}
		if !ok {
			continue
		}
		codecAt, codecErr := time.Parse(time.RFC3339Nano, codec)
		referenceAt, referenceErr := time.Parse(time.RFC3339Nano, value)
		if codecErr != nil || referenceErr != nil || !codecAt.Equal(referenceAt) || !strings.HasSuffix(codec, "Z") {
			t.Fatalf("the codec writes %s %q, the grant log %q", name, codec, value)
		}
		delete(members, name)
		delete(reference, name)
	}
	if !reflect.DeepEqual(members, reference) {
		t.Fatalf("the codec's event\n%s\ndiffers from the grant log's\n%s", got, want)
	}
	// Present identity and column members first, in their fixed order, then the facts members,
	// then facts_frozen_at, then raw.
	rank := map[string]int{"id": 0, "at": 1, "kind": 2, "actor": 3, "enrollment_id": 4, "request_id": 5, "grant_id": 6,
		"source_generation": 7, "facts_frozen_at": 9, "raw": 10}
	last := -1
	for _, name := range order {
		r, fixed := rank[name]
		if !fixed {
			r = 8
		}
		if r < last || r == last && fixed {
			t.Fatalf("member %q is out of the codec's order: %q", name, order)
		}
		last = r
	}
}

// publicEventBytes reads the codec's event of identity from source in windows of window bytes.
func publicEventBytes(t *testing.T, source audit.ProjectionSpanSource, identity audit.ProjectionIdentity, frozen time.Time, window int) []byte {
	t.Helper()
	p, err := audit.NewPublicEvent(audit.PublicEventVersion1, identity, frozen, source)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, window)
	var out bytes.Buffer
	for {
		n, done, err := p.Window(context.Background(), buf)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 && !done {
			t.Fatal("a window made no progress")
		}
		out.Write(buf[:n])
		if done {
			return out.Bytes()
		}
	}
}

// publicEventFailure reads the codec's event of identity from source until it fails, and answers
// the failure's code.
func publicEventFailure(t *testing.T, source audit.ProjectionSpanSource, identity audit.ProjectionIdentity, frozen time.Time) string {
	t.Helper()
	p, err := audit.NewPublicEvent(audit.PublicEventVersion1, identity, frozen, source)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	for {
		_, done, err := p.Window(context.Background(), buf)
		var failure *audit.ProjectionError
		switch {
		case errors.As(err, &failure):
			return failure.Code
		case err != nil:
			t.Fatalf("the codec fails with %v, which is no ProjectionError", err)
		case done:
			t.Fatal("the codec answers an event the grant log refuses")
		}
	}
}

// publicEventMembers decodes an event's members, numbers as their lexemes, and their order.
func publicEventMembers(t *testing.T, raw []byte) (map[string]any, []string) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		t.Fatalf("the event is no object: %s", raw)
	}
	members := map[string]any{}
	var order []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			t.Fatal(err)
		}
		name := token.(string)
		var value any
		if err := decoder.Decode(&value); err != nil {
			t.Fatal(err)
		}
		if _, twice := members[name]; twice {
			t.Fatalf("member %q is written twice: %s", name, raw)
		}
		members[name] = value
		order = append(order, name)
	}
	if close, err := decoder.Token(); err != nil || close != json.Delim('}') {
		t.Fatalf("the event has no closing object token: %v, %v: %s", close, err, raw)
	}
	if token, err := decoder.Token(); err != io.EOF {
		t.Fatalf("the event has trailing input: %v, %v: %s", token, err, raw)
	}
	return members, order
}
