package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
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
	if err := store.AppendAudit(ctx, tx, event); err != nil {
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
