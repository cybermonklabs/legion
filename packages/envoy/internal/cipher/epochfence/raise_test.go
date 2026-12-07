package epochfence_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/epochfence"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const (
	// fencedProject is the project every raise here moves the fence of.
	fencedProject = "INFRA"
	// daemonSubject is the daemon's ServiceAccount: the subject of the launcher login its sessions
	// enrol under, whose account daemonAccount is. otherSubject is another daemon's, whose
	// account otherAccount is.
	daemonSubject = "system:serviceaccount:legion-system:legion-daemon"
	daemonAccount = "legion-system/legion-daemon"
	otherSubject  = "system:serviceaccount:legion-system:legion-daemon-other"
	otherAccount  = "legion-system/legion-daemon-other"
	// person owns askedSecret, a human-tier secret, so each request of their sessions for it waits
	// on them, and they decide it.
	person      = "ada@example.com"
	askedSecret = "DEEL_API_KEY"
	// brokerAudience is the broker's BROKER_PUBLIC_URL, the audience of each request object.
	brokerAudience = "https://broker.example"
)

// at is fencedProject at epoch value; noEpoch is a request made with no epoch.
func at(value int64) epochfence.Epoch {
	return epochfence.Epoch{Project: fencedProject, Value: value}
}

var noEpoch epochfence.Epoch

// raiseActor is the actor a raise of fencedProject to epoch writes each of its rows as.
func raiseActor(epoch int64) string {
	return "legion-epoch:" + at(epoch).String()
}

// raiseRig is the broker's request machine on a database of its own (storetest.Open), serving
// askedSecret, and person signed in to the broker's approval page (page), where they decide a
// request (requests.Machine.ApplyPageDecision). Every line the machine writes goes to log.
type raiseRig struct {
	st      *store.Store
	machine *requests.Machine
	log     *logtest.Recorder
	page    store.BrowserSessionRef
	// logins is the launcher login of each ServiceAccount subject: the broker keeps one live login
	// for a subject (launcher_credentials_live_subject), and every session of that daemon enrols
	// under it.
	logins map[string]uuid.UUID
}

func newRaiseRig(t *testing.T) *raiseRig {
	t.Helper()
	st := storetest.Open(t)
	local := memory.New(policytest.Secret(askedSecret, person, policy.TierHuman, "deel-v1"))
	capture := &logtest.Recorder{}
	machine := &requests.Machine{
		Store: st, Policy: policytest.Current(t, local), Secrets: local,
		PendingTTL: 12 * time.Hour, Audience: brokerAudience, Skew: time.Minute,
		Replay: (&enroll.Service{Store: st}).Replay, Log: slog.New(capture),
	}
	machine.Chain = requests.NewChainVerifier(st, brokerAudience, time.Minute, machine.Policy)
	secret := make([]byte, 32)
	_, _ = rand.Read(secret) // crypto/rand.Read never fails.
	page := store.BrowserSessionRef{Hash: sha256.Sum256(secret), Login: person}
	if err := st.CreateBrowserSession(context.Background(), store.BrowserSignIn{
		Hash: page.Hash, Login: person, Expires: time.Now().Add(time.Hour),
		Account: store.IssuerSubject{Issuer: "https://accounts.google.com", Subject: "sub-" + person},
	}); err != nil {
		t.Fatalf("sign %s in to the approval page: %v", person, err)
	}
	return &raiseRig{st: st, machine: machine, log: capture, page: page, logins: map[string]uuid.UUID{}}
}

// raiseAnswer is what one background raise answered.
type raiseAnswer struct {
	raised epochfence.Raised
	err    error
}

// waitingBackends is how many backends of r's database wait on a lock. Each test has a database
// of its own (storetest.Open), so one that waits while a write or decision is held is the raise.
func (r *raiseRig) waitingBackends(t *testing.T) int {
	t.Helper()
	var waiting int
	if err := r.st.Pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting); err != nil {
		t.Fatalf("read the backends waiting on a lock: %v", err)
	}
	return waiting
}

// asked is one request a daemon's session made, the session it hangs off, its record, and the
// grant a decision made of it ("" while it has none).
type asked struct {
	enrollment, request, record, grant string
}

// session writes a live session of person's under the launcher login of subject and answers it
// with its key.
func (r *raiseRig) session(t *testing.T, subject string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	ctx := context.Background()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	login, ok := r.logins[subject]
	if !ok {
		login = uuid.New()
		if _, err := r.st.Pool.Exec(ctx, `insert into launcher_credentials (id, service, subject, host, key_thumbprint, public_jwk, expires_at)
			values ($1, 'legion-daemon', $2, 'test-host', $3, '{}'::jsonb, now() + interval '30 days')`, login, subject, thumbprint); err != nil {
			t.Fatalf("insert the launcher login of %s: %v", subject, err)
		}
		r.logins[subject] = login
	}
	enrollment := uuid.NewString()
	if _, err := r.st.Pool.Exec(ctx, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1, 'session', $2, $3, $4, $5, now() + interval '1 hour')`, enrollment, "session-"+enrollment, person, thumbprint, login); err != nil {
		t.Fatalf("insert a session of %s: %v", subject, err)
	}
	return enrollment, key
}

// ask has a new session of subject's daemon ask for askedSecret (requests.Machine.Create), which
// waits on person, and stamps the request with the epoch it was made at: the project and epoch a
// request made with a Legion-Epoch header stores, written here directly, since the five writes
// that store them are not this test's.
func (r *raiseRig) ask(t *testing.T, subject string, epoch epochfence.Epoch) asked {
	t.Helper()
	ctx := context.Background()
	enrollment, key := r.session(t, subject)
	signed, err := record.Sign(key, brokerAudience, []record.AuthorizationDetail{{
		Type: record.KindAgentSecret, Identifier: askedSecret, Actions: []string{"inject"},
	}}, "ACME-1 pays the contractors", "", nil, time.Now())
	if err != nil {
		t.Fatalf("sign the request object: %v", err)
	}
	request, err := r.machine.Create(ctx, enrollment, signed, "")
	if err != nil || request.State != "pending" || request.RecordID == nil {
		t.Fatalf("Create(%s) = %+v, %v; want it pending on %s", askedSecret, request, err, person)
	}
	if epoch != noEpoch {
		if _, err := r.st.Pool.Exec(ctx, `update requests set legion_project=$2, legion_epoch=$3 where id=$1`, request.ID, epoch.Project, epoch.Value); err != nil {
			t.Fatalf("stamp request %s with %s: %v", request.ID, epoch, err)
		}
	}
	return asked{enrollment: enrollment, request: request.ID, record: *request.RecordID}
}

// granted is ask whose request person then approves, and the grant it made.
func (r *raiseRig) granted(t *testing.T, subject string, epoch epochfence.Epoch) asked {
	t.Helper()
	a := r.ask(t, subject, epoch)
	decision, err := r.decide(context.Background(), a.record)
	if err != nil || decision.GrantID == "" {
		t.Fatalf("approve request %s = %+v, %v; want a grant", a.request, decision, err)
	}
	a.grant = decision.GrantID
	return a
}

// decide is person's approval of recordID on the broker's approval page.
func (r *raiseRig) decide(ctx context.Context, recordID string) (requests.Decision, error) {
	return r.machine.ApplyPageDecision(ctx, recordID, true, r.page)
}

// raise is the daemon's raise of fencedProject to epoch, revoking through the machine, as the
// raise route calls it.
func (r *raiseRig) raise(ctx context.Context, epoch int64) (epochfence.Raised, error) {
	return epochfence.Raise(ctx, r.st.Pool, daemonAccount, at(epoch), r.machine)
}

// fence is account's fence epoch for fencedProject, and whether it has a row.
func (r *raiseRig) fence(t *testing.T, account string) (int64, bool) {
	t.Helper()
	var epoch int64
	err := r.st.Pool.QueryRow(context.Background(), `select epoch from legion_epoch_fences where account=$1 and project=$2`, account, fencedProject).Scan(&epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read the fence of %s: %v", account, err)
	}
	return epoch, true
}

// revokedBy is who revoked grant, "" for a live grant.
func (r *raiseRig) revokedBy(t *testing.T, grant string) string {
	t.Helper()
	var by string
	if err := r.st.Pool.QueryRow(context.Background(), `select case when revoked_at is null then '' else coalesce(revoked_by, '?') end from grants where id=$1`, grant).Scan(&by); err != nil {
		t.Fatalf("read grant %s: %v", grant, err)
	}
	return by
}

// state is request's state and who it records as deciding it.
func (r *raiseRig) state(t *testing.T, request string) (state, decidedBy string) {
	t.Helper()
	if err := r.st.Pool.QueryRow(context.Background(), `select state, coalesce(decided_by, '') from requests where id=$1`, request).Scan(&state, &decidedBy); err != nil {
		t.Fatalf("read request %s: %v", request, err)
	}
	return state, decidedBy
}

// liveOlderGrants is every live grant of a request fencedProject's epoch 4 stamps.
func (r *raiseRig) liveOlderGrants(t *testing.T) []string {
	t.Helper()
	rows, err := r.st.Pool.Query(context.Background(), `select g.id::text from grants g join requests q on q.id = g.request_id
		where q.legion_project=$1 and q.legion_epoch=4 and g.revoked_at is null order by g.id`, fencedProject)
	if err != nil {
		t.Fatalf("read the live epoch-4 grants: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the live epoch-4 grants: %v", err)
	}
	return ids
}

// auditRow is one audit row, its ids "" where it names none.
type auditRow struct {
	Kind, Enrollment, Request, Grant string
	Detail                           map[string]any
}

// audited is every audit row actor wrote, in the order they were written.
func (r *raiseRig) audited(t *testing.T, actor string) []auditRow {
	t.Helper()
	rows, err := r.st.Pool.Query(context.Background(), `select kind, coalesce(enrollment_id::text, ''), coalesce(request_id::text, ''), coalesce(grant_id::text, ''), detail
		from audit where actor=$1 order by id`, actor)
	if err != nil {
		t.Fatalf("read the audit rows of %s: %v", actor, err)
	}
	var out []auditRow
	var row auditRow
	if _, err := pgx.ForEachRow(rows, []any{&row.Kind, &row.Enrollment, &row.Request, &row.Grant, &row.Detail}, func() error {
		out = append(out, row)
		row = auditRow{}
		return nil
	}); err != nil {
		t.Fatalf("read the audit rows of %s: %v", actor, err)
	}
	return out
}

// logged is the attributes of each grant-log line (store.GrantLogMessage) the machine wrote
// naming actor, in the order it wrote them.
func (r *raiseRig) logged(t *testing.T, actor string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, record := range r.log.Records() {
		if record.Message != store.GrantLogMessage {
			continue
		}
		line := map[string]any{}
		record.Attrs(func(a slog.Attr) bool {
			line[a.Key] = a.Value.Any()
			return true
		})
		if line["actor"] == actor {
			lines = append(lines, line)
		}
	}
	return lines
}

// ofKind is the rows of kind among rows.
func ofKind(rows []auditRow, kind string) []auditRow {
	var out []auditRow
	for _, row := range rows {
		if row.Kind == kind {
			out = append(out, row)
		}
	}
	return out
}

// linesOfKind is the lines of kind among lines.
func linesOfKind(lines []map[string]any, kind string) []map[string]any {
	var out []map[string]any
	for _, line := range lines {
		if line["kind"] == kind {
			out = append(out, line)
		}
	}
	return out
}

// faultAfterRevoking is the machine's own revocation and raise row, then a fault: a failure after
// the revocation and before the raise commits.
type faultAfterRevoking struct{ *requests.Machine }

var errFault = errors.New("a fault injected after the revocation, before the raise commits")

func (f faultAfterRevoking) NoteRaised(ctx context.Context, tx pgx.Tx, account string, raised epochfence.Raised) error {
	if err := f.Machine.NoteRaised(ctx, tx, account, raised); err != nil {
		return err
	}
	return errFault
}

// heldDecision holds person's decision of one request at stage of the decision
// (requests.Machine.DecisionHook) until release is called: reached is closed once the decision
// stands there, and answer carries what the decision answered once it ends.
type heldDecision struct {
	reached chan struct{}
	answer  chan decisionAnswer
	release func()
}

type decisionAnswer struct {
	decision requests.Decision
	err      error
}

// holdDecision starts person's approval of a, held at stage. The hold is let go when the test
// ends, if the test has not let it go.
func (r *raiseRig) holdDecision(t *testing.T, a asked, stage string) heldDecision {
	t.Helper()
	held := heldDecision{reached: make(chan struct{}), answer: make(chan decisionAnswer, 1)}
	gate := make(chan struct{})
	var reached, released sync.Once
	held.release = func() { released.Do(func() { close(gate) }) }
	t.Cleanup(held.release)
	r.machine.DecisionHook = func(reachedStage string) {
		if reachedStage != stage {
			return
		}
		reached.Do(func() { close(held.reached) })
		<-gate
	}
	go func() {
		decision, err := r.decide(context.Background(), a.record)
		held.answer <- decisionAnswer{decision, err}
	}()
	testwait.Receive(t, "the decision of request "+a.request+" to reach "+stage, held.reached)
	return held
}

// TestARaiseRevokesEachOlderGrantAndPendingRequestInItsTransaction: a raise of a project's Legion
// epoch moves its account's fence row, and in the same transaction ends each pending request and
// revokes each live grant of a lower epoch of that account and project, with the audit rows and
// grant-log lines a session's own revoke writes, under the actor legion-epoch:<project>/<epoch>,
// and one legion_epoch.raised row. It locks the older pending requests before it reads the live
// grants, so a decision that holds its request's lock first leaves a grant the raise revokes, and
// one that comes after finds its request ended.
//
// The named controls: revoke through endGrant, which commits on its own transaction, and the
// fault row fails, since the grant stays revoked; read the live grants before the pending
// requests are locked, and the row whose decision holds its request's lock fails, since the grant
// that decision makes stays live.
func TestARaiseRevokesEachOlderGrantAndPendingRequestInItsTransaction(t *testing.T) {
	t.Parallel()
	t.Run("a raise to 5 revokes and ends only the epoch-4 ones of its account and project", func(t *testing.T) {
		t.Parallel()
		r := newRaiseRig(t)
		ctx := t.Context()
		if first, err := r.raise(ctx, 4); err != nil || first.Retry || len(first.GrantsRevoked) != 0 || len(first.RequestsEnded) != 0 {
			t.Fatalf("the first raise, to 4 = %+v, %v; want the fence moved and nothing revoked", first, err)
		}
		older, newer, unstamped := r.granted(t, daemonSubject, at(4)), r.granted(t, daemonSubject, at(5)), r.granted(t, daemonSubject, noEpoch)
		olderPending, newerPending, unstampedPending := r.ask(t, daemonSubject, at(4)), r.ask(t, daemonSubject, at(5)), r.ask(t, daemonSubject, noEpoch)
		another, anotherPending := r.granted(t, otherSubject, at(4)), r.ask(t, otherSubject, at(4))
		otherProject := epochfence.Epoch{Project: "OPS", Value: 4}
		elsewhere, elsewherePending := r.granted(t, daemonSubject, otherProject), r.ask(t, daemonSubject, otherProject)

		raised, err := r.raise(ctx, 5)
		want := epochfence.Raised{Project: fencedProject, Epoch: 5, GrantsRevoked: []string{older.grant}, RequestsEnded: []string{olderPending.request}}
		if err != nil || !reflect.DeepEqual(raised, want) {
			t.Fatalf("the raise to 5 = %+v, %v; want %+v", raised, err, want)
		}
		actor := raiseActor(5)
		if by := r.revokedBy(t, older.grant); by != actor {
			t.Errorf("the epoch-4 grant is revoked by %q; want %q", by, actor)
		}
		for name, kept := range map[string]asked{"epoch 5": newer, "no epoch": unstamped, "another account's epoch 4": another, "another project's epoch 4": elsewhere} {
			if by := r.revokedBy(t, kept.grant); by != "" {
				t.Errorf("the grant of %s is revoked by %q; want it live", name, by)
			}
		}
		if state, by := r.state(t, olderPending.request); state != "cancelled" || by != actor {
			t.Errorf("the pending epoch-4 request is %s, decided by %q; want cancelled by %q", state, by, actor)
		}
		for name, kept := range map[string]asked{"epoch 5": newerPending, "no epoch": unstampedPending, "another account's epoch 4": anotherPending, "another project's epoch 4": elsewherePending} {
			if state, by := r.state(t, kept.request); state != "pending" || by != "" {
				t.Errorf("the pending request of %s is %s, decided by %q; want it pending", name, state, by)
			}
		}
		if epoch, ok := r.fence(t, daemonAccount); !ok || epoch != 5 {
			t.Errorf("the fence of %s is %d (row %t); want 5", daemonAccount, epoch, ok)
		}

		rows := r.audited(t, actor)
		if got := ofKind(rows, "grant.revoked"); len(got) != 1 || got[0].Grant != older.grant || got[0].Request != older.request || got[0].Enrollment != older.enrollment {
			t.Errorf("the raise's grant.revoked rows = %+v; want one, of grant %s", got, older.grant)
		}
		if got := ofKind(rows, "request.cancelled"); len(got) != 1 || got[0].Request != olderPending.request || got[0].Enrollment != olderPending.enrollment || got[0].Grant != "" {
			t.Errorf("the raise's request.cancelled rows = %+v; want one, of request %s", got, olderPending.request)
		}
		wantRaised := map[string]any{"account": daemonAccount, "project": fencedProject, "epoch": float64(5), "grants_revoked": float64(1), "requests_ended": float64(1)}
		if got := ofKind(rows, "legion_epoch.raised"); len(got) != 1 || got[0].Enrollment != "" || got[0].Request != "" || got[0].Grant != "" || !reflect.DeepEqual(got[0].Detail, wantRaised) {
			t.Errorf("the raise's legion_epoch.raised rows = %+v; want one, naming no enrollment, request or grant, with the detail %v", got, wantRaised)
		}
		if len(rows) != 3 {
			t.Errorf("the raise wrote the audit rows %+v; want its grant.revoked, request.cancelled and legion_epoch.raised rows alone", rows)
		}

		lines := r.logged(t, actor)
		if got := linesOfKind(lines, "grant.revoked"); len(got) != 1 || got[0]["grant_id"] != older.grant {
			t.Errorf("the raise's grant.revoked lines = %v; want one, of grant %s", got, older.grant)
		}
		if got := linesOfKind(lines, "request.cancelled"); len(got) != 1 || got[0]["request_id"] != olderPending.request {
			t.Errorf("the raise's request.cancelled lines = %v; want one, of request %s", got, olderPending.request)
		}
	})

	t.Run("the revoked grant's audit row and grant-log line are a session's own revoke's but for the actor", func(t *testing.T) {
		t.Parallel()
		r := newRaiseRig(t)
		ctx := t.Context()
		own, older := r.granted(t, daemonSubject, at(5)), r.granted(t, daemonSubject, at(4))
		if err := r.machine.RevokeGrant(ctx, own.grant, own.enrollment); err != nil {
			t.Fatalf("the session's own revoke of grant %s: %v", own.grant, err)
		}
		if _, err := r.raise(ctx, 5); err != nil {
			t.Fatalf("the raise to 5: %v", err)
		}
		sessionActor, actor := "session:"+own.enrollment, raiseActor(5)
		if by := r.revokedBy(t, older.grant); by != actor {
			t.Errorf("the epoch-4 grant is revoked by %q; want %q", by, actor)
		}
		byRevoke, byRaise := ofKind(r.audited(t, sessionActor), "grant.revoked"), ofKind(r.audited(t, actor), "grant.revoked")
		if len(byRevoke) != 1 || len(byRaise) != 1 {
			t.Fatalf("grant.revoked rows: the session's revoke %+v, the raise %+v; want one each", byRevoke, byRaise)
		}
		if got, want := byRaise[0], (auditRow{Kind: "grant.revoked", Enrollment: older.enrollment, Request: older.request, Grant: older.grant, Detail: byRevoke[0].Detail}); !reflect.DeepEqual(got, want) {
			t.Errorf("the raise's grant.revoked row = %+v; want the session's revoke's, %+v, of grant %s", got, byRevoke[0], older.grant)
		}
		if want := (auditRow{Kind: "grant.revoked", Enrollment: own.enrollment, Request: own.request, Grant: own.grant, Detail: map[string]any{}}); !reflect.DeepEqual(byRevoke[0], want) {
			t.Errorf("the session's revoke's grant.revoked row = %+v; want %+v", byRevoke[0], want)
		}
		revokeLines, raiseLines := linesOfKind(r.logged(t, sessionActor), "grant.revoked"), linesOfKind(r.logged(t, actor), "grant.revoked")
		if len(revokeLines) != 1 || len(raiseLines) != 1 {
			t.Fatalf("grant.revoked lines: the session's revoke %v, the raise %v; want one each", revokeLines, raiseLines)
		}
		// Each line with its actor taken out and its ids put in their places is one line.
		placed := func(line map[string]any, a asked) map[string]any {
			out := map[string]any{}
			for key, value := range line {
				out[key] = value
			}
			delete(out, "actor")
			for key, id := range map[string]string{"enrollment_id": a.enrollment, "request_id": a.request, "grant_id": a.grant} {
				if out[key] != id {
					t.Errorf("the line %v names %s %v; want %s", line, key, out[key], id)
				}
				out[key] = "<" + key + ">"
			}
			return out
		}
		if got, want := placed(raiseLines[0], older), placed(revokeLines[0], own); !reflect.DeepEqual(got, want) {
			t.Errorf("the raise's grant.revoked line, but for its actor and ids = %v; want the session's revoke's, %v", got, want)
		}
	})

	t.Run("a fault after the revocation leaves no grant revoked and the fence unmoved", func(t *testing.T) {
		t.Parallel()
		r := newRaiseRig(t)
		ctx := t.Context()
		if _, err := r.raise(ctx, 4); err != nil {
			t.Fatalf("the first raise, to 4: %v", err)
		}
		older, olderPending := r.granted(t, daemonSubject, at(4)), r.ask(t, daemonSubject, at(4))
		if raised, err := epochfence.Raise(ctx, r.st.Pool, daemonAccount, at(5), faultAfterRevoking{r.machine}); !errors.Is(err, errFault) {
			t.Fatalf("the raise to 5 with a fault before its commit = %+v, %v; want the fault", raised, err)
		}
		if by := r.revokedBy(t, older.grant); by != "" {
			t.Errorf("the epoch-4 grant is revoked by %q after the raise failed; want it live: the revocation committed apart from the raise", by)
		}
		if state, by := r.state(t, olderPending.request); state != "pending" || by != "" {
			t.Errorf("the pending epoch-4 request is %s, decided by %q, after the raise failed; want it pending", state, by)
		}
		if epoch, ok := r.fence(t, daemonAccount); !ok || epoch != 4 {
			t.Errorf("the fence of %s is %d (row %t) after the raise failed; want 4", daemonAccount, epoch, ok)
		}
		if rows := r.audited(t, raiseActor(5)); len(rows) != 0 {
			t.Errorf("the failed raise left the audit rows %+v; want none", rows)
		}
		if lines := r.logged(t, raiseActor(5)); len(lines) != 0 {
			t.Errorf("the failed raise logged the grant-log lines %v; want none", lines)
		}
	})

	t.Run("a decision held before its request lock finds its request ended", func(t *testing.T) {
		t.Parallel()
		r := newRaiseRig(t)
		ctx := t.Context()
		pending := r.ask(t, daemonSubject, at(4))
		held := r.holdDecision(t, pending, requests.DecisionBeforeRequestLock)
		raised, err := r.raise(ctx, 5)
		if err != nil || !slices.Equal(raised.RequestsEnded, []string{pending.request}) || len(raised.GrantsRevoked) != 0 {
			t.Errorf("the raise to 5 while the decision waits for its request's lock = %+v, %v; want request %s ended and no grant revoked", raised, err, pending.request)
		}
		held.release()
		answer := testwait.Receive(t, "the decision to end once it was let go", held.answer)
		if !errors.Is(answer.err, requests.ErrTerminal) {
			t.Errorf("the decision after the raise = %+v, %v; want requests.ErrTerminal: the raise ended its request", answer.decision, answer.err)
		}
		if live := r.liveOlderGrants(t); len(live) != 0 {
			t.Errorf("the epoch-4 grants %v are live after the raise; want none", live)
		}
	})

	t.Run("a decision held between its request lock and its grant leaves a grant the raise revokes", func(t *testing.T) {
		t.Parallel()
		r := newRaiseRig(t)
		pending := r.ask(t, daemonSubject, at(4))
		held := r.holdDecision(t, pending, requests.DecisionRequestLocked)
		raising := make(chan raiseAnswer, 1)
		var returned atomic.Bool
		go func() {
			raised, err := r.raise(context.Background(), 5)
			returned.Store(true)
			raising <- raiseAnswer{raised, err}
		}()
		// The raise waits on the request row the decision holds, or has returned, which the
		// assertions below then refuse. Each test has a database of its own, so a backend of it that
		// waits on a lock is the raise.
		testwait.Until(t, "the raise to wait on the request row the held decision locked", func() (int, bool) {
			waiting := r.waitingBackends(t)
			return waiting, waiting > 0 || returned.Load()
		})
		held.release()
		answer := testwait.Receive(t, "the decision to end once it was let go", held.answer)
		if answer.err != nil || answer.decision.GrantID == "" {
			t.Fatalf("the held decision = %+v, %v; want a grant: it held its request's lock before the raise", answer.decision, answer.err)
		}
		got := testwait.Receive(t, "the raise to end once the decision committed", raising)
		if got.err != nil || !slices.Equal(got.raised.GrantsRevoked, []string{answer.decision.GrantID}) || len(got.raised.RequestsEnded) != 0 {
			t.Errorf("the raise to 5 = %+v, %v; want grant %s revoked and no request ended", got.raised, got.err, answer.decision.GrantID)
		}
		if live := r.liveOlderGrants(t); len(live) != 0 {
			t.Errorf("the epoch-4 grants %v are live after the raise; want none: the raise read the live grants before the decision's grant committed", live)
		}
	})
}

// TestARaiseOfALowerEpochIsRefusedAndTheSameEpochIsARetry: a raise below the account's fence for
// the project is refused STALE_EPOCH, naming the project, the sent epoch and the fence epoch, and
// changes nothing; a raise to the epoch the fence holds is a retry, which moves nothing, revokes
// nothing and writes no second legion_epoch.raised row. Another account's fence for the same
// project is its own.
func TestARaiseOfALowerEpochIsRefusedAndTheSameEpochIsARetry(t *testing.T) {
	t.Parallel()
	r := newRaiseRig(t)
	ctx := t.Context()
	if first, err := r.raise(ctx, 5); err != nil || first.Retry {
		t.Fatalf("the first raise, to 5 = %+v, %v; want the fence moved", first, err)
	}
	// A grant of epoch 4 the raise to 5 did not revoke: one the fenced writes would refuse, written
	// here directly, which shows what a retry revokes.
	older := r.granted(t, daemonSubject, at(4))

	raised, err := r.raise(ctx, 4)
	var refusal *epochfence.Refusal
	if !errors.As(err, &refusal) || *refusal != (epochfence.Refusal{Code: epochfence.StaleEpoch, Project: fencedProject, Sent: 4, Fence: 5}) {
		t.Fatalf("a raise to 4 over the fence at 5 = %+v, %v; want STALE_EPOCH naming %s, epoch 4 and the fence's 5", raised, err, fencedProject)
	}
	if epoch, ok := r.fence(t, daemonAccount); !ok || epoch != 5 {
		t.Errorf("the fence of %s is %d (row %t) after the refused raise; want 5", daemonAccount, epoch, ok)
	}
	if rows := r.audited(t, raiseActor(4)); len(rows) != 0 {
		t.Errorf("the refused raise wrote the audit rows %+v; want none", rows)
	}

	retry, err := r.raise(ctx, 5)
	if want := (epochfence.Raised{Project: fencedProject, Epoch: 5, Retry: true}); err != nil || !reflect.DeepEqual(retry, want) {
		t.Fatalf("a second raise to 5 = %+v, %v; want the retry %+v", retry, err, want)
	}
	if by := r.revokedBy(t, older.grant); by != "" {
		t.Errorf("the retry revoked the epoch-4 grant (%q); want a retry to revoke nothing", by)
	}
	if rows := ofKind(r.audited(t, raiseActor(5)), "legion_epoch.raised"); len(rows) != 1 {
		t.Errorf("legion_epoch.raised rows of the raises to 5 = %+v; want the first's alone", rows)
	}

	if other, err := epochfence.Raise(ctx, r.st.Pool, otherAccount, at(3), r.machine); err != nil || other.Retry {
		t.Errorf("another account's first raise of %s, to 3 = %+v, %v; want its own fence moved", fencedProject, other, err)
	}
	if epoch, ok := r.fence(t, otherAccount); !ok || epoch != 3 {
		t.Errorf("the fence of %s is %d (row %t); want 3", otherAccount, epoch, ok)
	}
	if epoch, ok := r.fence(t, daemonAccount); !ok || epoch != 5 {
		t.Errorf("the fence of %s is %d (row %t) after another account's raise; want 5", daemonAccount, epoch, ok)
	}
}

// replayFresh is what the rig's replay store, the machine's Replay (enroll.Service.Replay),
// answers for obj's jti, asked in a transaction rolled back after it, so asking records nothing.
func (r *raiseRig) replayFresh(t *testing.T, obj record.RequestObject) bool {
	t.Helper()
	tx, err := r.st.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the replay store's read: %v", err)
	}
	defer tx.Rollback(context.Background())
	fresh, err := r.machine.Replay(oauthstore.WithTx(t.Context(), tx), obj.JTI, obj.Expires)
	if err != nil {
		t.Fatalf("ask the replay store for jti %s: %v", obj.JTI, err)
	}
	return fresh
}

// signAsk is key's request object for askedSecret, signed for audience with reason, and the object
// as the broker reads it, its jti among the rest.
func signAsk(t *testing.T, key *ecdsa.PrivateKey, audience, reason string) (string, record.RequestObject) {
	t.Helper()
	signed, err := record.Sign(key, audience, []record.AuthorizationDetail{{
		Type: record.KindAgentSecret, Identifier: askedSecret, Actions: []string{"inject"},
	}}, reason, "", nil, time.Now())
	if err != nil {
		t.Fatalf("sign the request object: %v", err)
	}
	obj, err := record.VerifyRequestObject(signed, audience, time.Minute, time.Now())
	if err != nil {
		t.Fatalf("read the request object: %v", err)
	}
	return signed, obj
}

// raiseAt has the daemon commit a raise of fencedProject to epoch the first time a Create of r's
// machine reaches stage (requests.Machine.CreateHook), with no transaction of that Create open.
func (r *raiseRig) raiseAt(t *testing.T, stage string, epoch int64) {
	r.machine.CreateHook = func(reached string) {
		if reached != stage {
			return
		}
		r.machine.CreateHook = nil
		if _, err := r.raise(t.Context(), epoch); err != nil {
			t.Errorf("the raise to %d at the stage %q of a request: %v", epoch, stage, err)
		}
	}
}

// TestAStaleRequestCommitsNoReplayIdentifier: a raise from 4 to 5 commits while a credential
// request at epoch 4 stands past the fence's first read (epochfence.Peek), before its request
// object's jti is read or recorded (requests.CreateFencePeeked). The request's transaction then
// reads the fence at 5 and refuses it STALE_EPOCH, and the replay store still reads that jti as
// fresh, so the same request object sent again at epoch 5 is served.
//
// The named control: record the jti through Replay on the pool before the request's transaction
// begins, and the replay store reads it as spent.
func TestAStaleRequestCommitsNoReplayIdentifier(t *testing.T) {
	t.Parallel()
	r := newRaiseRig(t)
	ctx := t.Context()
	if _, err := r.raise(ctx, 4); err != nil {
		t.Fatalf("the first raise, to 4: %v", err)
	}
	enrollment, key := r.session(t, daemonSubject)
	signed, obj := signAsk(t, key, brokerAudience, "ACME-1 pays the contractors")
	r.raiseAt(t, requests.CreateFencePeeked, 5)

	stale := at(4)
	refused, err := r.machine.CreateWithEpoch(ctx, enrollment, signed, "", &stale)
	var refusal *epochfence.Refusal
	if !errors.As(err, &refusal) || *refusal != (epochfence.Refusal{Code: epochfence.StaleEpoch, Project: fencedProject, Sent: 4, Fence: 5}) {
		t.Fatalf("the request at epoch 4, with the raise to 5 committed past its first fence read = %+v, %v; want STALE_EPOCH naming %s, epoch 4 and the fence's 5", refused, err, fencedProject)
	}
	if !r.replayFresh(t, obj) {
		t.Fatalf("the replay store reads the jti %s of the request refused STALE_EPOCH as spent; want it fresh: a request refused for its epoch commits no row, its jti among them", obj.JTI)
	}

	current := at(5)
	served, err := r.machine.CreateWithEpoch(ctx, enrollment, signed, "", &current)
	if err != nil || served.State != "pending" {
		t.Fatalf("the same request object sent again at epoch 5 = %+v, %v; want it pending on %s", served, err, person)
	}
}

// TestAStaleAskALiveGrantAnswersEndsNothingBesideIt: a credential request at epoch 4 that a live
// grant of epoch 4 answers, beside a pending request of the same session signed for another
// broker address, while a raise from 4 to 5 commits once the grant has answered it and before the
// transaction that ends the requests beside that grant begins (requests.CreateGrantReused). That
// transaction reads the fence at 5 and refuses the request STALE_EPOCH: the other broker's request
// is still pending, and the replay store still reads the request object's jti as fresh.
//
// The named control: record the jti in a transaction of its own that reads the fence, before the
// raise, and end the requests beside the grant in a second one after it, and the request is
// served, the other broker's request ended and the jti spent after the raise committed.
func TestAStaleAskALiveGrantAnswersEndsNothingBesideIt(t *testing.T) {
	t.Parallel()
	const anotherBroker = "https://another-broker.example"
	r := newRaiseRig(t)
	ctx := t.Context()
	if _, err := r.raise(ctx, 4); err != nil {
		t.Fatalf("the first raise, to 4: %v", err)
	}
	enrollment, key := r.session(t, daemonSubject)

	// The live grant of epoch 4: a request person approves, stamped with that epoch as a request
	// made with a Legion-Epoch header stores it.
	ownSigned, _ := signAsk(t, key, brokerAudience, "ACME-1 pays the contractors")
	own, err := r.machine.Create(ctx, enrollment, ownSigned, "")
	if err != nil || own.State != "pending" || own.RecordID == nil {
		t.Fatalf("Create(%s) = %+v, %v; want it pending on %s", askedSecret, own, err, person)
	}
	if _, err := r.st.Pool.Exec(ctx, `update requests set legion_project=$2, legion_epoch=$3 where id=$1`, own.ID, fencedProject, 4); err != nil {
		t.Fatalf("stamp request %s with %s: %v", own.ID, at(4), err)
	}
	if decision, err := r.decide(ctx, *own.RecordID); err != nil || decision.GrantID == "" {
		t.Fatalf("approve request %s = %+v, %v; want a grant", own.ID, decision, err)
	}

	// The request the same session made of another broker sharing the database: its request
	// object and its record are signed for that broker's address.
	staleSigned, _ := signAsk(t, key, anotherBroker, "ACME-1 asked of the other broker")
	r.machine.Audience = anotherBroker
	stale, err := r.machine.Create(ctx, enrollment, staleSigned, "")
	r.machine.Audience = brokerAudience
	if err != nil || stale.State != "pending" || stale.RecordID == nil {
		t.Fatalf("Create(%s) on %s = %+v, %v; want a pending request with a record", askedSecret, anotherBroker, stale, err)
	}

	signed, obj := signAsk(t, key, brokerAudience, "ACME-1 asks again")
	r.raiseAt(t, requests.CreateGrantReused, 5)
	epoch := at(4)
	refused, err := r.machine.CreateWithEpoch(ctx, enrollment, signed, "", &epoch)
	var refusal *epochfence.Refusal
	if !errors.As(err, &refusal) || *refusal != (epochfence.Refusal{Code: epochfence.StaleEpoch, Project: fencedProject, Sent: 4, Fence: 5}) {
		t.Errorf("the request at epoch 4 that the grant of epoch 4 answered, with the raise to 5 committed before the ends beside it = request %q %s, %v; want STALE_EPOCH naming %s, epoch 4 and the fence's 5", refused.ID, refused.State, err, fencedProject)
	}
	if state, by := r.state(t, stale.ID); state != "pending" || by != "" {
		t.Errorf("the other broker's request %s is %s, decided by %q; want it pending: a request refused for its epoch ends nothing", stale.ID, state, by)
	}
	if !r.replayFresh(t, obj) {
		t.Errorf("the replay store reads the jti %s of the request refused STALE_EPOCH as spent; want it fresh: a request refused for its epoch commits no row, its jti among them", obj.JTI)
	}
}
