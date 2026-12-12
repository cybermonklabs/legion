//go:build hotreadsprocess

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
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
	type version struct {
		Version                 int64
		Name, Checksum, Applied string
	}
	// recorded reports whether the version table holds exactly the set's first n files, in order,
	// each under the identity the runner records and the checksum of its text.
	recorded := func(n int) bool {
		t.Helper()
		rows, err := db.Query(ctx, `select version::bigint,name,checksum,applied_checksum from broker_schema_migrations order by version`)
		if err != nil {
			return false
		}
		got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[version])
		if err != nil || len(got) != n {
			return false
		}
		for i, v := range got {
			id := migrations[i].RecordedIdentity()
			if v != (version{int64(migrations[i].Version), id.Name, id.Checksum, migrations[i].Checksum}) {
				return false
			}
		}
		return true
	}
	holds := func(sql string, args ...any) bool {
		t.Helper()
		var ok bool
		return db.QueryRow(ctx, sql, args...).Scan(&ok) == nil && ok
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

	a := membershipStartMigrate(t, s.inputs, dsn, "membership-history-0026", nil).finish(t, db)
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
		"indexes_valid":         membershipIndexValidity(t, db),
		"anchors_match_sources": membershipLists(t, db),
		"cancelled_record_anchored": holds(`select a.computed and coalesce(isempty(a.stored_pending),true) and coalesce(isempty(a.pending),true) and coalesce(isempty(a.expired),true)
 and not exists(select 1 from pending_membership_entries e where e.record_id=a.record_id)
 from pending_memberships a where a.record_id=$1`, recordID),
	}
	ok := true
	for _, held := range checks {
		ok = ok && held
	}
	s.e.judge(t, "history/migration_0026", ok, map[string]any{"migrated_through": migrations[through-1].Name, "record_id": recordID, "deadline": deadline,
		"before": before, "after": membershipHistorySources(t, db, true), "attempt": a, "checks": checks})
}
