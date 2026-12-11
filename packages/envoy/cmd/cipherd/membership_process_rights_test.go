//go:build hotreadsprocess && multiprocess

package main

import (
	"bytes"
	"errors"
	"net/url"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func membershipDSN(t testing.TB, dsn, key, value string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid owned database URL")
	}
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String()
}

type membershipRestricted struct{ name, dsn string }

func membershipRestrictedRole(t *testing.T, db *pgx.Conn, dsn string) membershipRestricted {
	t.Helper()
	name := "membership_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	password := uuid.NewString()
	quoted := pgx.Identifier{name}.Sanitize()
	membershipSQL(t, db, "create role "+quoted+" login password '"+password+"' nosuperuser nocreatedb nocreaterole noinherit")
	t.Cleanup(func() {
		ctx, cancel := testdb.DropContext(t)
		defer cancel()
		_, _ = db.Exec(ctx, "drop owned by "+quoted)
		_, err := db.Exec(ctx, "drop role "+quoted)
		if err != nil {
			t.Error("restricted fixture login cleanup failed")
		}
	})
	membershipSQL(t, db, "grant usage on schema public to "+quoted)
	// Only existing serving source operations and the SELECTs required by the
	// invoker derivation. DDL, source deletion and maintenance retain the owner.
	membershipSQL(t, db, "grant select on credential_requests,requests,credential_request_events,credential_request_dismissals to "+quoted)
	membershipSQL(t, db, "grant insert on credential_requests,requests,credential_request_events,credential_request_dismissals to "+quoted)
	membershipSQL(t, db, "grant update on requests to "+quoted)
	membershipSQL(t, db, `insert into membership_process_roles(role_name)values($1)`, name)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid owned URL")
	}
	u.User = url.UserPassword(name, password)
	return membershipRestricted{name: name, dsn: u.String()}
}
func membershipPSQL(t *testing.T, dsn, sql string) (int, string) {
	t.Helper()
	cmd := exec.Command("psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-v", "VERBOSITY=verbose")
	cmd.Env = append(pendingEnv(t), "PGDATABASE="+dsn)
	cmd.Stdin = strings.NewReader(sql)
	raw, err := cmd.CombinedOutput()
	exit := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exit = ee.ExitCode()
		} else {
			t.Fatal("UNKNOWN: restricted writer process could not start")
		}
	}
	code := ""
	for _, candidate := range []string{"42501", "40001", "40P01", "55P03", "23505"} {
		if bytes.Contains(raw, []byte(candidate)) {
			code = candidate
			break
		}
	}
	// stdout/stderr may contain a SQL value or a synthetic password in a server
	// error. Keep only the allowlisted SQLSTATE and native process exit.
	return exit, code
}

func (s *membershipSuite) compatibilityHistory(t *testing.T) {
	dsn := s.clone(t, 1)
	db := membershipConnect(t, dsn)
	role := membershipRestrictedRole(t, db, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	// Every interval is an actual command boundary: the first two concurrent
	// files, after all files/before seed, seed, cutover, backfill and reconciliation.
	classes := []string{"concurrent_index", "seed_lock", "seed_select", "cutover_lock", "backfill_select", "reconcile_anchors"}
	gates := make([]*membershipGate, len(classes))
	for i, class := range classes {
		gates[i] = proxy.arm(class, 1)
		defer gates[i].open()
	}
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-compatibility-history", proxy)
	ok, noEarly := true, true
	var observations []map[string]any
	for i, g := range gates {
		stmt := membershipAwaitGate(t, g, r)
		id := "compat-" + uuid.NewString()
		exit, code := membershipPSQL(t, role.dsn, `insert into credential_requests(id,kind,approver,body,expires_at)values('`+id+`','launcher_credential','ada@example.com','{}',now()+interval '1 hour');`)
		ok = ok && exit == 0 && code != "42501"
		if classes[i] == "seed_lock" {
			var n int
			err := db.QueryRow(t.Context(), `select count(*)from pg_trigger where not tgisinternal and tgname like 'pending_membership_%'and tgrelid=any(array['credential_requests'::regclass,'requests'::regclass,'credential_request_events'::regclass,'credential_request_dismissals'::regclass])`).Scan(&n)
			noEarly = err == nil && n == 0
		}
		observations = append(observations, map[string]any{"interval": classes[i], "statement": stmt, "writer_exit": exit, "sqlstate": code, "record_id": id})
		g.open()
	}
	a := r.finish(t, db)
	s.e.judge(t, "compatibility/insert-history", ok && a.Exit == 0 && a.Progress.complete() && membershipLists(t, db), map[string]any{"intervals": observations, "attempt": a, "login": role.name})
	s.e.judge(t, "compatibility/no-trigger-between-files-and-phase", noEarly, map[string]any{"no_source_triggers": noEarly})
}
func (s *membershipSuite) rights(t *testing.T, iso string) {
	dsn := membershipDefault(t, s.clone(t, 1), iso)
	db := membershipConnect(t, dsn)
	role := membershipRestrictedRole(t, db, dsn)
	a := membershipStartMigrate(t, s.inputs, dsn, "membership-rights", nil).finish(t, db)
	if a.Exit != 0 || !a.Progress.complete() {
		t.Fatal("restricted writer fixture failed to initialize")
	}
	if iso == "read_committed" {
		var forbidden, public, definer, functions int
		err := db.QueryRow(t.Context(), `select
   (select count(*)from unnest(array['pending_memberships','pending_membership_generations'])r(name)cross join unnest(array['DELETE','TRUNCATE','REFERENCES','TRIGGER'])p(privilege)where has_table_privilege($1,r.name,p.privilege)),
   (select count(*)from pg_class c cross join lateral aclexplode(coalesce(c.relacl,acldefault('r',c.relowner)))a where c.oid=any(array['pending_memberships'::regclass,'pending_membership_generations'::regclass])and a.grantee=0),
   count(*)filter(where p.prosecdef),count(*)from pg_proc p join pg_namespace n on n.oid=p.pronamespace where n.nspname=current_schema()and p.proname like 'pending_membership_%'`, role.name).Scan(&forbidden, &public, &definer, &functions)
		s.e.judge(t, "anchor_rights_exact", err == nil && forbidden == 0 && public == 0 && definer == 0 && functions == 9, map[string]any{"restricted_login": role.name, "forbidden_relation_privileges": forbidden, "public_privileges": public, "security_definer_functions": definer, "function_count": functions, "serving_identity": "current schema owner before identity split"})
		id := "missing-update-" + uuid.NewString()
		membershipSQL(t, db, "revoke update on pending_memberships from "+pgx.Identifier{role.name}.Sanitize())
		exit, code := membershipPSQL(t, role.dsn, `insert into credential_requests(id,kind,approver,body,expires_at)values('`+id+`','launcher_credential','ada@example.com','{}',now()+interval '1 hour');`)
		membershipSQL(t, db, "grant update on pending_memberships to "+pgx.Identifier{role.name}.Sanitize())
		var exists bool
		_ = db.QueryRow(t.Context(), `select exists(select 1 from credential_requests where id=$1)`, id).Scan(&exists)
		s.e.judge(t, "rights/compatibility-anchor-update-control", exit != 0 && code == "42501" && !exists, map[string]any{"exit": exit, "sqlstate": code, "source_committed": exists})
	}
	for _, actor := range []string{"head", "compatibility"} {
		for _, writer := range membershipWriterRows {
			t.Run(actor+"_"+writer, func(t *testing.T) { s.writerClass(t, dsn, db, role, iso, actor, writer) })
		}
	}
}

// DDL and maintenance source mutations remain owner operations. No restricted
// login gains a source privilege just to make a maintenance row succeed.
func membershipMaintenanceClass(name string) bool {
	return slices.Contains([]string{"source_delete", "event_update_delete", "dismissal_update_delete", "migration_0026_0033_and_maintenance_sql", "direct_fixture_write"}, name)
}
func (s *membershipSuite) writerClass(t *testing.T, dsn string, db *pgx.Conn, role membershipRestricted, iso, actor, name string) {
	f := s.fixture
	profiles := membershipBodyConfig(t, f)
	front := s.origin
	binary := "broker"
	if actor == "compatibility" {
		binary = "baseline-broker"
	}
	p := membershipStartBroker(t, f, filepath.Join(s.inputs, "bin", binary), dsn, front.URL, "BROKER_PROFILES_FILE="+profiles)
	front.route(t, p)
	pods := f.pods(t, front.URL)
	launch := pods.LogIn(approvalLauncherService, approvalLauncherAccount)
	pod := pods.Enroll(launch, "membership-writer-"+uuid.NewString(), approvalPodAccount)
	asked := pods.Ask(pod, approvalSecretName)
	if asked.RecordID == nil {
		t.Fatal("native writer did not create a pending source record")
	}
	id, request := *asked.RecordID, asked.RequestID
	authority := "serving image"
	ok := true
	var observed any
	switch name {
	case "record_insert", "old_writer":
		ok = membershipLists(t, db)
	case "request_insert_state_deadline_hold":
		for _, sql := range []string{`update requests set judge_until=now()+interval '1 hour'where id=$1`, `update requests set pending_expires_at=now()-interval '1 hour'where id=$1`, `update requests set judge_until=null,state='expired',decided_at=now()where id=$1`} {
			membershipSQL(t, db, sql, request)
			ok = ok && membershipLists(t, db)
		}
	case "apply_decision_grant", "apply_decision_deny":
		browser := ciphertest.NewBrowser(t, front.URL, brokerTransport, f.issuer)
		browser.SignIn(t, id, map[string]any{"email": ada, "email_verified": true, "hd": ciphertest.SignInDomain})
		browser.Decide(t, id, name == "apply_decision_grant")
		ok = membershipLists(t, db)
	case "machine_terminal_event":
		machineID, code := membershipDevice(t, f, front.URL)
		status, _ := membershipHTTP(t, front.URL, f.dispatchToken(t), "POST", "/v1/credential-requests/"+machineID+"/deny", map[string]string{"approver": ada, "code": code})
		ok = status == 200 && membershipLists(t, db)
	case "rollback":
		before := membershipRevision(t, db, id)
		exit, _ := membershipNative(t, filepath.Join(s.inputs, "bin/driver"), dsn, "rollback", id, request, front.URL)
		var state string
		_ = db.QueryRow(t.Context(), `select state from requests where id=$1`, request).Scan(&state)
		ok = exit == 0 && before == membershipRevision(t, db, id) && state == "pending" && membershipLists(t, db)
	case "cancel_before_deadline", "requests_then_terminal_event_same_record":
		pods.Cancel(pod, request)
		var state string
		var events int
		_ = db.QueryRow(t.Context(), `select state,(select count(*)from credential_request_events where record_id=$2 and event='cancelled')from requests where id=$1`, request, id).Scan(&state, &events)
		ok = state == "cancelled" && events == 1 && membershipLists(t, db)
	case "cancel_at_or_after_deadline", "cancel_null_deadline":
		if name == "cancel_null_deadline" {
			membershipSQL(t, db, `update requests set pending_expires_at=null where id=$1`, request)
		} else {
			membershipSQL(t, db, `update requests set pending_expires_at=now()-interval '1 hour'where id=$1`, request)
		}
		pods.Cancel(pod, request)
		ok = membershipLists(t, db)
	case "dismissal", "dismiss_keeps_stored_pending", "backfill_dismiss_expire_adopt":
		membershipSQL(t, db, `update requests set pending_expires_at=now()-interval '1 hour'where id=$1`, request)
		status, _ := membershipHTTP(t, front.URL, f.dispatchToken(t), "POST", "/v1/credential-requests/"+id+"/dismiss", map[string]string{"approver": ada})
		ok = status == 200 && membershipLists(t, db)
	case "source_delete":
		authority = "existing owner maintenance"
		membershipSQL(t, db, `delete from request_secrets where request_id=$1;`, request)
		membershipSQL(t, db, `delete from requests where id=$1`, request)
		_, refused := db.Exec(t.Context(), `update credential_requests set approver=approver where id=$1`, id)
		machineID, _ := membershipRaceRecord(t, db, "launcher_credential")
		membershipSQL(t, db, `alter table credential_requests disable trigger credential_requests_no_update`)
		membershipSQL(t, db, `delete from credential_requests where id=$1`, machineID)
		membershipSQL(t, db, `alter table credential_requests enable trigger credential_requests_no_update`)
		ok = membershipSQLState(refused) == "P0001" && membershipLists(t, db)
	case "event_update_delete", "dismissal_update_delete", "direct_fixture_write":
		authority = "existing owner maintenance"
		ok = membershipMaintenanceWrites(t, db, id, name) && membershipLists(t, db)
	case "migration_0026_0033_and_maintenance_sql":
		authority = "existing migration login"
		ok = membershipMigrationWriters(t, db, s.e.manifest.Source) && membershipLists(t, db)
	case "exact_judge_boundary", "exact_deadline_boundary":
		ok = membershipBoundaryEquality(t, db, id, request, name)
	case "deny_undecidable":
		membershipStopBroker(t, p)
		p = membershipStartBroker(t, f, filepath.Join(s.inputs, "bin", binary), dsn, front.URL, "BROKER_SIGNIN=off")
		front.route(t, p)
		ok = membershipAwaitState(t, db, request, "denied") && membershipLists(t, db)
	case "broker_moved_end":
		moved := membershipStartBroker(t, f, filepath.Join(s.inputs, "bin", binary), dsn, "http://127.0.0.1:1")
		front.route(t, moved)
		reply := pods.Ask(pod, approvalSecretName)
		ok = reply.RecordID != nil && membershipLists(t, db)
		front.route(t, p)
	case "enrollment_end":
		membershipSQL(t, db, `update enrollments set lease_expires_at=now()-interval '1 hour'where id=$1`, pod.EnrollmentID)
		exit, _ := membershipNative(t, filepath.Join(s.inputs, "bin/driver"), dsn, "enrollment_end", id, request, front.URL)
		var ended bool
		_ = db.QueryRow(t.Context(), `select revoked_at is not null from enrollments where id=$1`, pod.EnrollmentID).Scan(&ended)
		ok = exit == 0 && ended && membershipLists(t, db)
	case "end_pending_requests_idempotent_event", "expire_pending":
		membershipSQL(t, db, `update requests set pending_expires_at=now()-interval '1 hour'where id=$1`, request)
		operation := "request_expire"
		if name == "end_pending_requests_idempotent_event" {
			operation = "end_idempotent"
		}
		exit, _ := membershipNative(t, filepath.Join(s.inputs, "bin/driver"), dsn, operation, id, request, front.URL)
		var state string
		var events int
		_ = db.QueryRow(t.Context(), `select state,(select count(*)from credential_request_events where record_id=$2 and event='expired')from requests where id=$1`, request, id).Scan(&state, &events)
		ok = exit == 0 && state == "expired" && events == 1 && membershipLists(t, db)
	case "secret_record_without_request":
		authority = "existing fixture writer"
		membershipSQL(t, db, `delete from request_secrets where request_id=$1`, request)
		membershipSQL(t, db, `delete from requests where id=$1`, request)
		ok = membershipLists(t, db)
	case "machine_nonterminal_event_ignored":
		authority = "existing supported maintenance SQL"
		machineID, _ := membershipRaceRecord(t, db, "launcher_credential")
		before := membershipRevision(t, db, machineID)
		membershipSQL(t, db, `insert into credential_request_events(record_id,event,actor)values($1,'revoked','broker')`, machineID)
		ok = membershipRevision(t, db, machineID) == before && membershipLists(t, db)
	case "login_device_no_requests_row":
		ok = membershipDeviceLogin(t, f, front.URL, db)
	case "log_judged_handover", "adopt_move_held_keys_unchanged", "immediately_decided_no_record":
		ok = membershipNativeSpecialWriter(t, f, p, front, pods, pod, launch, db, name, id, request)
	default:
		t.Fatal("writer class has no actual operation")
	}
	if actor == "compatibility" && !membershipMaintenanceClass(name) {
		// Authenticate as the compatibility login in a separate process as well as
		// running the actual rollback image above. Its source update must fire the
		// invoker trigger without an owner pool or SET ROLE.
		exit, code := membershipPSQL(t, role.dsn, `update requests set reason=reason where id='`+request+`';`)
		ok = ok && exit == 0
		observed = map[string]any{"restricted_process_exit": exit, "sqlstate": code, "login": role.name}
	}
	s.e.judge(t, "rights/"+iso+"/"+actor+"/"+name, ok, map[string]any{"actor_class": authority, "binary": binary, "process_pid": p.Cmd.Process.Pid, "record_id": id, "restricted": observed})
	membershipStopBroker(t, p)
}
