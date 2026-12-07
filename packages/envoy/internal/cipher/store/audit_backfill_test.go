package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/migrationid"
)

// BackfillTrace is a pgx.QueryTracer that counts the walks and the fresh missing-facts
// observations BackfillAuditFacts runs on a store's connections: a walk starts with a page read
// from before the first id, and ends with one observation. A pass that completes after one
// observation ended its first walk with nothing missing. It is exported to package store_test's
// partition-form test, as BackfillBatchBytes is, and names no statement of its own.
type BackfillTrace struct {
	mu                  sync.Mutex
	walks, observations int
}

// BackfillBatchBytes is backfillBatchBytes, for package store_test's partition-form test.
const BackfillBatchBytes = backfillBatchBytes

// TraceQueryStart counts a page read from before the first id as a walk, and a
// missingFactsObservation as an observation.
func (b *BackfillTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch data.SQL {
	case backfillPage:
		if len(data.Args) > 0 && data.Args[0] == int64(math.MinInt64) {
			b.walks++
		}
	case missingFactsObservation:
		b.observations++
	}
	return ctx
}

// TraceQueryEnd records nothing.
func (*BackfillTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Counts answers the walks and the observations counted so far, and starts the count again.
func (b *BackfillTrace) Counts() (walks, observations int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	walks, observations, b.walks, b.observations = b.walks, b.observations, 0, 0
	return walks, observations
}

// tracedStore is a second store on s's database whose connections, its work pool's included
// (WorkPool copies the pool's configuration), report every statement to trace, closed when t ends.
func tracedStore(t *testing.T, s *Store, trace *BackfillTrace) *Store {
	t.Helper()
	traced, err := Open(context.Background(), s.Pool.Config().ConnString(), func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(traced.Close)
	return traced
}

// singleWalk fails t unless trace counted one walk and one observation, and starts its count
// again: the pass completed on the fresh count after its first walk, with nothing left to drain.
func singleWalk(t *testing.T, what string, trace *BackfillTrace) {
	t.Helper()
	if walks, observations := trace.Counts(); walks != 1 || observations != 1 {
		t.Errorf("%s took %d walks and %d fresh observations; want one of each: its first walk left a row whose facts were missing", what, walks, observations)
	}
}

// previousRow is one audit row as the previous release's writer appends it (appendAuditAtBase):
// its kind, the enrollment and the request it names, "" for none, and its detail, the empty object
// for "".
type previousRow struct {
	kind, enrollment, request, detail string
}

// appendAsPreviousRelease appends rows through q in one statement as the previous release did: no
// facts, so SQL NULL, and at, xact_id and source_generation from the table's defaults.
func appendAsPreviousRelease(t *testing.T, q execer, rows ...previousRow) {
	t.Helper()
	n := len(rows)
	kinds, actors, details := make([]string, n), make([]string, n), make([]string, n)
	enrollments, requests := make([]*string, n), make([]*string, n)
	for i, row := range rows {
		kinds[i], actors[i], details[i] = row.kind, "broker", cmp.Or(row.detail, "{}")
		enrollments[i], requests[i] = column(row.enrollment), column(row.request)
	}
	mustExec(t, q, appendAuditAtBase, kinds, enrollments, requests, make([]*string, n), actors, details, make([]*string, n))
}

// backfillKey is an audit row's identity in every generation: its generation and its id.
type backfillKey struct {
	generation uuid.UUID
	id         int64
}

// backfilledRow is what one audit_facts_backfill row holds beside its key.
type backfilledRow struct {
	at, frozenAt time.Time
	facts        string
}

// same reports whether r and o hold the same at, facts and freeze time.
func (r backfilledRow) same(o backfilledRow) bool {
	return r.at.Equal(o.at) && r.frozenAt.Equal(o.frozenAt) && r.facts == o.facts
}

// readBackfill is every audit_facts_backfill row, by the audit row it holds the facts of.
func readBackfill(t *testing.T, q queryer) map[backfillKey]backfilledRow {
	t.Helper()
	rows, err := q.Query(context.Background(), `select source_generation, audit_id, at, frozen_at, facts::text from audit_facts_backfill`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	frozen := map[backfillKey]backfilledRow{}
	for rows.Next() {
		var key backfillKey
		var row backfilledRow
		if err := rows.Scan(&key.generation, &key.id, &row.at, &row.frozenAt, &row.facts); err != nil {
			t.Fatal(err)
		}
		frozen[key] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return frozen
}

// nullFactsRows is every audit row whose facts column is SQL NULL, by its identity, with its at:
// the rows a backfill freezes facts for.
func nullFactsRows(t *testing.T, q queryer) map[backfillKey]time.Time {
	t.Helper()
	rows, err := q.Query(context.Background(), `select source_generation, id, at from audit where facts is null`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	missing := map[backfillKey]time.Time{}
	for rows.Next() {
		var key backfillKey
		var at time.Time
		if err := rows.Scan(&key.generation, &key.id, &at); err != nil {
			t.Fatal(err)
		}
		missing[key] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return missing
}

// lateFacts is, by id, the facts a backfill that ran now would freeze for each audit row: the
// base's grant-log join of the row (grantLogJoinAtBase), read now through q, its reason and its
// decision's detail redacted of the credentials of a known shape.
func lateFacts(t *testing.T, q queryer) map[int64]audit.Facts {
	t.Helper()
	want := map[int64]audit.Facts{}
	var known audit.Redactor
	for _, row := range joinedSince(t, q, 0) {
		f := row.facts
		f.Reason, f.Detail = known.Text(f.Reason).String(), known.Text(f.Detail).String()
		want[row.id] = f
	}
	return want
}

// checkLateFacts fails t unless raw, the facts audit_facts_backfill holds for audit row id, are
// want.
func checkLateFacts(t *testing.T, id int64, raw string, want audit.Facts) {
	t.Helper()
	var got audit.Facts
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Errorf("audit row %d's backfilled facts %s: %v", id, raw, err)
		return
	}
	if !reflect.DeepEqual(got, want) {
		wantJSON, _ := json.Marshal(want)
		t.Errorf("audit row %d's backfilled facts are %s; want the join read now, redacted: %s", id, raw, wantJSON)
	}
}

// auditKinds is each audit row's kind, by id.
func auditKinds(t *testing.T, q queryer) map[int64]string {
	t.Helper()
	rows, err := q.Query(context.Background(), `select id, kind from audit`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	kinds := map[int64]string{}
	for rows.Next() {
		var id int64
		var kind string
		if err := rows.Scan(&id, &kind); err != nil {
			t.Fatal(err)
		}
		kinds[id] = kind
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return kinds
}

// backfillOutcome is what one BackfillAuditFacts call answered.
type backfillOutcome struct {
	pass AuditFactsBackfill
	err  error
}

// TestBackfillKeepsTheFirstFactsAndFreezeTime: beside the rows AppendAudit wrote with their facts
// (appendFactsScenario), the empty object of a token login among them, the previous release
// appends five rows with no facts, and an earlier pass has already frozen the facts of one of
// them. A pass inserts the facts of the other four and counts four: each the grant log's join read
// in the pass's batch, redacted of the credentials of a known shape, at the row's own at, all
// frozen at one batch's time; the earlier pass's facts and freeze time stand; no row with facts
// gets any; and the pass ends on an observation that finds none missing, under the active
// generation, the build's migration digest and the login it ran as. Then every source of those
// facts changes and the previous release appends one more row: two passes run at once, which
// between them insert and count that one row once, each completing or failing with SQLSTATE
// 40001 and committing nothing, and every facts and freeze time frozen before stand. A third pass
// inserts nothing. No audit row changes.
func TestBackfillKeepsTheFirstFactsAndFreezeTime(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	sc := appendFactsScenario(t, s)
	granted, cancelled := sc.requests[0], sc.requests[1]
	appendAsPreviousRelease(t, s.Pool,
		previousRow{kind: "grant.used", enrollment: sc.successor, request: granted},
		previousRow{kind: "request.cancelled", enrollment: sc.successor, request: cancelled},
		previousRow{kind: "enrollment.revoked", enrollment: sc.successor},
		previousRow{kind: "launcher_credential.retired"},
		previousRow{kind: "grant.revoked"},
	)
	missing := nullFactsRows(t, s.Pool)
	if len(missing) != 5 {
		t.Fatalf("%d audit rows hold no facts; want the five the previous release appended", len(missing))
	}
	earlier := slices.MaxFunc(slices.Collect(maps.Keys(missing)), func(a, b backfillKey) int { return cmp.Compare(a.id, b.id) })
	mustExec(t, s.Pool, `insert into audit_facts_backfill (source_generation, audit_id, at, facts, frozen_at)
		values ($1, $2, $3, '{"state": "frozen by an earlier pass"}'::jsonb, '2001-02-03T04:05:06Z')`, earlier.generation, earlier.id, missing[earlier])
	earlierRow := readBackfill(t, s.Pool)[earlier]
	auditBefore := storedFacts(t, s.Pool)
	digest, err := MigrationsDigest()
	if err != nil {
		t.Fatal(err)
	}
	var active uuid.UUID
	var login string
	if err := s.Pool.QueryRow(ctx, `select (select active from audit_generation_registry), session_user`).Scan(&active, &login); err != nil {
		t.Fatal(err)
	}

	first, err := BackfillAuditFacts(ctx, s)
	if err != nil || !first.Complete() || first.Inserted != 4 {
		t.Fatalf("the first pass answered %+v, %v; want four rows inserted and none missing after", first, err)
	}
	if first.Final.ActiveGeneration != active || first.SchemaDigest != digest || first.SessionUser != login || first.CurrentUser != login {
		t.Errorf("the first pass observed generation %s under digest %s as %s/%s; want %s, %s and %s", first.Final.ActiveGeneration,
			first.SchemaDigest, first.SessionUser, first.CurrentUser, active, digest, login)
	}
	frozen := readBackfill(t, s.Pool)
	if len(frozen) != len(missing) {
		t.Fatalf("audit_facts_backfill holds %d rows; want one for each of the %d rows with no facts and none for a row with facts", len(frozen), len(missing))
	}
	want := lateFacts(t, s.Pool)
	kinds := auditKinds(t, s.Pool)
	var batchAt time.Time
	for key, at := range missing {
		row, ok := frozen[key]
		switch {
		case !ok:
			t.Errorf("audit row %d (%s) got no backfilled facts", key.id, kinds[key.id])
			continue
		case !row.at.Equal(at):
			t.Errorf("audit row %d's backfilled facts hold at %s; want the row's own %s", key.id, row.at, at)
		}
		if key == earlier {
			if !row.same(earlierRow) {
				t.Errorf("the earlier pass's facts of row %d became %+v; want them and their freeze time as they were: %+v", key.id, row, earlierRow)
			}
			continue
		}
		checkLateFacts(t, key.id, row.facts, want[key.id])
		if batchAt.IsZero() {
			batchAt = row.frozenAt
		} else if !row.frozenAt.Equal(batchAt) {
			t.Errorf("row %d's facts were frozen at %s and another's at %s; want the one batch's time", key.id, row.frozenAt, batchAt)
		}
		if kinds[key.id] == "grant.used" {
			if strings.Contains(row.facts, factsToken) || !strings.Contains(row.facts, "ship the release with") {
				t.Errorf("the release's backfilled facts %s; want its reason with the token redacted", row.facts)
			}
		}
	}

	mustExec(t, s.Pool, `update requests set state = 'expired', reason = 'rewritten later', decision_detail = 'rewritten later',
		decided_by = 'someone-else', allowed_approver = 'someone-else', lifetime_seconds = 1 where id = any($1::uuid[])`, sc.requests[:])
	mustExec(t, s.Pool, `update request_secrets set decision = 'deny' where request_id = any($1::uuid[])`, sc.requests[:])
	mustExec(t, s.Pool, `update enrollments set operator = 'bob@example.com', session_id = 'sess-9', runtime_id = 'runtime-9' where id in ($1, $2)`, sc.enrollment, sc.successor)
	mustExec(t, s.Pool, `update launcher_credentials set service = 'another-service' where id = $1`, sc.credential)
	appendAsPreviousRelease(t, s.Pool, previousRow{kind: "grant.revoked", enrollment: sc.successor, request: granted})
	var added backfillKey
	for key := range nullFactsRows(t, s.Pool) {
		if _, before := missing[key]; !before {
			added = key
		}
	}

	outcomes := make(chan backfillOutcome, 2)
	for range 2 {
		go func() {
			pass, err := BackfillAuditFacts(ctx, s)
			outcomes <- backfillOutcome{pass, err}
		}()
	}
	var inserted int64
	completed := 0
	for range 2 {
		got := testwait.Receive(t, "a pass of two at once", outcomes)
		var pgErr *pgconn.PgError
		switch {
		case got.err == nil && got.pass.Complete():
			completed++
		case errors.As(got.err, &pgErr) && pgErr.Code == "40001":
			t.Logf("a pass beside another failed: %v", got.err)
		default:
			t.Errorf("a pass beside another answered %+v, %v; want it complete or refused with SQLSTATE 40001", got.pass, got.err)
		}
		inserted += got.pass.Inserted
	}
	if completed == 0 || inserted != 1 {
		t.Errorf("of two passes at once %d completed and they counted %d rows inserted; want at least one complete and the one new row counted once", completed, inserted)
	}
	after := readBackfill(t, s.Pool)
	for key, row := range frozen {
		if !after[key].same(row) {
			t.Errorf("row %d's backfilled facts became %+v after the later passes; want them as first frozen: %+v", key.id, after[key], row)
		}
	}
	late, ok := after[added]
	if !ok {
		t.Fatalf("the row appended after the first pass, %d, got no backfilled facts", added.id)
	}
	checkLateFacts(t, added.id, late.facts, lateFacts(t, s.Pool)[added.id])
	if !late.frozenAt.After(batchAt) {
		t.Errorf("the later row's facts were frozen at %s; want after the first batch's %s", late.frozenAt, batchAt)
	}

	third, err := BackfillAuditFacts(ctx, s)
	if err != nil || !third.Complete() || third.Inserted != 0 {
		t.Errorf("a pass with nothing left answered %+v, %v; want it complete with nothing inserted", third, err)
	}
	auditAfter := storedFacts(t, s.Pool)
	for id, facts := range auditBefore {
		if deref(auditAfter[id]) != deref(facts) {
			t.Errorf("audit row %d's own facts went from %s to %s", id, deref(facts), deref(auditAfter[id]))
		}
	}
}

// factsSources is a launcher credential, an enrollment of it and a granted request of that
// enrollment whose reason holds a credential of a known shape (signedReason) and whose decision's
// detail does too, with two secrets: what an audit row's facts are joined from.
type factsSources struct {
	credential, enrollment, request string
}

// seedFactsSources writes factsSources through s's pool, in columns the schema has held since
// before the audit expansion.
func seedFactsSources(t *testing.T, s *Store) factsSources {
	t.Helper()
	src := factsSources{credential: uuid.NewString(), enrollment: uuid.NewString(), request: uuid.NewString()}
	mustExec(t, s.Pool, `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'ada@example.com', 'claimed-service', 'devbox', $2, '{}'::jsonb, now() + interval '30 days')`, src.credential, uuid.NewString())
	mustExec(t, s.Pool, `insert into enrollments (id, kind, runtime_id, operator, session_id, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1, 'pod', 'pod-uid-1', 'ada@example.com', 'sess-1', 'tp-1', $2, now() + interval '1 hour')`, src.enrollment, src.credential)
	mustExec(t, s.Pool, `insert into requests (id, enrollment_id, reason, state, allowed_approver, rules_version, lifetime_seconds, decided_at, decided_by, decision_detail)
		values ($1, $2, $3, 'granted', 'ada@example.com', 'v1', 1800, now(), 'judge:model-1', $4)`, src.request, src.enrollment, signedReason, "the judge quoted "+factsToken)
	mustExec(t, s.Pool, `insert into request_secrets (request_id, name, decision, source) values
		($1, 'ZEBRA_KEY', 'approval', 'aws:zebra'), ($1, 'ALPHA_KEY', 'automatic', 'aws:alpha')`, src.request)
	return src
}

// TestBackfillIncludesRolloutRowsWithTransactionIDs: the previous release appends rows before the
// expansion (NULL facts, NULL xact_id) and goes on appending through the rollout after it (NULL
// facts, its transaction's id) beside this release's writer (facts: the empty object for a token
// login, and an enrollment's), and again after a rotation into a second generation. One pass
// freezes the facts of exactly the seven rows with no facts, under each row's own generation and
// at, whatever its xact_id, and of no row that holds facts, the empty object included: each the
// grant log's join read now, its reason and detail redacted of the credential they hold. It ends
// on an observation that finds none missing in any generation, under the rotation's generation,
// and changes no audit row.
func TestBackfillIncludesRolloutRowsWithTransactionIDs(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t)
	// The pass opens the store's work pool, which emptySchemaStore's cleanup does not close.
	t.Cleanup(s.Close)
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	versions := make(map[int]string, len(migrations))
	for _, migration := range migrations {
		versions[migration.Version] = migration.Name
	}
	closedAt, err := migrationid.ClosedAt(versions)
	if err != nil {
		t.Fatal(err)
	}
	numbered := fstest.MapFS{}
	for _, migration := range migrations {
		if migration.Version <= closedAt {
			numbered["migrations/"+migration.Name] = &fstest.MapFile{Data: []byte(migration.SQL)}
		}
	}
	if err := baseRunnerMigrate(ctx, s, numbered); err != nil {
		t.Fatalf("base runner: %v", err)
	}
	if pass, err := BackfillAuditFacts(ctx, s); !errors.Is(err, ErrAuditBackfillSchema) || pass.Complete() || pass.SchemaDigest != "" {
		t.Fatalf("backfill before the expansion answered %+v, %v; want an unsupported schema with no validated digest", pass, err)
	}
	// The rejected pre-expansion check prepared an integer-version read. The real upgrade
	// widens that column to bigint, so discard only this fixture's cached plans before migrating.
	s.Pool.Reset()
	src := seedFactsSources(t, s)
	appendAsPreviousRelease(t, s.Pool,
		previousRow{kind: "request.created", enrollment: src.enrollment, request: src.request, detail: `{"state":"pending","service":"verified-service"}`},
		previousRow{kind: "grant.used", enrollment: src.enrollment, request: src.request},
		previousRow{kind: "launcher_credential.retired"},
	)
	if err := s.migrateAll(ctx, migrationFiles); err != nil {
		t.Fatalf("apply the expansion: %v", err)
	}
	appendThisRelease := func() {
		t.Helper()
		tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := AppendAudit(ctx, tx, loginEvent("rollout"),
			audit.EnrollmentCreated{EnrollmentID: src.enrollment, Actor: "broker", EnrollmentKind: "pod", RuntimeID: "pod-uid-1"}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	appendAsPreviousRelease(t, s.Pool,
		previousRow{kind: "grant.revoked", enrollment: src.enrollment, request: src.request},
		previousRow{kind: "enrollment.revoked", enrollment: src.enrollment},
	)
	appendThisRelease()
	fresh := uuid.New()
	if rotation, err := RotateAuditGeneration(ctx, s, fresh); err != nil || rotation.Result != Rotated {
		t.Fatalf("rotate to a second generation: %+v, %v", rotation, err)
	}
	appendAsPreviousRelease(t, s.Pool,
		previousRow{kind: "request.cancelled", enrollment: src.enrollment, request: src.request},
		previousRow{kind: "grant.revoked"},
	)
	appendThisRelease()

	var legacy, rollout, empty, withFacts, generations int
	if err := s.Pool.QueryRow(ctx, `select count(*) filter (where facts is null and xact_id is null),
			count(*) filter (where facts is null and xact_id is not null),
			count(*) filter (where facts = '{}'::jsonb),
			count(*) filter (where facts is not null and facts <> '{}'::jsonb),
			count(distinct source_generation) filter (where facts is null)
		from audit`).Scan(&legacy, &rollout, &empty, &withFacts, &generations); err != nil {
		t.Fatal(err)
	}
	if legacy != 3 || rollout != 4 || empty != 2 || withFacts != 2 || generations != 2 {
		t.Fatalf("the audit table holds %d rows with no facts and no xact_id, %d with no facts and an xact_id, %d with the empty object, %d with other facts, and rows with no facts in %d generations; want 3, 4, 2, 2 and 2",
			legacy, rollout, empty, withFacts, generations)
	}
	missing := nullFactsRows(t, s.Pool)
	auditBefore := storedFacts(t, s.Pool)

	pass, err := BackfillAuditFacts(ctx, s)
	if err != nil || !pass.Complete() || pass.Inserted != int64(len(missing)) {
		t.Fatalf("the pass answered %+v, %v; want the %d rows with no facts inserted and none missing after", pass, err, len(missing))
	}
	if pass.Final.ActiveGeneration != fresh {
		t.Errorf("the pass observed generation %s active; want the rotation's %s", pass.Final.ActiveGeneration, fresh)
	}
	frozen := readBackfill(t, s.Pool)
	if got, want := slices.SortedFunc(maps.Keys(frozen), compareBackfillKeys), slices.SortedFunc(maps.Keys(missing), compareBackfillKeys); !slices.Equal(got, want) {
		t.Fatalf("audit_facts_backfill holds the rows %v; want exactly the rows with no facts, each under its own generation: %v", got, want)
	}
	want := lateFacts(t, s.Pool)
	kinds := auditKinds(t, s.Pool)
	for key, at := range missing {
		row := frozen[key]
		if !row.at.Equal(at) {
			t.Errorf("audit row %d's backfilled facts hold at %s; want the row's own %s", key.id, row.at, at)
		}
		checkLateFacts(t, key.id, row.facts, want[key.id])
		if kinds[key.id] == "grant.used" && (strings.Contains(row.facts, factsToken) || !strings.Contains(row.facts, "ship the release with")) {
			t.Errorf("the release's backfilled facts %s; want its reason with the token redacted", row.facts)
		}
	}
	if !maps.EqualFunc(storedFacts(t, s.Pool), auditBefore, func(a, b *string) bool { return deref(a) == deref(b) }) {
		t.Error("the pass changed an audit row's own facts")
	}
}

// compareBackfillKeys orders backfill keys by generation, then id.
func compareBackfillKeys(a, b backfillKey) int {
	return cmp.Or(strings.Compare(a.generation.String(), b.generation.String()), cmp.Compare(a.id, b.id))
}

// TestBackfillFailureKeepsNoPartialBatch: the previous release appends three rows more than one
// batch reads, and a deferred constraint trigger the test installs on its own database refuses the
// second batch at its COMMIT. The pass fails naming that COMMIT, counts the first batch's rows
// alone, has no final observation, and audit_facts_backfill holds the first batch's rows alone,
// the first backfillBatchRows ids, frozen at one time, and none of the second's. With the trigger
// gone a second pass runs while a writer holds an append that took a lower id than two rows
// committed after it: the pass's first batch waits behind a test-held insert of one of those two
// rows, the writer commits meanwhile, and once the batch commits the walk has passed that writer's
// id. The pass still completes, by the fresh observation after its walk, which finds the late row,
// and a second walk, which freezes it in a later batch; it counts the six rows it inserted, and the
// first pass's rows keep their facts and their freeze time.
func TestBackfillFailureKeepsNoPartialBatch(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	mustExec(t, s.Pool, `insert into audit (kind, actor, detail)
		select 'grant.revoked', 'broker', jsonb_build_object('n', n) from generate_series(1, $1::int) n`, backfillBatchRows+3)
	var ids []int64
	if err := s.Pool.QueryRow(ctx, `select array_agg(id order by id) from audit`).Scan(&ids); err != nil || len(ids) != backfillBatchRows+3 {
		t.Fatalf("read the appended rows' ids: %d, %v", len(ids), err)
	}
	firstBatch := ids[:backfillBatchRows]
	mustExec(t, s.Pool, `create function backfill_commit_fails() returns trigger language plpgsql as $$
		begin
			raise exception 'the test refuses the second batch at its COMMIT';
		end $$`)
	mustExec(t, s.Pool, fmt.Sprintf(`create constraint trigger backfill_commit_fails after insert on audit_facts_backfill
		deferrable initially deferred for each row when (new.audit_id > %d) execute function backfill_commit_fails()`, firstBatch[len(firstBatch)-1]))

	failed, err := BackfillAuditFacts(ctx, s)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || !strings.Contains(pgErr.Message, "refuses the second batch") || !strings.Contains(err.Error(), "COMMIT") {
		t.Fatalf("the pass whose second COMMIT fails answered %v; want that COMMIT's refusal", err)
	}
	if failed.Complete() || failed.Final != nil || failed.Inserted != backfillBatchRows {
		t.Errorf("the failed pass answered %+v; want the first batch's %d rows counted and no final observation", failed, backfillBatchRows)
	}
	frozen := readBackfill(t, s.Pool)
	var batchAt time.Time
	var got []int64
	for key, row := range frozen {
		got = append(got, key.id)
		if batchAt.IsZero() {
			batchAt = row.frozenAt
		} else if !row.frozenAt.Equal(batchAt) {
			t.Errorf("the first batch froze row %d at %s and another at %s; want one time", key.id, row.frozenAt, batchAt)
		}
	}
	if slices.Sort(got); !slices.Equal(got, firstBatch) {
		t.Fatalf("after the failed pass audit_facts_backfill holds the facts of %d rows; want the first batch's %d, ids %d to %d, alone",
			len(got), len(firstBatch), firstBatch[0], firstBatch[len(firstBatch)-1])
	}
	mustExec(t, s.Pool, `drop trigger backfill_commit_fails on audit_facts_backfill`)
	mustExec(t, s.Pool, `drop function backfill_commit_fails()`)

	late, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer late.Rollback(ctx)
	appendAsPreviousRelease(t, late, previousRow{kind: "grant.revoked"})
	var lateID int64
	if err := late.QueryRow(ctx, `select max(id) from audit`).Scan(&lateID); err != nil {
		t.Fatal(err)
	}
	appendAsPreviousRelease(t, s.Pool, previousRow{kind: "grant.revoked"}, previousRow{kind: "grant.revoked"})
	var held backfillKey
	var heldAt time.Time
	if err := s.Pool.QueryRow(ctx, `select source_generation, id, at from audit where id > $1 order by id limit 1`, lateID).Scan(&held.generation, &held.id, &heldAt); err != nil {
		t.Fatal(err)
	}
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	mustExec(t, holder, `insert into audit_facts_backfill (source_generation, audit_id, at, facts, frozen_at) values ($1, $2, $3, '{}'::jsonb, now())`,
		held.generation, held.id, heldAt)
	watch := observer(t, s)
	retryTrace := &BackfillTrace{}
	traced := tracedStore(t, s, retryTrace)
	retried := make(chan backfillOutcome, 1)
	go func() {
		pass, err := BackfillAuditFacts(ctx, traced)
		retried <- backfillOutcome{pass, err}
	}()
	waitingBehind(t, watch, holder.Conn().PgConn().PID(), backfillInsert)
	if err := late.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	retry := testwait.Receive(t, "the second pass", retried)
	if retry.err != nil || !retry.pass.Complete() || retry.pass.Inserted != 6 {
		t.Fatalf("the second pass answered %+v, %v; want six rows inserted, the late one among them, and none missing after", retry.pass, retry.err)
	}
	// The late row committed behind the first walk, so only the fresh count after it finds the
	// row, and a second walk drains it.
	if walks, observations := retryTrace.Counts(); walks != 2 || observations != 2 {
		t.Errorf("the second pass took %d walks and %d fresh observations; want two of each, the second walk draining the late row", walks, observations)
	}
	after := readBackfill(t, s.Pool)
	for key, row := range frozen {
		if !after[key].same(row) {
			t.Errorf("row %d's facts became %+v after the second pass; want them as the first pass froze them: %+v", key.id, after[key], row)
		}
	}
	for key := range nullFactsRows(t, s.Pool) {
		if _, ok := after[key]; !ok {
			t.Errorf("audit row %d has no backfilled facts after the second pass", key.id)
		}
	}
	lateRow, heldRow := after[backfillKey{generation: held.generation, id: lateID}], after[held]
	if !lateRow.frozenAt.After(heldRow.frozenAt) {
		t.Errorf("the late row's facts were frozen at %s and the held batch's at %s; want the late row frozen by a later batch", lateRow.frozenAt, heldRow.frozenAt)
	}

	// A named source that no longer exists is not a legitimate empty-facts event.
	missingRequest := uuid.NewString()
	appendAsPreviousRelease(t, s.Pool,
		previousRow{kind: "grant.revoked"},
		previousRow{kind: "request.cancelled", request: missingRequest},
	)
	missingPass, err := BackfillAuditFacts(ctx, s)
	if !errors.Is(err, ErrAuditFactsSourceMissing) || !strings.Contains(err.Error(), missingRequest) ||
		missingPass.Complete() || missingPass.Inserted != 0 {
		t.Fatalf("a missing source answered %+v, %v; want the precise source refusal and no incomplete batch", missingPass, err)
	}
	if final := readBackfill(t, s.Pool); len(final) != len(after) {
		t.Errorf("missing-source failure left %d winners; want the earlier %d winners alone", len(final), len(after))
	}
}

// TestBackfillKeepsWideFactsInSmallerBatches covers the byte-bound cut: a single complete facts
// value can exceed the batch budget. Such a row must be frozen, not dropped or capped, and the
// rows after it must remain reachable by the next batch, which starts after the last candidate
// the cut batch froze, not after the end of its page: with no other writer, the pass completes on
// the fresh count after its first walk (backfill-byte-cut-single-walk).
func TestBackfillKeepsWideFactsInSmallerBatches(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	src := seedFactsSources(t, s)
	reason := strings.Repeat("ordinary caller text ", backfillBatchBytes/len("ordinary caller text ")+1)
	mustExec(t, s.Pool, `update requests set reason = $2 where id = $1`, src.request, reason)
	appendAsPreviousRelease(t, s.Pool,
		previousRow{kind: "request.cancelled", enrollment: src.enrollment, request: src.request},
		previousRow{kind: "grant.revoked", enrollment: src.enrollment, request: src.request},
		previousRow{kind: "enrollment.revoked", enrollment: src.enrollment},
	)
	trace := &BackfillTrace{}
	pass, err := BackfillAuditFacts(ctx, tracedStore(t, s, trace))
	if err != nil || !pass.Complete() || pass.Inserted != 3 {
		t.Fatalf("wide-facts pass answered %+v, %v; want all three complete facts values", pass, err)
	}
	singleWalk(t, "the wide-facts pass", trace)
	frozen := readBackfill(t, s.Pool)
	var wideTimes []time.Time
	for key, row := range frozen {
		var facts audit.Facts
		if err := json.Unmarshal([]byte(row.facts), &facts); err != nil {
			t.Fatal(err)
		}
		switch facts.Reason {
		case reason:
			wideTimes = append(wideTimes, row.frozenAt)
		case "":
			if facts.Session.RuntimeID != "pod-uid-1" {
				t.Errorf("row %d lost its enrollment facts", key.id)
			}
		default:
			t.Errorf("row %d lost or changed part of its wide reason", key.id)
		}
	}
	if len(frozen) != 3 || len(wideTimes) != 2 {
		t.Fatalf("got %d winners and %d full wide reasons; want 3 and 2", len(frozen), len(wideTimes))
	}
	if wideTimes[0].Equal(wideTimes[1]) {
		t.Error("both oversized facts values used one batch; want the byte bound to split them without a row-size cap")
	}
}

// TestBackfillWalksPastAPageOfWinners: an earlier pass froze the facts of every audit row in the
// first full page, and three rows with no facts follow it. A page with no candidate is no end of
// the walk: the pass freezes the three in its first walk and completes on the fresh count after
// it, inserting three and keeping every earlier winner's facts and freeze time.
func TestBackfillWalksPastAPageOfWinners(t *testing.T) {
	ctx := testwait.Context(t)
	s := expandedStore(t)
	appendAsPreviousRelease(t, s.Pool, slices.Repeat([]previousRow{{kind: "grant.revoked"}}, backfillBatchRows)...)
	mustExec(t, s.Pool, `insert into audit_facts_backfill (source_generation, audit_id, at, facts, frozen_at)
		select source_generation, id, at, '{"state": "frozen by an earlier pass"}'::jsonb, '2001-02-03T04:05:06Z' from audit where facts is null`)
	var pageEnd int64
	if err := s.Pool.QueryRow(ctx, `select max(id) from audit`).Scan(&pageEnd); err != nil {
		t.Fatal(err)
	}
	earlier := readBackfill(t, s.Pool)
	if len(earlier) != backfillBatchRows {
		t.Fatalf("the fixture froze %d earlier winners; want one full page of %d", len(earlier), backfillBatchRows)
	}
	appendAsPreviousRelease(t, s.Pool, previousRow{kind: "grant.revoked"}, previousRow{kind: "enrollment.revoked"}, previousRow{kind: "launcher_credential.retired"})
	var page, missing int
	if err := s.Pool.QueryRow(ctx, `select count(*) filter (where id <= $1), count(*) filter (where id > $1 and facts is null) from audit`, pageEnd).Scan(&page, &missing); err != nil || page != backfillBatchRows || missing != 3 {
		t.Fatalf("the fixture holds %d rows up to id %d and %d with no facts after it, %v; want one full page of %d and 3", page, pageEnd, missing, err, backfillBatchRows)
	}

	trace := &BackfillTrace{}
	pass, err := BackfillAuditFacts(ctx, tracedStore(t, s, trace))
	if err != nil || !pass.Complete() || pass.Inserted != 3 {
		t.Fatalf("the pass answered %+v, %v; want the three rows after the page inserted and none missing", pass, err)
	}
	singleWalk(t, "the pass past a page of winners", trace)
	after := readBackfill(t, s.Pool)
	if len(after) != len(earlier)+3 {
		t.Errorf("audit_facts_backfill holds %d rows; want the %d earlier winners and the three new ones", len(after), len(earlier))
	}
	for key, row := range earlier {
		if !after[key].same(row) {
			t.Errorf("the earlier winner of row %d became %+v; want it as it was: %+v", key.id, after[key], row)
		}
	}
}
