//go:build hotreadsprocess && multiprocess

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMembershipNativeWriter is a named child, not a TestMain role. It performs
// only its selected native source operation and never migrates. The parent
// supplies only a disposable login; ordinary image writers use the actual
// serving and rollback executables through their existing HTTP routes.
func TestMembershipNativeWriter(t *testing.T) {
	// Not parallel: this is one explicitly selected child process operation.
	operation := os.Getenv("MEMBERSHIP_NATIVE_OPERATION")
	if operation == "" {
		t.Fatal("invoke only as a named native-writer child")
	}
	st, err := store.Open(t.Context(), os.Getenv("MEMBERSHIP_NATIVE_DATABASE"))
	if err != nil {
		t.Fatal("native actor cannot authenticate")
	}
	defer st.Close()
	id, request := os.Getenv("MEMBERSHIP_NATIVE_RECORD"), os.Getenv("MEMBERSHIP_NATIVE_REQUEST")
	m := &requests.Machine{Store: st}
	switch operation {
	case "machine_expire_ahead":
		err = (&machine.Service{Store: st}).ExpirePending(t.Context(), time.Now().Add(2*time.Hour))
	case "request_expire":
		_, err = m.ExpirePending(t.Context(), time.Now())
	case "judge_handover":
		_, err = m.LogJudged(t.Context(), id, "synthetic-model", map[string]any{"verdict": "unknown"})
	case "enrollment_end":
		_, err = (&enroll.Service{Store: st, Subjects: ciphertest.Identities(t)}).EndLapsed(t.Context())
	case "rollback":
		var tx pgx.Tx
		tx, err = st.Pool.Begin(t.Context())
		if err == nil {
			_, err = store.EndPendingRequests(t.Context(), tx, store.RequestByID, request, store.RequestEnd{State: "cancelled", Actor: "broker"})
			rollbackErr := tx.Rollback(t.Context())
			if err == nil {
				err = rollbackErr
			}
		}
	case "end_idempotent":
		err = pgx.BeginFunc(t.Context(), st.Pool, func(tx pgx.Tx) error {
			_, err := store.EndPendingRequests(t.Context(), tx, store.RequestByID, request, store.RequestEnd{State: "expired", Actor: "broker"})
			if err != nil {
				return err
			}
			_, err = store.EndPendingRequests(t.Context(), tx, store.RequestByID, request, store.RequestEnd{State: "expired", Actor: "broker"})
			return err
		})
	case "adopt":
		var credential uuid.UUID
		var operator string
		err = st.Pool.QueryRow(t.Context(), `select id,operator from launcher_credentials where operator is not null and revoked_at is null limit 1`).Scan(&credential, &operator)
		if err == nil {
			session := "membership-adoption-" + uuid.NewString()
			svc := &enroll.Service{Store: st, Subjects: ciphertest.Identities(t), Lease: time.Hour}
			svc.Chain = enroll.NewChainVerifier(st, os.Getenv("MEMBERSHIP_NATIVE_AUDIENCE"), time.Minute)
			var first enroll.Enrollment
			first, err = svc.Create(t.Context(), enroll.Credential{ID: credential, Operator: &operator}, enroll.Enrollment{Kind: "session", RuntimeID: uuid.NewString(), Operator: &operator, Thumbprint: uuid.NewString(), SessionID: &session})
			if err == nil {
				_, err = st.Pool.Exec(t.Context(), `update requests set enrollment_id=$2 where id=$1`, request, first.ID)
			}
			if err == nil {
				_, err = svc.Create(t.Context(), enroll.Credential{ID: credential, Operator: &operator}, enroll.Enrollment{Kind: "session", RuntimeID: uuid.NewString(), Operator: &operator, Thumbprint: uuid.NewString(), SessionID: &session})
			}
		}
	default:
		t.Fatal("unknown native source operation")
	}
	if err != nil {
		var state interface{ SQLState() string }
		code := "native-error"
		if errors.As(err, &state) {
			code = state.SQLState()
		}
		fmt.Println("membership-native: sqlstate=" + code)
		t.Fail()
		return
	}
	fmt.Println("membership-native: operation=" + operation + " complete=true")
}
func membershipNative(t *testing.T, driver, dsn, operation, id, request, audience string) (int, string) {
	t.Helper()
	cmd := exec.Command(driver, "-test.run=^TestMembershipNativeWriter$", "-test.timeout=2m")
	cmd.Env = append(pendingEnv(t), "MEMBERSHIP_NATIVE_OPERATION="+operation, "MEMBERSHIP_NATIVE_DATABASE="+dsn, "MEMBERSHIP_NATIVE_RECORD="+id, "MEMBERSHIP_NATIVE_REQUEST="+request, "MEMBERSHIP_NATIVE_AUDIENCE="+audience)
	raw, err := cmd.CombinedOutput()
	exit := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exit = ee.ExitCode()
		} else {
			t.Fatal("native writer process could not start")
		}
	}
	state := ""
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "membership-native: sqlstate=") {
			state = strings.TrimPrefix(line, "membership-native: sqlstate=")
		}
	}
	return exit, state
}

func membershipAwaitState(t *testing.T, db *pgx.Conn, id, state string) bool {
	t.Helper()
	return testwait.Until(t, "native writer's committed state", func() (bool, bool) {
		var got string
		err := db.QueryRow(t.Context(), `select state from requests where id=$1`, id).Scan(&got)
		return got == state, err == nil && got == state
	})
}
func membershipBoundaryEquality(t *testing.T, db *pgx.Conn, id, request, name string) bool {
	t.Helper()
	membershipSQL(t, db, `update requests set state='pending',pending_expires_at=now()+interval '2 hours',judge_until=now()+interval '1 hour'where id=$1`, request)
	column := "pending_expires_at"
	if name == "exact_judge_boundary" {
		column = "judge_until"
	}
	var at time.Time
	if db.QueryRow(t.Context(), "select "+column+" from requests where id=$1", request).Scan(&at) != nil {
		return false
	}
	ok := true
	for _, delta := range []time.Duration{-time.Microsecond, 0, time.Microsecond} {
		var equal bool
		err := db.QueryRow(t.Context(), `select coalesce(a.stored_pending @>$2::timestamptz,false)=coalesce(req.state='pending'and(req.judge_until is null or req.judge_until<=$2),false)
 and coalesce(a.pending @>$2::timestamptz,false)=coalesce(req.state='pending'and(req.pending_expires_at is null or req.pending_expires_at>$2)and(req.judge_until is null or req.judge_until<=$2),false)
 and coalesce(a.expired @>$2::timestamptz,false)=coalesce(req.state='pending'and req.pending_expires_at<=$2 and not exists(select 1 from credential_request_dismissals where record_id=a.record_id),false)
 from pending_memberships a join requests req on req.record_id=a.record_id where a.record_id=$1`, id, at.Add(delta)).Scan(&equal)
		ok = ok && err == nil && equal
	}
	return ok
}
func membershipMaintenanceWrites(t *testing.T, db *pgx.Conn, id, name string) bool {
	t.Helper()
	if name == "dismissal_update_delete" {
		membershipSQL(t, db, `insert into credential_request_dismissals(record_id,dismissed_by)values($1,'broker')on conflict do nothing`, id)
		membershipSQL(t, db, `update credential_request_dismissals set dismissed_by='ada@example.com'where record_id=$1`, id)
		if !membershipLists(t, db) {
			return false
		}
		membershipSQL(t, db, `delete from credential_request_dismissals where record_id=$1`, id)
		return membershipLists(t, db)
	}
	machineID, _ := membershipRaceRecord(t, db, "launcher_credential")
	membershipSQL(t, db, `insert into credential_request_events(record_id,event,actor)values($1,'expired','broker')`, machineID)
	membershipSQL(t, db, `update credential_request_events set event='denied'where record_id=$1`, machineID)
	if !membershipLists(t, db) {
		return false
	}
	membershipSQL(t, db, `delete from credential_request_events where record_id=$1`, machineID)
	return membershipLists(t, db)
}
func membershipMigrationWriters(t *testing.T, db *pgx.Conn, source string) bool {
	t.Helper()
	// 0026's final kind constraint has already removed 'vm' from this schema.
	// Exercise that refusal rather than replaying its retirement CTE over zero
	// rows. Its supported request-ending/terminal-event paths are covered by the
	// native ending writers; here 0033 gets fresh, undismissed inputs for BOTH
	// of its data statements, and maintenance changes those same live sources.
	_, vmErr := db.Exec(t.Context(), `update enrollments set kind='vm'where id=(select id from enrollments limit 1)`)
	if membershipSQLState(vmErr) != "23514" {
		return false
	}
	id, request := membershipRaceRecord(t, db, "agent_secret")
	membershipSQL(t, db, `update requests set state='expired',pending_expires_at=now()-interval '1 hour',decided_at=now()where id=$1`, request)
	machineID, _ := membershipRaceRecord(t, db, "launcher_credential")
	membershipSQL(t, db, `insert into credential_request_events(record_id,event,actor)values($1,'expired','broker')`, machineID)
	if !membershipLists(t, db) {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(source, "internal/cipher/store/migrations/0033_credential_request_dismissals.up.sql"))
	if err != nil {
		t.Fatal("read exact native maintenance migration")
	}
	statements := 0
	for _, statement := range pgmigrate.Statements(string(raw)) {
		q := strings.ToLower(strings.TrimSpace(statement))
		if !strings.HasPrefix(q, "insert into credential_request_dismissals") {
			continue
		}
		tag, err := db.Exec(t.Context(), statement)
		if err != nil || tag.RowsAffected() == 0 || !membershipLists(t, db) {
			return false
		}
		statements++
	}
	var dismissed int
	if db.QueryRow(t.Context(), `select count(*)from credential_request_dismissals where record_id=any($1::text[])`, []string{id, machineID}).Scan(&dismissed) != nil || statements != 2 || dismissed != 2 {
		return false
	}
	// Supported owner maintenance, with nonempty target sets throughout.
	membershipSQL(t, db, `update requests set state='pending',pending_expires_at=now()+interval '1 hour',decided_at=null where id=$1`, request)
	membershipSQL(t, db, `delete from credential_request_dismissals where record_id=$1`, id)
	membershipSQL(t, db, `update credential_request_events set event='denied'where record_id=$1`, machineID)
	if !membershipLists(t, db) {
		return false
	}
	membershipSQL(t, db, `delete from credential_request_events where record_id=$1`, machineID)
	return membershipLists(t, db)
}
