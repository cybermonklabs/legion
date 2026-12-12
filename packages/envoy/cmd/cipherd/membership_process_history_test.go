//go:build hotreadsprocess

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// membershipCommitThrough brings the empty database db connects to through migration through, as
// a broker of that release left it, and answers the whole migration set of the retained source
// tree, in version order. In one transaction under the migration key it runs each file of
// source's internal/cipher/store/migrations up to through with the runner's own Exec and, once
// the file has run, records it in the base runner's integer broker_schema_migrations under the
// identity the runner records (pgmigrate.Record). That is the committed history of
// internal/cipher/store's baseRunnerMigrate and the requests package's migrateThrough, which the
// head runner accepts and goes on from.
func membershipCommitThrough(t *testing.T, db *pgx.Conn, source string, through int) []pgmigrate.Migration {
	t.Helper()
	ctx := t.Context()
	migrations, err := pgmigrate.LoadBuilt(os.DirFS(filepath.Join(source, "internal/cipher/store")), "migrations")
	if err != nil {
		t.Fatal("UNKNOWN: load the retained migration set: ", err)
	}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if err := advisory.Xact(ctx, tx, advisory.Migrate()); err != nil {
			return err
		}
		if err := pgmigrate.Pin(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `create table broker_schema_migrations (version integer primary key, applied_at timestamptz not null default now(), `+pgmigrate.IdentityColumns+`)`); err != nil {
			return err
		}
		for _, migration := range migrations {
			if migration.Version > through {
				break
			}
			if err := pgmigrate.Exec(ctx, tx, migration, nil); err != nil {
				return err
			}
			if err := pgmigrate.Record(ctx, tx, "broker_schema_migrations", migration); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("UNKNOWN: commit the retained migrations through %04d (SQLSTATE=%s)", through, membershipSQLState(err))
	}
	return migrations
}

// membershipHistorySources reads, as one JSON object, the rows migration 0026 reads and writes
// and the version table. A record keeps every column but its signed body. withMembership adds the
// anchors and the active entries, which exist only once the head files ran.
func membershipHistorySources(t *testing.T, db *pgx.Conn, withMembership bool) json.RawMessage {
	t.Helper()
	parts := `'enrollments',(select jsonb_agg(to_jsonb(e) order by e.id) from enrollments e),
 'grants',(select jsonb_agg(to_jsonb(g) order by g.id) from grants g),
 'records',(select jsonb_agg(jsonb_build_object('id',c.id,'kind',c.kind,'approver',c.approver,'enrollment_id',c.enrollment_id,'expires_at',c.expires_at,'created_at',c.created_at) order by c.id) from credential_requests c),
 'requests',(select jsonb_agg(to_jsonb(q) order by q.id) from requests q),
 'events',(select jsonb_agg(to_jsonb(v) order by v.record_id,v.event) from credential_request_events v),
 'audit',(select jsonb_agg(to_jsonb(a) order by a.id) from audit a),
 'versions',(select jsonb_agg(jsonb_build_object('version',version,'name',name,'checksum',checksum,'applied_checksum',applied_checksum) order by version) from broker_schema_migrations)`
	if withMembership {
		parts += `,
 'anchors',(select jsonb_agg(to_jsonb(m) order by m.record_id) from pending_memberships m),
 'entries',(select jsonb_agg(to_jsonb(n) order by n.record_id) from pending_membership_entries n)`
	}
	var raw json.RawMessage
	if err := db.QueryRow(t.Context(), `select jsonb_build_object(`+parts+`)`).Scan(&raw); err != nil {
		t.Fatalf("UNKNOWN: read the history's sources (SQLSTATE=%s)", membershipSQLState(err))
	}
	return raw
}

// A missing row is a failed coverage assertion, not a failed database query.
// Keep every other query failure separate so it cannot catch an omission control.
type membershipHistoryQueries struct {
	pgmigrate.Querier
	errors []string
}

func (q *membershipHistoryQueries) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return membershipHistoryRow{Row: q.Querier.QueryRow(ctx, sql, args...), queries: q}
}

type membershipHistoryRow struct {
	pgx.Row
	queries *membershipHistoryQueries
}

func (r membershipHistoryRow) Scan(dest ...any) error {
	err := r.Row.Scan(dest...)
	r.queries.record(err)
	return err
}

func (q *membershipHistoryQueries) record(err error) {
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		q.errors = append(q.errors, membershipSQLState(err))
	}
}

func (q *membershipHistoryQueries) holds(ctx context.Context, sql string, args ...any) bool {
	var ok *bool
	return q.QueryRow(ctx, sql, args...).Scan(&ok) == nil && ok != nil && *ok
}

// recorded requires exactly the retained files' recorded identities and applied
// text, not merely a version set the runner would accept.
func (q *membershipHistoryQueries) recorded(ctx context.Context, migrations []pgmigrate.Migration) bool {
	got, err := pgmigrate.ReadRecorded(ctx, q.Querier, "broker_schema_migrations")
	q.record(err)
	if err != nil || len(got) != len(migrations) {
		return false
	}
	for i, row := range got {
		migration := migrations[i]
		if row.Unnamed || row.Version != migration.Version || row.Identity != migration.RecordedIdentity() || row.Applied != migration.Checksum {
			return false
		}
	}
	return true
}

type membershipHistoryCoverage struct {
	Records          int64 `json:"records"`
	Anchors          int64 `json:"anchors"`
	Entries          int64 `json:"entries"`
	Missing          int64 `json:"missing_anchors"`
	CancelledMissing bool  `json:"cancelled_record_missing_anchor"`
}

func (e *membershipEvidence) judgeMigrationTwentySix(t testing.TB, a membershipAttempt, checks map[string]bool, coverage membershipHistoryCoverage, queryErrors []string, output string, observed map[string]any) {
	t.Helper()
	// Keep unclassified output in the evidence. It cannot certify success or a
	// control catch, but a joined native error still leaves a known head failure.
	unexpected := 0
	for _, line := range strings.Split(output, "\n") {
		if line != "" && !strings.HasPrefix(line, "migrate: pending membership ") && line != "migrate: all migrations applied" {
			unexpected++
		}
	}
	observed["attempt"], observed["checks"], observed["coverage"] = a, checks, coverage
	observed["query_errors"], observed["unexpected_output_lines"] = queryErrors, unexpected
	const row = "history/migration_0026"
	knownHeadFailure := e.label == "head" && a.Exit == 1 && len(a.NativeErrors) == 1 && membershipPhaseError.MatchString(a.NativeErrors[0])
	if len(queryErrors) != 0 || !a.ReadbackValid || !membershipReadbackValid(a) || unexpected != 0 && !knownHeadFailure {
		e.unknown(t, row, observed)
		return
	}
	unrelated := len(checks) == 11 && checks["every_file_recorded"] && checks["vm_retired"] &&
		checks["grant_revoked"] && checks["request_cancelled"] && checks["cancelled_event"] &&
		checks["audit"] && checks["session_unchanged"] && checks["indexes_valid"]
	ok := unrelated && checks["ready"] && checks["anchors_match_sources"] && checks["cancelled_record_anchored"]
	// This history has one source record. Reconciliation counts are the native
	// failed snapshot, not the generation's last committed reconciliation counts.
	// Reaching its source count with no anchors isolates the missing-anchor return
	// without treating the native error's human-readable wording as a protocol.
	prefix := "migrate: pending membership "
	omitted := unrelated && !checks["ready"] && !checks["anchors_match_sources"] && !checks["cancelled_record_anchored"] &&
		coverage == (membershipHistoryCoverage{Records: 1, Missing: 1, CancelledMissing: true}) &&
		a.Exit == 1 && a.DurationSeconds <= 1800 &&
		a.Progress.SeedInstalled && a.Progress.SeedComplete && a.Progress.Tracking &&
		a.Progress.Seeded == 0 && a.Progress.Backfilled == 0 && a.Progress.Uncomputed == 0 &&
		!a.Progress.Reconciled && !a.Progress.Ready && a.Progress.Stage == "reconciliation" &&
		a.Readback[1] == prefix+"seed installed=true rows=0 complete=true" &&
		a.Readback[2] == prefix+"tracking active=true" &&
		a.Readback[3] == prefix+"backfill rows=0 uncomputed=0" &&
		a.Readback[4] == prefix+"reconciliation passed=false anchors=0 records=1" &&
		a.Readback[5] == prefix+"completion ready=false" &&
		a.Readback[6] == prefix+"failing_stage=reconciliation" &&
		len(a.NativeErrors) == 1 && membershipPhaseError.MatchString(a.NativeErrors[0]) &&
		strings.HasPrefix(a.NativeErrors[0], prefix+"reconciliation: ")
	if e.label != "head" && !ok && !omitted {
		e.unknown(t, row, observed)
		return
	}
	e.judge(t, row, ok, observed)
}

// migrationTwentySixHistory judges history/migration_0026: migration 0026 where it ran. Its file
// sorts before every membership file, so it ran before the membership relations, triggers and
// initialization existed, and it never runs after the cutover: the kind check it narrows refuses
// every vm enrollment it retires. So it runs on a database of its own, which the retained source's
// real files bring to 0025 and record as a runner records them (membershipCommitThrough). That
// database holds what 0026 changes: a live vm enrollment, a live grant under it and a pending
// request linked to its immutable record, due an hour ahead on the database's clock, beside a live
// session enrollment that 0026 leaves as it was. This label's own bin/broker migrate then applies
// 0026, every later file and the membership initialization, as the login every other migrate of
// this driver uses and under the same 1,800-second whole-command end. Each of 0026's effects is
// read on its own, then readiness, index validity and every record's anchor. A request cancelled
// before its deadline is on no list, so only its record's computed, empty anchor shows that the
// initialization reached the record.
func (s *membershipSuite) migrationTwentySixHistory(t *testing.T) {
	ctx := t.Context()
	// The reason 0026 writes on each request it cancels, in its decision, its audit row and its
	// record's cancelled event.
	const reason = "the requesting enrollment ended: the broker no longer enrols a VM"
	dsn := testdb.DatabaseOn(t, s.admin, "", "membership_history")
	db := membershipConnect(t, dsn)
	migrations := membershipCommitThrough(t, db, s.e.manifest.Source, 25)
	through := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version > 25 })
	queries := &membershipHistoryQueries{Querier: db}
	// recorded reports whether the version table holds exactly the set's first n files, in order,
	// each under the identity the runner records and the checksum of its text.
	recorded := func(n int) bool {
		t.Helper()
		return queries.recorded(ctx, migrations[:n])
	}
	holds := func(sql string, args ...any) bool {
		t.Helper()
		return queries.holds(ctx, sql, args...)
	}

	// These are rows a broker at 0025 wrote, in that release's columns. The vm's thumbprint is that
	// of the key that signed its record's request. The record comes before the request that links
	// it, the order Create writes them in. The grant is under a request of its own, decided at
	// once, which links no record.
	var deadline time.Time
	if err := db.QueryRow(ctx, `select date_trunc('second',clock_timestamp()+interval '1 hour')`).Scan(&deadline); err != nil {
		t.Fatal("UNKNOWN: read the history database's clock")
	}
	key := proofKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal("UNKNOWN: thumbprint the vm's key")
	}
	signed, err := record.Sign(key, "https://broker.example", record.SecretDetails([]string{"DEEL_API_KEY"}, nil), "asked from a vm", "", nil, time.Now())
	if err != nil {
		t.Fatal("UNKNOWN: sign the vm's request")
	}
	body := record.Body{Request: signed, Approver: ada, Enrollment: record.Enrollment{Kind: "vm", RuntimeID: "vm-1"}, RulesVersion: "rules-v1", ExpiresAt: deadline.UTC()}
	recordID := body.ID()
	credential, vm, session, request, granted, grant := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		for _, write := range []struct {
			sql  string
			args []any
		}{
			{`insert into launcher_credentials(id,service,host,key_thumbprint,public_jwk,subject,expires_at)
 values($1,'example-fleet','example-project/example-zone-a/example-vm-1','tp-launcher','{}'::jsonb,
  'example-fleet@example-project.iam.gserviceaccount.com@example-project/example-zone-a/1',now()+interval '1 day')`, []any{credential}},
			{`insert into enrollments(id,kind,runtime_id,thumbprint,launcher_credential_id,lease_expires_at)values($1,'vm','vm-1',$2,$3,now()+interval '1 hour')`, []any{vm, thumbprint, credential}},
			{`insert into enrollments(id,kind,runtime_id,thumbprint,launcher_credential_id,lease_expires_at)values($1,'session','session-1','tp-session',$2,now()+interval '1 hour')`, []any{session, credential}},
			{`insert into credential_requests(id,body,kind,approver,enrollment_id,expires_at)values($1,$2,'agent_secret',$3,$4,$5)`, []any{recordID, body.Canonical(), ada, vm, deadline}},
			{`insert into requests(id,enrollment_id,reason,state,allowed_approver,rules_version,pending_expires_at,record_id)values($1,$2,'asked from a vm','pending',$3,'rules-v1',$4,$5)`, []any{request, vm, ada, deadline, recordID}},
			{`insert into requests(id,enrollment_id,reason,state,rules_version,decided_at)values($1,$2,'granted to a vm','granted','rules-v1',now())`, []any{granted, vm}},
			{`insert into grants(id,request_id,enrollment_id,expires_at)values($1,$2,$3,now()+interval '1 hour')`, []any{grant, granted, vm}},
		} {
			if _, err := tx.Exec(ctx, write.sql, write.args...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("UNKNOWN: write the rows of a broker at 0025 (SQLSTATE=%s)", membershipSQLState(err))
	}
	// Each head and control image the driver builds applies the stand-in later grant file, which
	// reads this table, as every template of the driver holds it.
	membershipSQL(t, db, `create table membership_process_roles(role_name name primary key)`)
	if !recorded(through) || !holds(`select exists(select 1 from enrollments where id=$1 and kind='vm' and revoked_at is null)
 and exists(select 1 from grants where id=$2 and enrollment_id=$1 and revoked_at is null and expires_at>now())
 and exists(select 1 from requests where id=$3 and enrollment_id=$1 and state='pending' and record_id=$4 and pending_expires_at>now() and decided_at is null)
 and exists(select 1 from credential_requests where id=$4 and enrollment_id=$1) and (select count(*) from credential_requests)=1
 and exists(select 1 from enrollments where id=$5 and kind='session' and revoked_at is null)
 and not exists(select 1 from credential_request_events) and not exists(select 1 from audit)
 and to_regclass('pending_memberships') is null`, vm, grant, request, recordID, session) {
		t.Fatal("UNKNOWN: the history database at 0025 does not hold 0026's inputs under the committed history of the files through 0025")
	}
	var control string
	if err := db.QueryRow(ctx, `select to_jsonb(e)::text from enrollments e where id=$1`, session).Scan(&control); err != nil {
		t.Fatal("UNKNOWN: read the session control")
	}
	before := membershipHistorySources(t, db, false)

	running := membershipStartMigrate(t, s.inputs, dsn, "membership-history-0026", nil)
	a := running.finish(t, db)
	var coverage membershipHistoryCoverage
	_ = queries.QueryRow(ctx, `select
 (select count(*) from credential_requests),
 (select count(*) from pending_memberships),
 (select count(*) from pending_membership_entries),
 (select count(*) from credential_requests c left join pending_memberships a on a.record_id=c.id where a.record_id is null),
 exists(select 1 from credential_requests c where c.id=$1 and not exists(select 1 from pending_memberships a where a.record_id=c.id))`,
		recordID).Scan(&coverage.Records, &coverage.Anchors, &coverage.Entries, &coverage.Missing, &coverage.CancelledMissing)
	checks := map[string]bool{
		"every_file_recorded": recorded(len(migrations)),
		"vm_retired":          holds(`select kind='session' and revoked_at is not null from enrollments where id=$1`, vm),
		"grant_revoked":       holds(`select revoked_at is not null and revoked_by='broker' from grants where id=$1`, grant),
		"request_cancelled": holds(`select state='cancelled' and decided_at<pending_expires_at and decided_by='broker' and decision_detail=$2 and pending_expires_at=$3 and record_id=$4
 from requests where id=$1`, request, reason, deadline, recordID),
		"cancelled_event": holds(`select count(*)=1 and bool_and(record_id=$1 and event='cancelled' and actor='broker' and detail=$2 and login is null) from credential_request_events`, recordID, reason),
		"audit": holds(`select count(*)=2
 and count(*) filter(where kind='request.cancelled' and enrollment_id=$1 and request_id=$2 and actor='broker' and detail=jsonb_build_object('reason',$3::text))=1
 and count(*) filter(where kind='enrollment.revoked' and enrollment_id=$1 and request_id is null and actor='broker' and detail=jsonb_build_object('reason','the broker no longer enrols a VM'))=1
 from audit`, vm, request, reason),
		"session_unchanged":     holds(`select to_jsonb(e) @> $2::jsonb from enrollments e where id=$1`, session, control),
		"ready":                 a.Exit == 0 && a.ReadbackValid && a.DurationSeconds <= 1800 && a.Progress.complete(),
		"indexes_valid":         membershipIndexValidity(t, queries),
		"anchors_match_sources": membershipLists(t, queries),
		"cancelled_record_anchored": holds(`select a.computed and coalesce(isempty(a.stored_pending),true) and coalesce(isempty(a.pending),true) and coalesce(isempty(a.expired),true)
 and not exists(select 1 from pending_membership_entries e where e.record_id=a.record_id)
 from pending_memberships a where a.record_id=$1`, recordID),
	}
	s.e.judgeMigrationTwentySix(t, a, checks, coverage, queries.errors, running.p.Output.String(), map[string]any{
		"migrated_through": migrations[through-1].Name, "record_id": recordID, "deadline": deadline,
		"before": before, "after": membershipHistorySources(t, db, true)})
}

// Expected producer failures still write their real terminal summary. Capture
// Errorf without failing the regression that checks that refusal.
type membershipHistoryResult struct {
	testing.TB
	errors []string
}

func (r *membershipHistoryResult) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

type membershipHistoryErrorRow struct{ err error }

func (r membershipHistoryErrorRow) Scan(...any) error { return r.err }

type membershipHistoryCase struct {
	label          string
	attempt        membershipAttempt
	report         store.PendingMembershipReport
	checks         map[string]bool
	coverage       membershipHistoryCoverage
	native         string
	queryError     error
	queryErrors    []string
	wantUnexpected int
	editOutput     func(string) string
}

func membershipHistoryOmissionCase() membershipHistoryCase {
	return membershipHistoryCase{
		label: "historical-0026-omission",
		attempt: membershipAttempt{
			Exit: 1, DurationSeconds: 1,
			Progress: membershipProgress{
				Generation: 2, SeedInstalled: true, SeedComplete: true,
				Tracking: true, Stage: "reconciliation",
			},
		},
		report: store.PendingMembershipReport{
			Generation: 2, SeedTriggerInstalled: true, SeedComplete: true,
			TrackingActive: true, ReconciledRecords: 1, FailingStage: "reconciliation",
		},
		checks: map[string]bool{
			"every_file_recorded": true, "vm_retired": true, "grant_revoked": true,
			"request_cancelled": true, "cancelled_event": true, "audit": true,
			"session_unchanged": true, "indexes_valid": true, "ready": false,
			"anchors_match_sources": false, "cancelled_record_anchored": false,
		},
		coverage: membershipHistoryCoverage{Records: 1, Missing: 1, CancelledMissing: true},
		// The wording is deliberately not the product's missing-anchor message.
		// Cause comes from the report and independent coverage, not error prose.
		native: "migrate: pending membership reconciliation: the source record was omitted\n",
	}
}

func (c *membershipHistoryCase) success() {
	c.attempt.Exit = 0
	c.attempt.Progress = membershipProgress{
		Generation: 2, SeedInstalled: true, Seeded: 1, SeedComplete: true,
		Tracking: true, Backfilled: 1, Reconciled: true, Anchors: 1, Records: 1, Ready: true,
	}
	c.report = store.PendingMembershipReport{
		Generation: 2, SeedTriggerInstalled: true, SeededRows: 1, SeedComplete: true,
		TrackingActive: true, BackfilledRows: 1, Reconciled: true,
		ReconciledAnchors: 1, ReconciledRecords: 1, Ready: true,
	}
	for name := range c.checks {
		c.checks[name] = true
	}
	c.coverage = membershipHistoryCoverage{Records: 1, Anchors: 1}
	c.native = ""
}

func membershipAssertHistoryVerdict(t *testing.T, c membershipHistoryCase, rowVerdict, summaryVerdict, control string) {
	t.Helper()
	var output bytes.Buffer
	if c.attempt.Exit == 0 {
		output.WriteString("migrate: all migrations applied\n")
	}
	c.report.Write(&output)
	output.WriteString(c.native)
	text := output.String()
	if c.editOutput != nil {
		text = c.editOutput(text)
	}
	c.attempt.Readback, c.attempt.NativeErrors = membershipCollectReadback(text)
	c.attempt.ReadbackValid = membershipReadbackValid(c.attempt)
	queries := &membershipHistoryQueries{errors: slices.Clone(c.queryErrors)}
	if c.queryError != nil {
		// Exercise the same Scan error handling as the actual coverage queries.
		row := membershipHistoryRow{Row: membershipHistoryErrorRow{c.queryError}, queries: queries}
		var anchored bool
		if err := row.Scan(&anchored); err == nil {
			t.Fatal("the coverage query did not return its supplied error")
		}
		c.checks["cancelled_record_anchored"] = anchored
	}
	path := filepath.Join(t.TempDir(), "evidence.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	e := &membershipEvidence{
		file: file, label: c.label, seen: map[string]string{}, completed: true, started: time.Now(),
		required: []string{"history/migration_0026"},
	}
	if c.label != "head" {
		e.manifest.MustFail = slices.Clone(e.required)
	}
	e.judgeMigrationTwentySix(t, c.attempt, c.checks, c.coverage, queries.errors, text, map[string]any{})
	result := &membershipHistoryResult{TB: t}
	e.finish(result)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("want one history row and one summary, got %s", raw)
	}
	row, summary := membershipEvidenceRow(t, lines[0]), membershipEvidenceRow(t, lines[1])
	observed := row["observed"].(map[string]any)
	if observed["unexpected_output_lines"] != float64(c.wantUnexpected) {
		t.Fatalf("unexpected-output evidence does not match the supplied failure: %s", raw)
	}
	queryErrors, _ := observed["query_errors"].([]any)
	if len(queryErrors) != len(queries.errors) {
		t.Fatalf("query-error evidence was lost: %s", raw)
	}
	if row["verdict"] != rowVerdict || summary["verdict"] != summaryVerdict || summary["control"] != control {
		t.Fatalf("want row=%s summary=%s control=%s; got %s", rowVerdict, summaryVerdict, control, raw)
	}
	failed, _ := summary["failed"].([]any)
	if (rowVerdict == "FAIL") != (len(failed) == 1 && failed[0] == "history/migration_0026") {
		t.Fatalf("failed assertions do not match the causal verdict: %s", raw)
	}
	if (summaryVerdict != "PASS") != (len(result.errors) == 1) {
		t.Fatalf("terminal test failure does not match the summary: %v; %s", result.errors, raw)
	}
}

func TestMembershipHistoryRequiresTheOmissionCause(t *testing.T) {
	t.Parallel()
	nativeBackfillFailure := func(c *membershipHistoryCase) {
		c.attempt.Progress.Stage = "backfill"
		c.attempt.Progress.Seeded = 1
		c.attempt.Progress.Uncomputed = 1
		c.report.SeededRows = 1
		c.report.UncomputedRows = 1
		c.report.ReconciledRecords = 0
		c.report.FailingStage = "backfill"
		c.coverage = membershipHistoryCoverage{Records: 1, Anchors: 1}
		c.native = "migrate: pending membership backfill: synthetic derivation failure\n"
	}
	joinedNativeFailure := func(c *membershipHistoryCase) {
		nativeBackfillFailure(c)
		c.native = fmt.Sprintln(errors.Join(errors.New(strings.TrimSuffix(c.native, "\n")), context.Canceled))
		c.wantUnexpected = 1
	}
	for _, tc := range []struct {
		name                  string
		change                func(*membershipHistoryCase)
		row, summary, control string
	}{
		{"genuine_omission", func(c *membershipHistoryCase) {}, "FAIL", "FAIL", "CAUGHT"},
		{"absent_anchor_is_not_query_failure", func(c *membershipHistoryCase) { c.queryError = pgx.ErrNoRows }, "FAIL", "FAIL", "CAUGHT"},
		{"wrapped_absent_anchor", func(c *membershipHistoryCase) { c.queryError = fmt.Errorf("anchor: %w", pgx.ErrNoRows) }, "FAIL", "FAIL", "CAUGHT"},
		{"head_success", func(c *membershipHistoryCase) { c.label = "head"; c.success() }, "PASS", "PASS", "not-a-control"},
		{"head_omission", func(c *membershipHistoryCase) { c.label = "head" }, "FAIL", "FAIL", "not-a-control"},
		{"head_native_backfill_failure", func(c *membershipHistoryCase) {
			nativeBackfillFailure(c)
			c.label = "head"
		}, "FAIL", "FAIL", "not-a-control"},
		{"control_native_backfill_failure", nativeBackfillFailure, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"head_native_failure_with_joined_error", func(c *membershipHistoryCase) {
			joinedNativeFailure(c)
			c.label = "head"
		}, "FAIL", "FAIL", "not-a-control"},
		{"control_native_failure_with_joined_error", joinedNativeFailure, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"head_success_with_unexpected_output", func(c *membershipHistoryCase) {
			c.success()
			c.label = "head"
			c.native = fmt.Sprintln(context.Canceled)
			c.wantUnexpected = 1
		}, "UNKNOWN", "UNKNOWN", "not-a-control"},
		{"head_malformed_report_with_joined_error", func(c *membershipHistoryCase) {
			joinedNativeFailure(c)
			c.label = "head"
			c.editOutput = func(text string) string { return strings.Replace(text, "generation=2", "generation=invalid", 1) }
		}, "UNKNOWN", "UNKNOWN", "not-a-control"},
		{"head_missing_report_with_joined_error", func(c *membershipHistoryCase) {
			joinedNativeFailure(c)
			c.label = "head"
			c.editOutput = func(string) string { return c.native }
		}, "UNKNOWN", "UNKNOWN", "not-a-control"},
		{"surviving_control", func(c *membershipHistoryCase) { c.success() }, "PASS", "UNKNOWN", "UNJUDGED"},
		{"wrong_exit", func(c *membershipHistoryCase) { c.attempt.Exit = 2 }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"crash", func(c *membershipHistoryCase) { c.attempt.Exit = -1 }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"false_native_success", func(c *membershipHistoryCase) { c.attempt.Exit = 0 }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"late_omission", func(c *membershipHistoryCase) { c.attempt.DurationSeconds = 1801 }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"wrong_generation", func(c *membershipHistoryCase) { c.report.Generation++ }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"wrong_native_stage", func(c *membershipHistoryCase) { c.native = "migrate: pending membership backfill: unrelated failure\n" }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"wrong_report_stage", func(c *membershipHistoryCase) { c.report.FailingStage = "index_validity" }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"wrong_committed_stage", func(c *membershipHistoryCase) { c.attempt.Progress.Stage = "backfill" }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"reconciliation_query_failed_before_source_count", func(c *membershipHistoryCase) { c.report.ReconciledRecords = 0 }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"anchor_reconciliation_failure", func(c *membershipHistoryCase) { c.report.ReconciledAnchors = 1; c.report.ReconciledRecords = 0 }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"unexpected_source_count", func(c *membershipHistoryCase) { c.report.ReconciledRecords = 2 }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"reconciliation_passed", func(c *membershipHistoryCase) { c.report.Reconciled = true }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"seed_incomplete", func(c *membershipHistoryCase) { c.report.SeedComplete = false }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"tracking_inactive", func(c *membershipHistoryCase) { c.report.TrackingActive = false }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"uncomputed_unknown", func(c *membershipHistoryCase) { c.report.UncomputedRows = -1 }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"committed_incomplete_seed", func(c *membershipHistoryCase) { c.attempt.Progress.SeedComplete = false }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"committed_ready", func(c *membershipHistoryCase) { c.attempt.Progress.Ready = true }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"missing_native_error", func(c *membershipHistoryCase) { c.native = "" }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"extra_phase_error", func(c *membershipHistoryCase) {
			c.native += "migrate: pending membership reconciliation: another failure\n"
		}, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"extra_command_error", func(c *membershipHistoryCase) {
			c.native += "migrate: runner release failed\n"
			c.wantUnexpected = 1
		}, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"joined_error_continuation", func(c *membershipHistoryCase) {
			c.native += "context deadline exceeded\n"
			c.wantUnexpected = 1
		}, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"coverage_query_failed", func(c *membershipHistoryCase) { c.queryError = errors.New("coverage query failed") }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"missing_source", func(c *membershipHistoryCase) { c.coverage.Records = 0 }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"unexpected_anchor", func(c *membershipHistoryCase) { c.coverage.Anchors = 1 }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"unrelated_active_entry", func(c *membershipHistoryCase) { c.coverage.Entries = 1 }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"no_missing_coverage", func(c *membershipHistoryCase) { c.coverage.Missing = 0 }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"cancelled_anchor_present", func(c *membershipHistoryCase) { c.coverage.CancelledMissing = false }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
		{"unrelated_assertion_without_omission", func(c *membershipHistoryCase) { c.success(); c.checks["audit"] = false }, "UNKNOWN", "UNKNOWN", "UNJUDGED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := membershipHistoryOmissionCase()
			tc.change(&c)
			membershipAssertHistoryVerdict(t, c, tc.row, tc.summary, tc.control)
		})
	}
	for _, check := range []string{"every_file_recorded", "vm_retired", "grant_revoked", "request_cancelled", "cancelled_event", "audit", "session_unchanged", "indexes_valid"} {
		t.Run("unrelated_failure/"+check, func(t *testing.T) {
			c := membershipHistoryOmissionCase()
			c.checks[check] = false
			membershipAssertHistoryVerdict(t, c, "UNKNOWN", "UNKNOWN", "UNJUDGED")
		})
		t.Run("head_assertion_failure/"+check, func(t *testing.T) {
			c := membershipHistoryOmissionCase()
			c.label = "head"
			c.success()
			c.checks[check] = false
			membershipAssertHistoryVerdict(t, c, "FAIL", "FAIL", "not-a-control")
		})
	}
}

func TestMembershipHistoryNullablePredicatesRemainAssertions(t *testing.T) {
	t.Parallel()
	db := membershipConnect(t, storetest.DatabaseURL(t))
	for _, predicate := range []struct {
		name, sql  string
		holds      bool
		queryError bool
	}{
		{"true", "select true", true, false},
		{"false", "select false", false, false},
		{"sql_null", "select null::boolean", false, false},
		{"no_rows", "select true where false", false, false},
		{"query_error", "select 1/0 > 0", false, true},
	} {
		t.Run(predicate.name, func(t *testing.T) {
			for _, label := range []string{"head", "control"} {
				t.Run(label, func(t *testing.T) {
					queries := &membershipHistoryQueries{Querier: db}
					held := queries.holds(t.Context(), predicate.sql)
					if held != predicate.holds || (len(queries.errors) != 0) != predicate.queryError {
						t.Fatalf("predicate held=%t query_errors=%v, want held=%t query_error=%t", held, queries.errors, predicate.holds, predicate.queryError)
					}
					c := membershipHistoryOmissionCase()
					row, summary, control := "UNKNOWN", "UNKNOWN", "UNJUDGED"
					if label == "head" {
						c.label = "head"
						c.success()
						control = "not-a-control"
						if !predicate.queryError {
							row, summary = "FAIL", "FAIL"
							if held {
								row, summary = "PASS", "PASS"
							}
						}
					} else if held && !predicate.queryError {
						row, summary, control = "FAIL", "FAIL", "CAUGHT"
					}
					c.checks["grant_revoked"] = held
					c.queryErrors = queries.errors
					membershipAssertHistoryVerdict(t, c, row, summary, control)
				})
			}
		})
	}
}

func TestMembershipHistoryNullableIdentitiesRemainAssertions(t *testing.T) {
	t.Parallel()
	db := membershipConnect(t, storetest.DatabaseURL(t))
	membershipSQL(t, db, `create table broker_schema_migrations(version integer primary key, `+pgmigrate.IdentityColumns+`)`)
	migrations := []pgmigrate.Migration{
		{Version: 1, Name: "0001_history.up.sql", SQL: "select 1", Checksum: membershipTextDigest("select 1")},
		{
			Version: 2, Name: "0002_edited_history.up.sql", SQL: "select 2", Checksum: membershipTextDigest("select 2"),
			Replaces: []pgmigrate.Identity{{Name: "0002_original_history.up.sql", Checksum: membershipTextDigest("select 0")}},
		},
	}
	for _, identity := range []struct {
		name, change string
		matches      bool
		queryError   bool
	}{
		{"matching", "", true, false},
		{"null_name", "update broker_schema_migrations set name=null where version=2", false, false},
		{"null_checksum", "update broker_schema_migrations set checksum=null where version=2", false, false},
		{"null_applied_checksum", "update broker_schema_migrations set applied_checksum=null where version=2", false, false},
		{"wrong_name", "update broker_schema_migrations set name='other.up.sql' where version=2", false, false},
		{"wrong_checksum", "update broker_schema_migrations set checksum='other-checksum' where version=2", false, false},
		{"wrong_applied_checksum", "update broker_schema_migrations set applied_checksum='other-applied-checksum' where version=2", false, false},
		{"wrong_version", "update broker_schema_migrations set version=3 where version=2", false, false},
		{"missing_record", "delete from broker_schema_migrations where version=2", false, false},
		{"extra_record", "insert into broker_schema_migrations(version)values(3)", false, false},
		{"query_error", "alter table broker_schema_migrations rename column version to unavailable_version", false, true},
	} {
		t.Run(identity.name, func(t *testing.T) {
			tx, err := db.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := testdb.DropContext(t)
				defer cancel()
				_ = tx.Rollback(ctx)
			})
			for i := len(migrations) - 1; i >= 0; i-- {
				if err := pgmigrate.Record(t.Context(), tx, "broker_schema_migrations", migrations[i]); err != nil {
					t.Fatal("record the history fixture: ", err)
				}
			}
			if identity.change != "" {
				if _, err := tx.Exec(t.Context(), identity.change); err != nil {
					t.Fatal("change the history identity fixture: ", err)
				}
			}
			queries := &membershipHistoryQueries{Querier: tx}
			matches := queries.recorded(t.Context(), migrations)
			if matches != identity.matches || (len(queries.errors) != 0) != identity.queryError {
				t.Fatalf("recorded=%t query_errors=%v, want recorded=%t query_error=%t", matches, queries.errors, identity.matches, identity.queryError)
			}
			for _, label := range []string{"head", "control"} {
				t.Run(label, func(t *testing.T) {
					c := membershipHistoryOmissionCase()
					row, summary, control := "UNKNOWN", "UNKNOWN", "UNJUDGED"
					if label == "head" {
						c.label = "head"
						c.success()
						control = "not-a-control"
						if !identity.queryError {
							row, summary = "FAIL", "FAIL"
							if matches {
								row, summary = "PASS", "PASS"
							}
						}
					} else if matches && !identity.queryError {
						row, summary, control = "FAIL", "FAIL", "CAUGHT"
					}
					c.checks["every_file_recorded"] = matches
					c.queryErrors = queries.errors
					membershipAssertHistoryVerdict(t, c, row, summary, control)
				})
			}
		})
	}
}

func TestMembershipHistoryRejectsIncompleteReports(t *testing.T) {
	t.Parallel()
	for field := range 7 {
		for _, defect := range []string{"missing", "malformed", "duplicate"} {
			t.Run(fmt.Sprintf("%s_field_%d", defect, field), func(t *testing.T) {
				c := membershipHistoryOmissionCase()
				c.editOutput = func(text string) string {
					lines := strings.Split(text, "\n")
					switch defect {
					case "missing":
						lines = slices.Delete(lines, field, field+1)
					case "malformed":
						lines[field] += " invalid"
					case "duplicate":
						lines = slices.Insert(lines, field, lines[field])
					}
					return strings.Join(lines, "\n")
				}
				membershipAssertHistoryVerdict(t, c, "UNKNOWN", "UNKNOWN", "UNJUDGED")
			})
		}
	}
	for _, tc := range []struct {
		name string
		edit func(string) string
	}{
		{"missing_report", func(string) string { return "" }},
		{"only_native_error", func(string) string { return "migrate: pending membership reconciliation: unrelated error\n" }},
		{"protocol_error", func(text string) string { return text + "migrate: pending membership unexpected field\n" }},
		{"malformed_native_error", func(text string) string {
			return strings.Replace(text, "reconciliation: the source record was omitted", "reconciliation:", 1)
		}},
		{"native_error_before_report", func(text string) string {
			lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
			return lines[len(lines)-1] + "\n" + strings.Join(lines[:len(lines)-1], "\n") + "\n"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := membershipHistoryOmissionCase()
			c.editOutput = tc.edit
			if tc.name == "native_error_before_report" {
				membershipAssertHistoryVerdict(t, c, "FAIL", "FAIL", "CAUGHT")
			} else {
				membershipAssertHistoryVerdict(t, c, "UNKNOWN", "UNKNOWN", "UNJUDGED")
			}
		})
	}
}
