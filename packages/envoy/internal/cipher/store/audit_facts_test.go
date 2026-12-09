package store

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// expandedStore clones the package's once-migrated template, including every
// embedded concurrent index, and closes the store when the test ends.
func expandedStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	s, err := Open(ctx, expandedDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// queryer is what the oracle reads through: the appending transaction, or the pool outside it.
type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// execer is what a fixture writes through: the appending transaction, or the pool outside it.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// mustExec runs sql on q, failing t on an error.
func mustExec(t *testing.T, q execer, sql string, args ...any) pgconn.CommandTag {
	t.Helper()
	tag, err := q.Exec(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return tag
}

// grantLogJoinAtBase is the grant log's read as the expansion's base wrote it (readGrantLog, before
// its join was shared with AppendAudit), its period and page replaced by the audit rows past one
// id: the oracle each stored snapshot is compared with, written out here so that a change to the
// shared join cannot change both sides of the comparison.
const grantLogJoinAtBase = `select a.id,
		coalesce(e.kind, ''), coalesce(e.session_id, ''), coalesce(e.runtime_id, ''),
		coalesce(e.operator, ''), coalesce(c.service, ''), coalesce(created.detail->>'service', ''),
		coalesce(r.state, ''), coalesce(r.allowed_approver, ''), coalesce(r.decided_by, ''),
		coalesce(r.lifetime_seconds, 0), coalesce(r.reason, ''), coalesce(r.decision_detail, ''),
		s.secrets
	from audit a
	left join enrollments e on e.id = a.enrollment_id
	left join launcher_credentials c on c.id = e.launcher_credential_id
	left join requests r on r.id = a.request_id
	left join lateral (
		select jsonb_agg(jsonb_build_object('name', rs.name, 'decision', rs.decision) order by rs.name) as secrets
		from request_secrets rs where rs.request_id = a.request_id
	) s on true
	left join lateral (
		select ca.detail from audit ca where ca.request_id = a.request_id and ca.kind = 'request.created' order by ca.id limit 1
	) created on true
	where a.id > $1
	order by a.id`

// joinedRow is one audit row's id and what grantLogJoinAtBase reads beside it, unredacted.
type joinedRow struct {
	id    int64
	facts audit.Facts
}

// joinedSince is grantLogJoinAtBase over every audit row past id after, read through q.
func joinedSince(t *testing.T, q queryer, after int64) []joinedRow {
	t.Helper()
	rows, err := q.Query(context.Background(), grantLogJoinAtBase, after)
	if err != nil {
		t.Fatalf("read the base's grant-log join: %v", err)
	}
	defer rows.Close()
	var joined []joinedRow
	for rows.Next() {
		var row joinedRow
		var secrets []byte
		f := &row.facts
		if err := rows.Scan(&row.id, &f.Session.Kind, &f.Session.SessionID, &f.Session.RuntimeID,
			&f.Person, &f.ClaimedService, &f.Service, &f.State, &f.Approver, &f.DecidedBy,
			&f.LifetimeSeconds, &f.Reason, &f.Detail, &secrets); err != nil {
			t.Fatalf("scan the base's grant-log join: %v", err)
		}
		if len(secrets) > 0 {
			if err := json.Unmarshal(secrets, &f.Secrets); err != nil {
				t.Fatal(err)
			}
		}
		joined = append(joined, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return joined
}

// storedFacts is each audit row's facts column as text, nil for SQL NULL, by id.
func storedFacts(t *testing.T, q queryer) map[int64]*string {
	t.Helper()
	rows, err := q.Query(context.Background(), `select id, facts::text from audit`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	stored := map[int64]*string{}
	for rows.Next() {
		var id int64
		var facts *string
		if err := rows.Scan(&id, &facts); err != nil {
			t.Fatal(err)
		}
		stored[id] = facts
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return stored
}

// Fixture text: a credential of a known shape, written in pieces as package audit's tests write
// theirs, and a value one release handed out, which only that release's redactor names.
var (
	factsToken    = strings.Join([]string{"gh", "p_", strings.Repeat("NotASecretGH", 3)}, "")
	releasedValue = "worker-v1-handed"
	signedReason  = "ship the release with " + factsToken + " and " + releasedValue
)

// factsScenario is what appendFactsScenario committed: each audit row's facts as the base's join
// read them in the appending transaction just after the row was appended, redacted as that row's
// own detail is, and each row's kind, by id; and the ids of the rows it made.
type factsScenario struct {
	want                                     map[int64]audit.Facts
	kinds                                    map[int64]audit.Kind
	credential, enrollment, successor, grant string
	// requests are the granted request, the cancelled one and the one created and judged in one
	// call.
	requests [3]string
}

// appendFactsScenario writes, in one READ COMMITTED transaction, the rows the broker's producers
// write, through AppendAudit and EndPendingRequests, each after the change it records and in the
// order the producers write them: a token login (no key), an enrollment's creation, a pending
// request's creation, its grant (a decision and a verdict in one call), a release of the grant
// with that release's own redactor, a hand-over (grant.moved, then the requests and the enrollment
// move, then the adoption and the end in one call), a second request's creation and its cancel,
// and a third request's creation with its verdict in the same call. After each call it reads the
// base's join of the rows that call appended, in the same transaction, then commits.
func appendFactsScenario(t *testing.T, s *Store) factsScenario {
	t.Helper()
	ctx := context.Background()
	sc := factsScenario{
		want: map[int64]audit.Facts{}, kinds: map[int64]audit.Kind{},
		credential: uuid.NewString(), enrollment: uuid.NewString(), successor: uuid.NewString(), grant: uuid.NewString(),
		requests: [3]string{uuid.NewString(), uuid.NewString(), uuid.NewString()},
	}
	mustExec(t, s.Pool, `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'ada@example.com', 'claimed-service', 'devbox', $2, '{}'::jsonb, now() + interval '30 days')`, sc.credential, uuid.NewString())
	mustExec(t, s.Pool, `insert into enrollments (id, kind, runtime_id, operator, session_id, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1, 'pod', 'pod-uid-1', 'ada@example.com', 'sess-1', 'tp-1', $3, now() + interval '1 hour'),
			($2, 'pod', 'pod-uid-2', 'ada@example.com', 'sess-1', 'tp-2', $3, now() + interval '1 hour')`,
		sc.enrollment, sc.successor, sc.credential)

	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var last int64
	if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from audit`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	// observe reads the base's join of the n rows appended since the last observation, here, at
	// their append point, and records each as its row freezes it: redacted by redact, a release's
	// own redactor for its grant.used row and the zero one, of known shapes alone, for every other.
	observe := func(n int, redact audit.Redactor) {
		t.Helper()
		joined := joinedSince(t, tx, last)
		if len(joined) != n {
			t.Fatalf("the transaction appended %d rows since id %d; want %d", len(joined), last, n)
		}
		for _, row := range joined {
			f := row.facts
			f.Reason, f.Detail = redact.Text(f.Reason).String(), redact.Text(f.Detail).String()
			sc.want[row.id] = f
			var kind string
			if err := tx.QueryRow(ctx, `select kind from audit where id = $1`, row.id).Scan(&kind); err != nil {
				t.Fatal(err)
			}
			sc.kinds[row.id] = audit.Kind(kind)
			last = row.id
		}
	}
	appendAt := func(redact audit.Redactor, events ...audit.Event) {
		t.Helper()
		if err := AppendAudit(ctx, tx, nil, events...); err != nil {
			t.Fatalf("AppendAudit: %v", err)
		}
		observe(len(events), redact)
	}
	var known audit.Redactor
	enrollment, successor, granted, cancelled, judged := sc.enrollment, sc.successor, sc.requests[0], sc.requests[1], sc.requests[2]

	appendAt(known, audit.TokenLogin{Actor: "launcher:" + sc.credential, CredentialID: sc.credential, Service: "claimed-service",
		Subject: "subject-1", KeyThumbprint: "tp", Expires: time.Now().Add(time.Hour), TokenExpires: time.Now().Add(time.Hour)})
	appendAt(known, audit.EnrollmentCreated{EnrollmentID: enrollment, Actor: "launcher:" + sc.credential, EnrollmentKind: "pod",
		RuntimeID: "pod-uid-1", Thumbprint: "tp-1"})

	insertPending := func(id, enrollmentID string) {
		t.Helper()
		mustExec(t, tx, `insert into requests (id, enrollment_id, reason, state, allowed_approver, rules_version, lifetime_seconds)
			values ($1, $2, $3, 'pending', 'ada@example.com', 'v1', 3600)`, id, enrollmentID, signedReason)
		mustExec(t, tx, `insert into request_secrets (request_id, name, decision, source) values
			($1, 'ZEBRA_KEY', 'approval', 'aws:zebra'), ($1, 'ALPHA_KEY', 'automatic', 'aws:alpha')`, id)
	}
	insertPending(granted, enrollment)
	appendAt(known, audit.RequestCreated{EnrollmentID: enrollment, RequestID: granted, Actor: "session:" + enrollment,
		Detail: audit.RequestCreatedDetail{State: "pending", Secrets: []string{"ZEBRA_KEY", "ALPHA_KEY"}, Person: "ada@example.com", Service: "verified-service"}})
	appendAt(known, audit.RequestRefused{
		EnrollmentID: enrollment, RequestID: granted, Actor: "session:" + enrollment,
		Detail: audit.RefusalDetail{AnswerID: "facts-request-refused", Code: "REQUEST_PENDING", Stage: "pending"},
	})

	decision := "the judge quoted " + factsToken
	mustExec(t, tx, `update requests set state = 'granted', decided_at = now(), decided_by = 'judge:model-1', decision_detail = $2,
		lifetime_seconds = 1800 where id = $1`, granted, decision)
	mustExec(t, tx, `insert into grants (id, request_id, enrollment_id, approver, expires_at) values ($1, $2, $3, 'ada@example.com', now() + interval '1 hour')`,
		sc.grant, granted, enrollment)
	appendAt(known,
		audit.RequestDecided{Kind: audit.KindRequestGranted, EnrollmentID: enrollment, RequestID: granted, GrantID: sc.grant, Actor: "judge:model-1",
			Detail: audit.RequestDecisionDetail{Detail: decision, RecordID: "rec-1"}},
		audit.RequestJudged{EnrollmentID: enrollment, RequestID: granted, GrantID: sc.grant, Actor: "judge:model-1",
			Judged: audit.Judged{Model: "model-1", Reason: "fine", Applied: audit.AppliedTrue, Verdict: "granted"}})

	release := audit.NewRedactor([]string{releasedValue})
	appendAt(release, audit.GrantUsed{EnrollmentID: enrollment, RequestID: granted, GrantID: sc.grant, Actor: "session:" + enrollment,
		Names: []string{"ALPHA_KEY", "ZEBRA_KEY"}, Reason: release.Text(signedReason),
		Session: &audit.SessionRelease{Command: release.Command([]string{"deploy"})}, Redactor: release})
	appendAt(known, audit.GrantReleaseRefused{
		EnrollmentID: enrollment, RequestID: granted, GrantID: sc.grant, Actor: "session:" + enrollment,
		Detail: audit.RefusalDetail{AnswerID: "facts-release-refused", Code: "GRANT_NOT_LIVE", Stage: "policy"},
	})

	// enroll's handOver: the grants move and their rows are appended, then the requests and the
	// enrollment change, then the adoption and the end are appended together.
	moved := mustExec(t, tx, `update grants set enrollment_id = $2 where enrollment_id = $1`, enrollment, successor)
	if moved.RowsAffected() != 1 {
		t.Fatalf("the hand-over moved %d grants, want 1", moved.RowsAffected())
	}
	appendAt(known, audit.GrantMoved{GrantID: sc.grant, Actor: "broker", From: enrollment, To: successor})
	mustExec(t, tx, `update requests set enrollment_id = $2 where enrollment_id = $1`, enrollment, successor)
	mustExec(t, tx, `update enrollments set revoked_at = now() where id = $1`, enrollment)
	appendAt(known,
		audit.EnrollmentAdopted{EnrollmentID: successor, Actor: "broker", From: enrollment, Rule: audit.RuleClaim, Grants: 1, Requests: 1},
		audit.EnrollmentEnded{Kind: audit.KindEnrollmentExpired, EnrollmentID: enrollment, Actor: "broker", Reason: "its lease lapsed", HandedTo: successor})

	insertPending(cancelled, successor)
	appendAt(known, audit.RequestCreated{EnrollmentID: successor, RequestID: cancelled, Actor: "session:" + successor,
		Detail: audit.RequestCreatedDetail{State: "pending", Secrets: []string{"ZEBRA_KEY", "ALPHA_KEY"}}})
	actor := "session:" + successor
	ended, err := EndPendingRequests(ctx, tx, RequestByID, cancelled, RequestEnd{State: "cancelled", Actor: actor, DecidedBy: &actor, Detail: "withdrawn"})
	if err != nil || len(ended) != 1 {
		t.Fatalf("EndPendingRequests = %v, %v; want the one request ended", ended, err)
	}
	observe(1, known)

	insertPending(judged, successor)
	appendAt(known,
		audit.RequestCreated{EnrollmentID: successor, RequestID: judged, Actor: "session:" + successor,
			Detail: audit.RequestCreatedDetail{State: "pending", Secrets: []string{"ZEBRA_KEY", "ALPHA_KEY"}, Service: "batch-service"}},
		audit.RequestJudged{EnrollmentID: successor, RequestID: judged, Actor: "judge:model-1",
			Judged: audit.Judged{Model: "model-1", Reason: "held for a person", Verdict: "handed_over"}})

	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return sc
}

// TestFrozenFactsEqualTheJoinAtAppend: every row AppendAudit writes holds, after the commit, the
// facts the base's grant-log join read for it in the appending transaction at the moment it was
// appended (appendFactsScenario), its reason and its decision's detail redacted as its own detail
// is: of known shapes for every row, and of the values its release handed out for a grant.used
// row. So a request.created row reads its own verified service, and its state stays pending although
// the same transaction then grants the request; the rows of a hand-over hold what each held at
// its own append point; a row of the same call as its request's creation reads that creation's
// service; a row that names no enrollment and no request holds the empty object, not NULL; and a
// transaction that rolls back leaves no row.
func TestFrozenFactsEqualTheJoinAtAppend(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	sc := appendFactsScenario(t, s)
	stored := storedFacts(t, s.Pool)
	if len(stored) != len(sc.want) {
		t.Fatalf("the table holds %d rows; the scenario appended %d", len(stored), len(sc.want))
	}
	for _, id := range slices.Sorted(maps.Keys(sc.want)) {
		want, err := json.Marshal(sc.want[id])
		if err != nil {
			t.Fatal(err)
		}
		var same bool
		if err := s.Pool.QueryRow(ctx, `select facts = $2::jsonb from audit where id = $1`, id, string(want)).Scan(&same); err != nil {
			t.Fatal(err)
		}
		if !same {
			t.Errorf("row %d (%s) froze %s; the join read %s at its append point", id, sc.kinds[id], deref(stored[id]), want)
		}
	}

	byKind := func(kind audit.Kind, request string) audit.Facts {
		t.Helper()
		for _, id := range slices.Sorted(maps.Keys(sc.want)) {
			if sc.kinds[id] != kind {
				continue
			}
			var f audit.Facts
			if err := json.Unmarshal([]byte(deref(stored[id])), &f); err != nil {
				t.Fatalf("row %d's facts: %v", id, err)
			}
			if request == "" || rowRequest(t, s, id) == request {
				return f
			}
		}
		t.Fatalf("no %s row of request %q", kind, request)
		return audit.Facts{}
	}
	if login := deref(stored[slices.Min(slices.Collect(maps.Keys(sc.want)))]); login != "{}" {
		t.Errorf("the token login, which names no enrollment and no request, froze %s; want the empty object", login)
	}
	created := byKind(audit.KindRequestCreated, sc.requests[0])
	if created.State != "pending" || created.Service != "verified-service" || len(created.Secrets) != 2 {
		t.Errorf("the granted request's creation froze %+v; want it pending, under its own verified service, with both secrets", created)
	}
	decided := byKind(audit.KindRequestGranted, sc.requests[0])
	if decided.State != "granted" || decided.DecidedBy != "judge:model-1" || decided.LifetimeSeconds != 1800 || strings.Contains(decided.Detail, factsToken) {
		t.Errorf("the grant froze %+v; want it granted by the judge for 1800 s, its detail redacted", decided)
	}
	used := byKind(audit.KindGrantUsed, sc.requests[0])
	if strings.Contains(used.Reason, factsToken) || strings.Contains(used.Reason, releasedValue) {
		t.Errorf("the release froze the reason %q; want the token and the value it handed out redacted", used.Reason)
	}
	if !strings.Contains(created.Reason, releasedValue) || strings.Contains(created.Reason, factsToken) {
		t.Errorf("the creation froze the reason %q; want the token redacted and the value no release had handed out kept", created.Reason)
	}
	moved := byKind(audit.KindGrantMoved, "")
	if moved.Session.RuntimeID != "pod-uid-2" || moved.State != "" || moved.ClaimedService != "claimed-service" {
		t.Errorf("the hand-over's grant.moved froze %+v; want the successor's enrollment facts and no request's", moved)
	}
	if judged := byKind(audit.KindRequestJudged, sc.requests[2]); judged.Service != "batch-service" {
		t.Errorf("a verdict appended with its request's creation froze service %q; want that creation's", judged.Service)
	}
	if refused := byKind(audit.KindRequestRefused, sc.requests[0]); refused.State != "pending" || refused.Service != "verified-service" || len(refused.Secrets) != 2 {
		t.Errorf("the request refusal froze %+v; want the pending request's actual append-point facts", refused)
	}
	if refused := byKind(audit.KindGrantReleaseRefused, sc.requests[0]); refused.State != "granted" || refused.DecidedBy != "judge:model-1" || strings.Contains(refused.Detail, factsToken) {
		t.Errorf("the release refusal froze %+v; want the granted request's redacted append-point facts", refused)
	}

	rollback, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := AppendAudit(ctx, rollback, nil, audit.EnrollmentCreated{EnrollmentID: sc.successor, Actor: "broker", EnrollmentKind: "pod", RuntimeID: "rolled-back"}); err != nil {
		t.Fatal(err)
	}
	if err := rollback.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if after := storedFacts(t, s.Pool); len(after) != len(stored) {
		t.Errorf("a rolled-back append left %d rows; want the %d the scenario committed", len(after), len(stored))
	}
}

// rowRequest is the request audit row id names, "" for none.
func rowRequest(t *testing.T, s *Store, id int64) string {
	t.Helper()
	var request string
	if err := s.Pool.QueryRow(context.Background(), `select coalesce(request_id::text, '') from audit where id = $1`, id).Scan(&request); err != nil {
		t.Fatal(err)
	}
	return request
}

func deref(s *string) string {
	if s == nil {
		return "NULL"
	}
	return *s
}

// TestFactsDoNotFollowLaterChanges: once appendFactsScenario has committed, every live row its
// facts were read from changes, the requests' state, reason, decision and decider, approver and
// lifetime, their secrets and decisions, the enrollments' person, session and runtime, and the
// launcher credential's claimed service, and every stored snapshot keeps its bytes.
//
// Control, in the test: the base's join read now, on the pool and outside any appending
// transaction, answers the changed values for every row that names an enrollment or a request,
// so the changes reach what a live read would answer.
func TestFactsDoNotFollowLaterChanges(t *testing.T) {
	s := expandedStore(t)
	sc := appendFactsScenario(t, s)
	before := storedFacts(t, s.Pool)
	mustExec(t, s.Pool, `update requests set state = 'expired', reason = 'rewritten later', decision_detail = 'rewritten later',
		decided_by = 'someone-else', allowed_approver = 'someone-else', lifetime_seconds = 1 where id = any($1::uuid[])`, sc.requests[:])
	mustExec(t, s.Pool, `update request_secrets set decision = 'deny' where request_id = any($1::uuid[])`, sc.requests[:])
	mustExec(t, s.Pool, `insert into request_secrets (request_id, name, decision, source) select id, 'LATER_KEY', 'automatic', 'aws:later' from requests where id = any($1::uuid[])`, sc.requests[:])
	mustExec(t, s.Pool, `update enrollments set operator = 'bob@example.com', session_id = 'sess-9', runtime_id = 'runtime-9' where id in ($1, $2)`, sc.enrollment, sc.successor)
	mustExec(t, s.Pool, `update launcher_credentials set service = 'another-service' where id = $1`, sc.credential)

	after := storedFacts(t, s.Pool)
	for id, facts := range before {
		if deref(after[id]) != deref(facts) {
			t.Errorf("row %d (%s) held %s and now holds %s: a stored snapshot followed a live change", id, sc.kinds[id], deref(facts), deref(after[id]))
		}
	}
	changed := 0
	for _, row := range joinedSince(t, s.Pool, 0) {
		frozen := sc.want[row.id]
		if (frozen.Session == audit.FactsSession{}) {
			continue
		}
		live := row.facts
		live.Reason, live.Detail = audit.Redactor{}.Text(live.Reason).String(), audit.Redactor{}.Text(live.Detail).String()
		if live.Person == frozen.Person || live.Session == frozen.Session || live.ClaimedService == frozen.ClaimedService {
			t.Errorf("control: the live join of row %d (%s) still reads the enrollment as it was frozen: %+v", row.id, sc.kinds[row.id], live)
		}
		if frozen.State != "" && (live.State == frozen.State || live.Reason == frozen.Reason || slices.Equal(live.Secrets, frozen.Secrets)) {
			t.Errorf("control: the live join of row %d (%s) still reads the request as it was frozen: %+v", row.id, sc.kinds[row.id], live)
		}
		changed++
	}
	if changed == 0 {
		t.Fatal("control: no row the scenario appended names an enrollment")
	}
}

// appendAuditAtBase is the previous release's writer: main's own `insert into audit (kind,
// enrollment_id, request_id, grant_id, actor, detail)` statements, every column but at, facts,
// xact_id and source_generation named, so those four come from the table's defaults.
const appendAuditAtBase = `insert into audit (kind, enrollment_id, request_id, grant_id, actor, detail)
	select r.kind, r.enrollment_id::uuid, r.request_id::uuid, r.grant_id::uuid, r.actor,
		r.detail::jsonb || coalesce((select jsonb_object_agg(t.key, to_jsonb(t.value::timestamptz))
			from jsonb_each_text(r.times::jsonb) t), '{}'::jsonb)
	from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[])
		with ordinality as r(kind, enrollment_id, request_id, grant_id, actor, detail, times, n)
	order by r.n`

// TestARowFromBeforeTheExpansionHasNoFacts applies the 57 numbered migrations as the base's runner
// did, appends rows as the previous release did, and then applies every embedded migration. The
// table keeps its relation and every row its tuple, id and detail; the old rows read NULL facts
// and a NULL xact_id and belong to the initial generation, which has no predecessor; the sequence
// goes on past them; the append-only trigger stays enabled; and the three concurrent indexes are
// valid and ready. Then the previous release's writer appends a row with no facts (NULL) but its
// transaction's id and the active generation, and AppendAudit a row with facts, the empty object
// for a token login.
func TestARowFromBeforeTheExpansionHasNoFacts(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t)
	if err := baseRunnerMigrate(ctx, s, numberedMigrations(t)); err != nil {
		t.Fatalf("base runner: %v", err)
	}
	// appendAtBase appends one row of each kind as the previous release did.
	appendAtBase := func(q execer, kinds ...string) {
		t.Helper()
		rows := make([]previousRow, len(kinds))
		for i, kind := range kinds {
			rows[i] = previousRow{kind: kind, detail: `{"reason":"written by the previous release"}`}
		}
		appendAsPreviousRelease(t, q, rows...)
	}
	appendAtBase(s.Pool, "enrollment.revoked", "grant.revoked", "launcher_credential.retired")

	type tuple struct {
		ID     int64
		CTID   string
		At     time.Time
		Detail string
	}
	readTuples := func() []tuple {
		t.Helper()
		rows, err := s.Pool.Query(ctx, `select id, ctid::text, at, detail::text from audit order by id`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[tuple])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	var relation uint32
	if err := s.Pool.QueryRow(ctx, `select pg_relation_filenode('audit')`).Scan(&relation); err != nil {
		t.Fatal(err)
	}
	old := readTuples()

	if err := s.migrateAll(ctx, migrationFiles); err != nil {
		t.Fatalf("apply the expansion: %v", err)
	}

	var after uint32
	if err := s.Pool.QueryRow(ctx, `select pg_relation_filenode('audit')`).Scan(&after); err != nil || after != relation {
		t.Errorf("audit's relation file is %d after the expansion, %v; want %d: the table was rewritten", after, err, relation)
	}
	if got := readTuples(); !slices.Equal(got, old) {
		t.Errorf("the old rows read %+v after the expansion; want them as they were, tuple for tuple: %+v", got, old)
	}
	var initial uuid.UUID
	if err := s.Pool.QueryRow(ctx, `select g.id from audit_generation_registry r join audit_generations g on g.id = r.active
		where g.predecessor is null and g.state = 'active'`).Scan(&initial); err != nil {
		t.Fatalf("read the initial generation: %v", err)
	}
	var withFacts, withXact, otherGeneration int
	if err := s.Pool.QueryRow(ctx, `select count(facts), count(xact_id), count(*) filter (where source_generation <> $1) from audit`, initial).
		Scan(&withFacts, &withXact, &otherGeneration); err != nil {
		t.Fatal(err)
	}
	if withFacts != 0 || withXact != 0 || otherGeneration != 0 {
		t.Errorf("of the old rows %d hold facts, %d an xact_id and %d another generation; want NULL facts and xact_id in the initial generation", withFacts, withXact, otherGeneration)
	}
	var trigger string
	if err := s.Pool.QueryRow(ctx, `select tgenabled::text from pg_trigger where tgrelid = 'audit'::regclass and tgname = 'audit_append_only'`).Scan(&trigger); err != nil || trigger != "O" {
		t.Errorf("the append-only trigger reads %q, %v; want it enabled (O)", trigger, err)
	}
	var indexes int
	if err := s.Pool.QueryRow(ctx, `select count(*) from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = 'audit'::regclass and c.relname in ('audit_at_id', 'audit_generation_xact', 'audit_generation_legacy')
			and i.indisvalid and i.indisready and not i.indisunique`).Scan(&indexes); err != nil || indexes != 3 {
		t.Errorf("%d of the expansion's three non-unique indexes are valid and ready, %v", indexes, err)
	}

	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	appendAtBase(tx, "grant.revoked")
	if err := AppendAudit(ctx, tx, nil, audit.TokenLogin{Actor: "launcher:x", CredentialID: "x", Service: "s", Subject: "sub", KeyThumbprint: "tp",
		Expires: time.Now(), TokenExpires: time.Now()}); err != nil {
		t.Fatal(err)
	}
	type newRow struct {
		ID         int64
		Facts      *string
		OwnXact    bool
		Generation uuid.UUID
	}
	rows, err := tx.Query(ctx, `select id, facts::text, xact_id = pg_current_xact_id(), source_generation from audit where id > $1 order by id`, old[len(old)-1].ID)
	if err != nil {
		t.Fatal(err)
	}
	written, err := pgx.CollectRows(rows, pgx.RowToStructByPos[newRow])
	if err != nil {
		t.Fatal(err)
	}
	if len(written) != 2 || written[0].ID != old[len(old)-1].ID+1 {
		t.Fatalf("the two appends wrote %+v; want two rows whose ids follow the old rows'", written)
	}
	if written[0].Facts != nil || !written[0].OwnXact || written[0].Generation != initial {
		t.Errorf("the previous release's row reads facts %s, its own xact_id %t, generation %s; want NULL facts, its transaction's id and %s",
			deref(written[0].Facts), written[0].OwnXact, written[0].Generation, initial)
	}
	if deref(written[1].Facts) != "{}" || !written[1].OwnXact || written[1].Generation != initial {
		t.Errorf("AppendAudit's token login reads facts %s, its own xact_id %t, generation %s; want the empty object, its transaction's id and %s",
			deref(written[1].Facts), written[1].OwnXact, written[1].Generation, initial)
	}
}

// TestFactsRefuseARowWhoseSourceIsMissing: an append whose event names an enrollment, or a
// request, that has no row in the appending transaction fails with ErrAuditFactsSourceMissing,
// naming that key, and writes no row, its whole call included, rather than freezing the empty
// facts the join would answer. In the same transaction a token login, which names neither,
// still freezes the empty object; a request.created of a request that does have its row, but no
// secrets, approver, decision or verified service of the join's own, freezes what it has and its
// own service; and an enrollment's row with no session and no person freezes as such.
func TestFactsRefuseARowWhoseSourceIsMissing(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	credential, enrollment, bare, request := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	mustExec(t, s.Pool, `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1, null, null, 'devbox', $2, '{}'::jsonb, now() + interval '30 days')`, credential, uuid.NewString())
	mustExec(t, s.Pool, `insert into enrollments (id, kind, runtime_id, operator, session_id, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1, 'pod', 'pod-uid-1', 'ada@example.com', 'sess-1', 'tp-1', $3, now() + interval '1 hour'),
			($2, 'session', 'box-1', null, null, 'tp-2', $3, now() + interval '1 hour')`, enrollment, bare, credential)

	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	missingEnrollment, missingRequest := uuid.NewString(), uuid.NewString()
	for name, row := range map[string]struct {
		events  []audit.Event
		missing string
	}{
		"an enrollment with no row": {missing: missingEnrollment, events: []audit.Event{
			audit.EnrollmentCreated{EnrollmentID: missingEnrollment, Actor: "broker", EnrollmentKind: "pod", RuntimeID: "gone"},
		}},
		"a request with no row": {missing: missingRequest, events: []audit.Event{
			audit.RequestEnded{Kind: audit.KindRequestCancelled, EnrollmentID: enrollment, RequestID: missingRequest, Actor: "broker"},
		}},
		"a request.created with no request row": {missing: missingRequest, events: []audit.Event{
			audit.RequestCreated{EnrollmentID: enrollment, RequestID: missingRequest, Actor: "broker",
				Detail: audit.RequestCreatedDetail{State: "pending", Secrets: []string{"KEY"}, Service: "own-service"}},
		}},
		"a call whose other rows are whole": {missing: missingEnrollment, events: []audit.Event{
			loginEvent("beside-the-missing"),
			audit.EnrollmentCreated{EnrollmentID: enrollment, Actor: "broker", EnrollmentKind: "pod", RuntimeID: "pod-uid-1"},
			audit.GrantMoved{GrantID: uuid.NewString(), Actor: "broker", From: enrollment, To: missingEnrollment},
		}},
	} {
		err := AppendAudit(ctx, tx, nil, row.events...)
		if !errors.Is(err, ErrAuditFactsSourceMissing) || !strings.Contains(err.Error(), row.missing) {
			t.Errorf("%s: AppendAudit answered %v; want ErrAuditFactsSourceMissing naming %s", name, err, row.missing)
		}
	}
	var written int
	if err := tx.QueryRow(ctx, `select count(*) from audit`).Scan(&written); err != nil || written != 0 {
		t.Fatalf("the refused appends left %d rows, %v; want none", written, err)
	}

	mustExec(t, tx, `insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds)
		values ($1, $2, 'ship it', 'pending', 'v1', 0)`, request, bare)
	if err := AppendAudit(ctx, tx, nil,
		loginEvent("whole"),
		audit.EnrollmentCreated{EnrollmentID: bare, Actor: "broker", EnrollmentKind: "session", RuntimeID: "box-1"},
		audit.RequestCreated{EnrollmentID: bare, RequestID: request, Actor: "broker",
			Detail: audit.RequestCreatedDetail{State: "pending", Secrets: []string{}, Service: "own-service"}},
	); err != nil {
		t.Fatalf("an append whose every key has its row: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Pool.Query(ctx, `select kind, facts::text from audit order by id`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Kind, Facts string }])
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ Kind, Facts string }{
		{"launcher_credential.token_login", `{}`},
		{"enrollment.created", `{"session": {"kind": "session", "runtime_id": "box-1"}}`},
		{"request.created", `{"state": "pending", "reason": "ship it", "service": "own-service", "session": {"kind": "session", "runtime_id": "box-1"}}`},
	}
	if !slices.Equal(got, want) {
		t.Errorf("the whole append froze %+v; want %+v", got, want)
	}
}
