package machine_test

import (
	"context"
	"net/url"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// TestMain hands package machine's own tests the requests package's writers of the
// credential-request tables (machine.RequestsRecordWriter, machine.RequestsPendingEnder), which
// those tests cannot import: requests imports machine, and this package, machine_test, may.
func TestMain(m *testing.M) {
	machine.RequestsRecordWriter, machine.RequestsPendingEnder = requests.RecordWriter{}, requests.PendingEnder{}
	os.Exit(m.Run())
}

const (
	writerAudience = "https://secrets.test"
	writerApprover = "ada@example.com"
)

// noted is requests.RecordWriter with a note of each call, so a test reads which of a login's
// writes went through the writer.
type noted struct {
	requests.RecordWriter
	mu    sync.Mutex
	calls []string
}

func (w *noted) note(call string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, call)
}

func (w *noted) noted() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.calls)
}

func (w *noted) CreateLogin(ctx context.Context, tx pgx.Tx, body record.Body, dispatchScopes *[]string) error {
	w.note("create " + body.Code)
	return w.RecordWriter.CreateLogin(ctx, tx, body, dispatchScopes)
}

func (w *noted) DecideLogin(ctx context.Context, tx pgx.Tx, recordID, event, login string, credentialID *string) error {
	w.note(event + " " + recordID)
	return w.RecordWriter.DecideLogin(ctx, tx, recordID, event, login, credentialID)
}

func (w *noted) ExpireLogins(ctx context.Context, tx pgx.Tx, now time.Time) error {
	w.note("expire")
	return w.RecordWriter.ExpireLogins(ctx, tx, now)
}

// openWrittenLogin opens a machine login for host on svc as a device authorization does, in a
// transaction of its own that it commits when commit is true and rolls back otherwise, and
// answers the login's user code.
func openWrittenLogin(t *testing.T, svc *machine.Service, host string, commit bool) string {
	t.Helper()
	ctx := context.Background()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	compact, err := record.Sign(key, writerAudience, []record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: host}}, "", writerApprover, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	obj, err := record.VerifyRequestObject(compact, writerAudience, svc.Skew, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	code, err := oauth.NewUserCode()
	if err != nil {
		t.Fatal(err)
	}
	tx, err := svc.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	form := url.Values{"request": {compact}, "dpop_jkt": {obj.Thumbprint}, "scope": {oauthwire.Scope}}
	if err := svc.LoginDevice(oauthstore.WithTx(ctx, tx), form, code); err != nil {
		t.Fatalf("LoginDevice for %s: %v", host, err)
	}
	if commit {
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return code
}

// TestAMachineLoginServiceWithNoRecordWriterIsNotBuilt: machine.New refuses a Service with no
// RecordWriter, so no login is opened, decided or expired with nothing to write its record.
func TestAMachineLoginServiceWithNoRecordWriterIsNotBuilt(t *testing.T) {
	t.Parallel()
	if svc, err := machine.New(machine.Service{}, nil); err == nil || svc != nil {
		t.Fatalf("machine.New with no RecordWriter = %v, %v; want no service and an error", svc, err)
	}
}

// TestAMachineLoginCreatesDecidesAndExpiresItsRecordThroughTheRecordWriter holds R7 for machine
// logins: a Service built with requests.RecordWriter writes each login's record, its decision and
// its expiry through that writer, in the caller's transaction, and each write is the row it was
// before the SQL moved into requests. A login opened in a transaction that rolls back went through
// the writer and left no record. An approved login's record holds one approved event naming the
// approver, the credential the approval minted and the approver's actor, beside that credential;
// the sweep's expiry gives the login nobody decided an expired event of the broker's, and leaves
// the approved record's one event alone.
func TestAMachineLoginCreatesDecidesAndExpiresItsRecordThroughTheRecordWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t)
	enr, err := enroll.New(enroll.Service{Store: st, Lease: time.Hour}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	writer := &noted{}
	svc, err := machine.New(machine.Service{
		Store: st, Enroll: enr, Policy: policytest.BoundCurrent(t, memory.New(), st),
		Audience: writerAudience, Skew: time.Minute, PendingTTL: 10 * time.Minute, CredentialLifetime: 24 * time.Hour,
		Replay: enr.Replay,
	}, writer)
	if err != nil {
		t.Fatalf("machine.New: %v", err)
	}

	rolledBack := openWrittenLogin(t, svc, "example-host-rolled-back", false)
	approvedCode := openWrittenLogin(t, svc, "example-host-approved", true)
	expiredCode := openWrittenLogin(t, svc, "example-host-expired", true)
	var rows int
	if err := st.Pool.QueryRow(ctx, `select count(*) from credential_requests where code=$1`, rolledBack).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("records of the login whose transaction rolled back = %d, %v; want none", rows, err)
	}
	recordOf := func(code string) string {
		t.Helper()
		var id, kind, approver string
		var scopes *[]string
		if err := st.Pool.QueryRow(ctx, `select id, kind, approver, dispatch_scopes from credential_requests where code=$1`, code).
			Scan(&id, &kind, &approver, &scopes); err != nil {
			t.Fatalf("the record of the login with code %s: %v", code, err)
		}
		if kind != record.KindLauncherCredential || approver != writerApprover || scopes != nil {
			t.Fatalf("the record of the login with code %s = kind %s, approver %s, dispatch_scopes %v; want launcher_credential, %s, null", code, kind, approver, scopes, writerApprover)
		}
		return id
	}
	approved, expired := recordOf(approvedCode), recordOf(expiredCode)

	state, credentialID, err := svc.ApplyDecision(ctx, approved, true, writerApprover, approvedCode, store.IssuerSubject{}, nil, nil)
	if err != nil || state != "issued" || credentialID == "" {
		t.Fatalf("ApplyDecision = %q, %q, %v; want issued with a credential", state, credentialID, err)
	}
	var login, actor, minted string
	if err := st.Pool.QueryRow(ctx, `select ev.login, ev.actor, ev.credential_id from credential_request_events ev
		join launcher_credentials c on c.id::text = ev.credential_id and c.record_id = ev.record_id
		where ev.record_id=$1 and ev.event='approved'`, approved).Scan(&login, &actor, &minted); err != nil {
		t.Fatalf("the approved event beside its credential: %v", err)
	}
	if login != writerApprover || actor != record.HumanActor(writerApprover) || minted != credentialID {
		t.Fatalf("the approved event = login %s, actor %s, credential %s; want %s, %s, %s", login, actor, minted, writerApprover, record.HumanActor(writerApprover), credentialID)
	}

	if err := svc.ExpirePending(ctx, time.Now().Add(svc.PendingTTL+time.Minute)); err != nil {
		t.Fatalf("ExpirePending: %v", err)
	}
	events := func(recordID string) []string {
		t.Helper()
		rows, err := st.Pool.Query(ctx, `select event || ' by ' || actor from credential_request_events where record_id=$1 order by event`, recordID)
		if err != nil {
			t.Fatal(err)
		}
		written, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return written
	}
	if got, want := events(expired), []string{"expired by broker"}; !slices.Equal(got, want) {
		t.Fatalf("the events of the login nobody decided = %v, want %v", got, want)
	}
	if got, want := events(approved), []string{"approved by " + record.HumanActor(writerApprover)}; !slices.Equal(got, want) {
		t.Fatalf("the events of the approved login after the expiry = %v, want %v", got, want)
	}

	want := []string{"create " + rolledBack, "create " + approvedCode, "create " + expiredCode, "approved " + approved, "expire"}
	if got := writer.noted(); !slices.Equal(got, want) {
		t.Fatalf("the writes through the RecordWriter = %v, want %v", got, want)
	}
}
