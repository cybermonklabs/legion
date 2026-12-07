// epoch_fence_test.go drives the Legion epoch fence on the real broker api_test.go mounts: the
// raise route, POST /v1/legion-epoch/raise, which a daemon's ServiceAccount calls with the epoch it
// leads at, and which revokes the older epochs' grants of that account and project; and the five
// daemon writes the fence holds (the plan's list L1), each refused below the fence and served as
// before with no epoch.
package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/epochfence"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// wireLegionEpochRaised is POST /v1/legion-epoch/raise's answer as a daemon reads it.
type wireLegionEpochRaised struct {
	Project       string   `json:"project"`
	Epoch         int64    `json:"epoch"`
	GrantsRevoked []string `json:"grants_revoked"`
	RequestsEnded []string `json:"requests_ended"`
	WaitedFor     []string `json:"waited_for"`
}

// raiseLegionEpoch posts a raise with bearer as the calling service's own ServiceAccount token
// and epoch as its one Legion-Epoch field line, none when epoch is "".
func (ts *testServer) raiseLegionEpoch(t *testing.T, bearer, epoch string) (int, []byte) {
	t.Helper()
	headers := map[string]string{"Authorization": "Bearer " + bearer}
	if epoch != "" {
		headers["Legion-Epoch"] = epoch
	}
	return ts.req(t, http.MethodPost, "/v1/legion-epoch/raise", headers, nil)
}

// epochGrant writes a granted request of a session under the launcher login of subject, stamped
// with project and epoch as a request made with a Legion-Epoch header stores them, and its live
// grant, and answers the grant's id. It writes the rows directly, since the writes that store an
// epoch are not this test's.
func (ts *testServer) epochGrant(t *testing.T, subject, project string, epoch int64) string {
	t.Helper()
	ctx := context.Background()
	login, enrollment, request, grant := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	steps := []struct {
		what string
		sql  string
		args []any
	}{
		{"the launcher login of " + subject, `insert into launcher_credentials (id, service, subject, host, key_thumbprint, public_jwk, expires_at)
			values ($1, 'legion-daemon', $2, 'test-host', $3, '{}'::jsonb, now() + interval '30 days')`, []any{login, subject, "thumbprint-" + login.String()}},
		{"a pod enrollment under it", `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
			values ($1, 'pod', $2, $3, $4, now() + interval '1 hour')`, []any{enrollment, "pod-" + enrollment.String(), "thumbprint-" + enrollment.String(), login}},
		{"its granted request", `insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds, legion_project, legion_epoch)
			values ($1, $2, 'test fixture', 'granted', 'v1', 3600, $3, $4)`, []any{request, enrollment, project, epoch}},
		{"its grant", `insert into grants (id, request_id, enrollment_id, expires_at) values ($1, $2, $3, now() + interval '1 hour')`, []any{grant, request, enrollment}},
	}
	for _, step := range steps {
		if _, err := ts.Store.Pool.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("insert %s: %v", step.what, err)
		}
	}
	return grant.String()
}

// TestTheRaiseRouteRefusesAPersonAndAMalformedEpoch: POST /v1/legion-epoch/raise is a service's
// route (serviceAuth), so an account BROKER_POD_OPERATORS maps to a person is refused 403
// PERSON_ACCOUNT; a raise names its epoch in one Legion-Epoch field line of <project>/<epoch>, so
// one with none, or a malformed one, is 400 EPOCH_INPUT; and none of those moves a fence. A raise
// to 5 answers 200 with its project, its epoch, the ids of the grants it revoked (an epoch-4 grant
// of the daemon's, and not another daemon's) and the writes it waited for, and a raise below the
// fence then is 409 STALE_EPOCH naming the project, the sent epoch and the fence's.
func TestTheRaiseRouteRefusesAPersonAndAMalformedEpoch(t *testing.T) {
	t.Parallel()
	const (
		personAccount = "system:serviceaccount:people:raiser"
		personService = "person-raiser"
		personLogin   = "raiser@example.com"
	)
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Enroll.ServiceLogins[personAccount] = personService
		d.Enroll.PodOperators = map[string]string{personAccount: personLogin}
	})
	daemon := ts.accountToken(t, daemonAccount, "", time.Hour)
	fences := func() int {
		t.Helper()
		var n int
		if err := ts.Store.Pool.QueryRow(context.Background(), `select count(*) from legion_epoch_fences`).Scan(&n); err != nil {
			t.Fatalf("count the fence rows: %v", err)
		}
		return n
	}

	if status, body := ts.raiseLegionEpoch(t, ts.accountToken(t, personAccount, "", time.Hour), "INFRA/5"); status != http.StatusForbidden || decode[wireError](t, body).Code != "PERSON_ACCOUNT" {
		t.Errorf("a raise by %s, which BROKER_POD_OPERATORS maps to a person = %d %s; want 403 PERSON_ACCOUNT", personAccount, status, body)
	}
	for name, epoch := range map[string]string{"no Legion-Epoch header": "", "INFRA/x": "INFRA/x", "INFRA/0": "INFRA/0"} {
		if status, body := ts.raiseLegionEpoch(t, daemon, epoch); status != http.StatusBadRequest || decode[wireError](t, body).Code != "EPOCH_INPUT" {
			t.Errorf("a raise with %s = %d %s; want 400 EPOCH_INPUT", name, status, body)
		}
	}
	if n := fences(); n != 0 {
		t.Fatalf("the refused raises wrote %d fence rows; want none", n)
	}

	older := ts.epochGrant(t, daemonAccount, "INFRA", 4)
	another := ts.epochGrant(t, otherDaemonAccount, "INFRA", 4)
	status, body := ts.raiseLegionEpoch(t, daemon, "INFRA/5")
	if status != http.StatusOK {
		t.Fatalf("the daemon's raise to INFRA/5 = %d %s; want 200", status, body)
	}
	raised := decode[wireLegionEpochRaised](t, body)
	if raised.Project != "INFRA" || raised.Epoch != 5 || !slices.Equal(raised.GrantsRevoked, []string{older}) || raised.RequestsEnded == nil || len(raised.RequestsEnded) != 0 {
		t.Errorf("the raise's answer = %+v; want project INFRA, epoch 5, the epoch-4 grant %s revoked and no request ended", raised, older)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || string(fields["waited_for"]) != "[]" {
		t.Errorf("the raise's answer names waited_for %s (%v); want [], the drain's list of the writes it waited for", fields["waited_for"], err)
	}
	for grant, want := range map[string]bool{older: true, another: false} {
		var revoked bool
		if err := ts.Store.Pool.QueryRow(context.Background(), `select revoked_at is not null from grants where id=$1`, grant).Scan(&revoked); err != nil {
			t.Fatalf("read grant %s: %v", grant, err)
		}
		if revoked != want {
			t.Errorf("grant %s revoked = %t after the daemon's raise; want %t", grant, revoked, want)
		}
	}

	status, body = ts.raiseLegionEpoch(t, daemon, "INFRA/4")
	if refusal := decode[wireError](t, body); status != http.StatusConflict || refusal.Code != "STALE_EPOCH" ||
		!strings.Contains(refusal.Error, "INFRA/4") || !strings.Contains(refusal.Error, "epoch 5") {
		t.Errorf("a raise to INFRA/4 over the fence at 5 = %d %s; want 409 STALE_EPOCH naming INFRA/4 and the fence's epoch 5", status, body)
	}
}

// TestARaiseWhoseCallerEndedIsCountedCancelled: a raise to INFRA/6 whose caller goes away while
// its transaction waits on the fence row a test transaction holds FOR UPDATE, or while its drain
// waits on the writes table a test transaction holds, is answered 503 REQUEST_ENDED and counted
// cancelled in broker_answers_total, as every route counts a caller that went away. The machine's
// store is a pool of one connection, so the row watches that backend wait on the lock
// (lockwaittest.Waiting) before it cancels.
//
// The named control: answer a raise's and a drain's error as before, whatever the request's
// context, and both rows are 500 INTERNAL, counted failed.
func TestARaiseWhoseCallerEndedIsCountedCancelled(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"raise", "drain"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			var pid uint32
			ts := newTestServerWith(t, func(d *api.Deps) {
				config := d.Machine.Store.Pool.Config()
				config.MaxConns, config.MinConns = 1, 0
				pool, err := pgxpool.NewWithConfig(testwait.Context(t), config)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(pool.Close)
				if err := pool.QueryRow(testwait.Context(t), `select pg_backend_pid()`).Scan(&pid); err != nil {
					t.Fatal(err)
				}
				d.Machine.Store = &store.Store{Pool: pool}
			})
			ts.raised(t, daemonAccount, "INFRA/5")
			holder, err := ts.Store.Pool.Begin(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			statement, args := `select 1 from legion_epoch_fences where account = $1 and project = 'INFRA' for update`, []any{epochfence.Account(daemonAccount)}
			if stage == "drain" {
				statement, args = `lock table legion_epoch_writes in access exclusive mode`, nil
			}
			if _, err := holder.Exec(testwait.Context(t), statement, args...); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			request := httptest.NewRequest(http.MethodPost, ts.URL+"/v1/legion-epoch/raise", nil).WithContext(ctx)
			request.Header.Set("Authorization", "Bearer "+ts.accountToken(t, daemonAccount, "", time.Hour))
			request.Header.Set(epochfence.Header, "INFRA/6")
			got, done := httptest.NewRecorder(), make(chan struct{})
			go func() {
				defer close(done)
				ts.handler.ServeHTTP(got, request)
			}()
			testwait.Until(t, "the "+stage+" backend to wait on the held lock", func() (bool, bool) {
				var waiting bool
				if err := holder.QueryRow(testwait.Context(t), `select exists (select 1 from pg_stat_activity where pid = $1 and `+lockwaittest.Waiting+`)`, pid).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting, waiting
			})
			cancel()
			testwait.Receive(t, "the cancelled "+stage+" to finish", done)
			const cancelled, failed = `outcome="cancelled",code="HTTP_503",caller_class="service"`, `outcome="failed",code="HTTP_500",caller_class="service"`
			if n := ts.endedCounted(t, "service", cancelled); n != 1 {
				t.Errorf("broker_answers_total{%s} = %d and {%s} = %d, want 1 and 0 for the %s its caller ended", cancelled, n, failed, ts.answersCounted(t, failed), stage)
			}
			if got.Code != http.StatusServiceUnavailable || decode[wireError](t, got.Body.Bytes()).Code != "REQUEST_ENDED" {
				t.Errorf("the %s its caller ended = %d %s, want 503 REQUEST_ENDED", stage, got.Code, got.Body.String())
			}
		})
	}
}

// sendWithEpoch is req with each of epoch as one Legion-Epoch field line of its own: none for no
// epoch, an empty value, or two lines, which req's one value for each header cannot send.
func (ts *testServer) sendWithEpoch(t *testing.T, method, path string, headers map[string]string, epoch []string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	request, err := http.NewRequest(method, ts.URL+path, reader)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		request.Header.Set(k, v)
	}
	for _, value := range epoch {
		request.Header.Add(epochfence.Header, value)
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp.StatusCode, answer
}

// sessionProof is the Proof header of session e for method path, signed now.
func (ts *testServer) sessionProof(t *testing.T, e enrolled, method, path string) map[string]string {
	t.Helper()
	p, err := proof.Sign(e.key, e.id, method, ts.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	return map[string]string{"Proof": p}
}

// launcherProof is the Proof header of launcher l for method path, signed now.
func (ts *testServer) launcherProof(t *testing.T, l launcherLogin, method, path string) map[string]string {
	t.Helper()
	p, err := proof.SignLauncher(l.key, l.id, method, ts.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.SignLauncher: %v", err)
	}
	return map[string]string{"Proof": p}
}

// accountBearer is the Authorization header of account's own projected token, minted now.
func (ts *testServer) accountBearer(t *testing.T, account string) map[string]string {
	t.Helper()
	return map[string]string{"Authorization": "Bearer " + ts.accountToken(t, account, "", time.Hour)}
}

// raised has account raise its fence to epoch, failing t unless the raise answers 200.
func (ts *testServer) raised(t *testing.T, account, epoch string) {
	t.Helper()
	if status, body := ts.raiseLegionEpoch(t, ts.accountToken(t, account, "", time.Hour), epoch); status != http.StatusOK {
		t.Fatalf("%s's raise to %s = %d %s, want 200", account, epoch, status, body)
	}
}

// writtenTables are the tables a fenced write writes, the fence's own among them.
var writtenTables = []string{"requests", "request_secrets", "credential_requests", "grants", "audit", "enrollments", "oauth_pod_sessions", "pod_session_registrars", "legion_epoch_fences"}

// heldRows is every row of each of writtenTables as text, by table, so two reads are equal only
// where nothing between them added, changed or removed a row of them. proof_jtis is not among
// them: each call's own proof spends a jti there before any handler runs.
func (ts *testServer) heldRows(t *testing.T) map[string]string {
	t.Helper()
	held := map[string]string{}
	for _, table := range writtenTables {
		var rows string
		if err := ts.Store.Pool.QueryRow(context.Background(), `select coalesce(string_agg(t::text, E'\n' order by t::text), '') from `+table+` t`).Scan(&rows); err != nil {
			t.Fatalf("read the rows of %s: %v", table, err)
		}
		held[table] = rows
	}
	return held
}

// changedTables is each of writtenTables whose rows differ between two heldRows reads.
func changedTables(before, after map[string]string) []string {
	var changed []string
	for _, table := range writtenTables {
		if before[table] != after[table] {
			changed = append(changed, table)
		}
	}
	return changed
}

// fencedWrite is one daemon write the fence holds, set up on a broker of its own, ts, by
// daemonAccount: send sends it with each of epoch as one Legion-Epoch field line of its own, none
// for no epoch, and served is the status it answers once served. A send the fence refuses writes
// nothing, so the next send is the same write again.
type fencedWrite struct {
	ts     *testServer
	send   func(t *testing.T, epoch ...string) (int, []byte)
	served int
}

// requestWrite is POST /v1/requests as session e, sending one request object signed for name each
// time, with githubApp's field beside it ("" for none). A request the fence refused records no
// jti, so the served send of the same object is no replay.
func requestWrite(t *testing.T, ts *testServer, e enrolled, name, githubApp string) fencedWrite {
	t.Helper()
	body := json.RawMessage(`{"request": "` + signAgentSecretRequest(t, e.key, ts.URL, "a daemon's fenced write", name) + `"` + githubApp + `}`)
	return fencedWrite{ts: ts, served: http.StatusOK, send: func(t *testing.T, epoch ...string) (int, []byte) {
		t.Helper()
		return ts.sendWithEpoch(t, http.MethodPost, "/v1/requests", ts.sessionProof(t, e, http.MethodPost, "/v1/requests"), epoch, body)
	}}
}

// enrolmentWrite is POST /v1/enrollments of one worker pod by daemon's launcher login. With
// existing the pod is enrolled first with no epoch, so each send meets that enrollment
// (enroll.Service's recoverConflict) and is served 200 with it.
func enrolmentWrite(t *testing.T, ts *testServer, daemon launcherLogin, existing bool) fencedWrite {
	t.Helper()
	key, podUID := newSigningKey(t), uuid.NewString()
	body := map[string]any{"kind": "pod", "runtime_id": podUID, "thumbprint": thumbprintOf(t, key),
		"pod_token": ts.podToken(t, workerAccount, podUID), "session_id": "fence-enrolment"}
	w := fencedWrite{ts: ts, served: http.StatusCreated, send: func(t *testing.T, epoch ...string) (int, []byte) {
		t.Helper()
		return ts.sendWithEpoch(t, http.MethodPost, "/v1/enrollments", ts.launcherProof(t, daemon, http.MethodPost, "/v1/enrollments"), epoch, body)
	}}
	if existing {
		if status, answer := w.send(t); status != http.StatusCreated {
			t.Fatalf("the first enrolment of pod %s = %d %s, want 201", podUID, status, answer)
		}
		w.served = http.StatusOK
	}
	return w
}

// fencePodSession is the session name the pod-session rows register and release, for a pod of
// ciphertest.ExchangeRolesAccount, whose exchange entry fixes no session.
const fencePodSession = "implementer-g1"

// fencedWrites are the daemon writes of the plan's list L1, each made as the Legion daemon makes
// it, by daemonAccount: through its token login (serviceLogin) and the worker pods it enrols under
// it, and with its own token on the pod-session routes. POST /v1/requests is a row for each of its
// two bodies, and POST /v1/enrollments a row for a new enrollment and one that meets a live one.
var fencedWrites = []struct {
	name  string
	setUp func(t *testing.T) fencedWrite
}{
	{"POST /v1/requests", func(t *testing.T) fencedWrite {
		ts := newTestServer(t)
		return requestWrite(t, ts, ts.enrolPod(t, ts.serviceLogin(t), "", "fence-requests"), "DEEL_API_KEY", "")
	}},
	{"POST /v1/requests with a github_app body", func(t *testing.T) fencedWrite {
		ts := newGitHubAppFieldServer(t, false).testServer
		return requestWrite(t, ts, ts.enrolPod(t, ts.serviceLogin(t), "", "fence-github-app"), "LEGION_IMPLEMENT_APP",
			`, "github_app": {"owner": "acme", "repositories": ["widgets"], "read_only": true}`)
	}},
	{"POST /v1/enrollments", func(t *testing.T) fencedWrite {
		ts := newTestServer(t)
		return enrolmentWrite(t, ts, ts.serviceLogin(t), false)
	}},
	{"POST /v1/enrollments meeting a live enrollment", func(t *testing.T) fencedWrite {
		ts := newTestServer(t)
		return enrolmentWrite(t, ts, ts.serviceLogin(t), true)
	}},
	{"DELETE /v1/enrollments/{id}", func(t *testing.T) fencedWrite {
		ts := newTestServer(t)
		daemon := ts.serviceLogin(t)
		path := "/v1/enrollments/" + ts.enrolPod(t, daemon, "", "fence-revoke").id
		return fencedWrite{ts: ts, served: http.StatusNoContent, send: func(t *testing.T, epoch ...string) (int, []byte) {
			t.Helper()
			return ts.sendWithEpoch(t, http.MethodDelete, path, ts.launcherProof(t, daemon, http.MethodDelete, path), epoch, nil)
		}}
	}},
	{"POST /v1/oauth/exchange/pod-sessions", func(t *testing.T) fencedWrite {
		ts := newTestServer(t)
		body := map[string]any{"pod_token": ts.rolesPodToken(t, "pod-uid-fence"), "session": fencePodSession}
		return fencedWrite{ts: ts, served: http.StatusOK, send: func(t *testing.T, epoch ...string) (int, []byte) {
			t.Helper()
			return ts.sendWithEpoch(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions", ts.accountBearer(t, daemonAccount), epoch, body)
		}}
	}},
	{"POST /v1/oauth/exchange/pod-sessions/release", func(t *testing.T) fencedWrite {
		ts := newTestServer(t)
		if status, body := ts.registerPodSession(t, ts.accountToken(t, daemonAccount, "", time.Hour), ts.rolesPodToken(t, "pod-uid-fence"), fencePodSession); status != http.StatusOK {
			t.Fatalf("register pod-uid-fence for %s = %d %s, want 200", fencePodSession, status, body)
		}
		body := map[string]any{"sessions": []string{fencePodSession}}
		return fencedWrite{ts: ts, served: http.StatusOK, send: func(t *testing.T, epoch ...string) (int, []byte) {
			t.Helper()
			return ts.sendWithEpoch(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions/release", ts.accountBearer(t, daemonAccount), epoch, body)
		}}
	}},
}

// TestEachDaemonWriteBelowTheFenceIsRefusedAndChangesNothing: each daemon write of the plan's list
// L1, made by the ServiceAccount that raised the fence of INFRA to 5, is refused 409 STALE_EPOCH at
// epoch 4 and 409 EPOCH_NOT_RAISED at epoch 6, and at epoch 1 of OPS, a project the account holds
// no fence row for; each refusal names the project, the sent epoch and the fence's. A malformed
// value, an empty one and two field lines are each 400 EPOCH_INPUT. None of them adds, changes or
// removes a row of the tables a write writes (writtenTables), and epoch 5 is then served. A stale
// request of a GitHub profile that the broker checks before a person is asked sends GitHub no
// access_tokens request, reuses no live grant of its epoch, writes no row and no audit row, and
// broker_answers_total counts each refusal under its code.
//
// The named controls: remove the fence's check from oauthstore.Store.ReleasePodSessions and the
// release's row fails, since epoch 4 releases the registration; give the enrollment route the
// account in another form than the raise's and its row fails, since epoch 4 meets no fence row and
// is EPOCH_NOT_RAISED; serve a write that reads no fence row and the OPS rows fail.
func TestEachDaemonWriteBelowTheFenceIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range fencedWrites {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := row.setUp(t)
			w.ts.raised(t, daemonAccount, "INFRA/5")
			for _, refused := range []struct {
				what   string
				epoch  []string
				status int
				code   string
				says   []string
			}{
				{"a malformed epoch", []string{"INFRA/x"}, http.StatusBadRequest, "EPOCH_INPUT", nil},
				{"an empty value", []string{""}, http.StatusBadRequest, "EPOCH_INPUT", nil},
				{"two field lines", []string{"INFRA/5", "INFRA/5"}, http.StatusBadRequest, "EPOCH_INPUT", nil},
				{"epoch 4 below the fence at 5", []string{"INFRA/4"}, http.StatusConflict, "STALE_EPOCH", []string{"INFRA/4", "project INFRA", "epoch 5"}},
				{"epoch 6 above the fence at 5", []string{"INFRA/6"}, http.StatusConflict, "EPOCH_NOT_RAISED", []string{"INFRA/6", "project INFRA", "epoch 5"}},
				{"epoch 1 of a project the account holds no fence row for", []string{"OPS/1"}, http.StatusConflict, "EPOCH_NOT_RAISED", []string{"OPS/1", "project OPS", "epoch 0"}},
			} {
				before := w.ts.heldRows(t)
				status, body := w.send(t, refused.epoch...)
				var refusal wireError
				_ = json.Unmarshal(body, &refusal) // a served DELETE answers no body, which the status check below reports
				if status != refused.status || refusal.Code != refused.code {
					t.Errorf("%s with %s = %d %s, want %d %s", row.name, refused.what, status, body, refused.status, refused.code)
				}
				for _, word := range refused.says {
					if !strings.Contains(refusal.Error, word) {
						t.Errorf("%s with %s says %q, want it to name %q", row.name, refused.what, refusal.Error, word)
					}
				}
				if changed := changedTables(before, w.ts.heldRows(t)); len(changed) != 0 {
					t.Errorf("%s with %s changed the rows of %v, want none", row.name, refused.what, changed)
				}
			}
			if status, body := w.send(t, "INFRA/5"); status != w.served {
				t.Errorf("%s at epoch 5, the fence's = %d %s, want %d", row.name, status, body, w.served)
			}
		})
	}

	t.Run("a stale request of a GitHub profile checked before a person is asked", func(t *testing.T) {
		t.Parallel()
		service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
		if err != nil {
			t.Fatalf("start the GitHub stand-in: %v", err)
		}
		t.Cleanup(service.Close)
		service.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"ada": 7}}).Answer)
		tokenRequests := func() int {
			n := 0
			for _, seen := range service.Requests() {
				if seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/access_tokens") {
					n++
				}
			}
			return n
		}
		ts := newTestServerWith(t, func(d *api.Deps) {
			local := d.Machine.Secrets.(*memory.Store)
			_, key := githubtest.Key(t)
			value, err := json.Marshal(map[string]string{"app_id": "123456", "private_key": key})
			if err != nil {
				t.Fatalf("encode the github-app secret: %v", err)
			}
			local.Put(policytest.TypeSecret("APP_KEY", testApprover, policy.TierHuman, policy.TypeGitHubApp, string(value)))
			cur := policytest.ProfiledCurrent(t, local, policytest.ProfilesFile(
				`{"name": "APP_KEY", "github": {"accounts": ["ada"], "repositories": ["ada/proofs"], "permissions": {"contents": "read", "metadata": "read"}}}`))
			d.Policy, d.Machine.Policy, d.MachineLogin.Policy = cur, cur, cur
			d.Machine.Minters = map[string]requests.Minter{policy.TypeGitHubApp: secrets.GitHubApp{Base: service.URL()}.Mint}
		})
		pod := ts.enrolPod(t, ts.serviceLogin(t), "", "fence-check")
		ts.raised(t, daemonAccount, "INFRA/5")
		// A live grant of the session's at epoch 4, which a stale request of its names would be
		// handed back: no fenced write makes one once the fence holds 5, so it is made at 5 and
		// its request stamped 4.
		status, body := requestWrite(t, ts, pod, "WORKER_TOKEN", "").send(t, "INFRA/5")
		older := decode[wireCreateRequestResponse](t, body)
		if status != http.StatusOK || older.GrantID == nil {
			t.Fatalf("WORKER_TOKEN at epoch 5 = %d %s, want 200 with a grant", status, body)
		}
		if _, err := ts.Store.Pool.Exec(context.Background(), `update requests set legion_project = 'INFRA', legion_epoch = 4 where id = $1`, older.RequestID); err != nil {
			t.Fatalf("stamp request %s with epoch 4: %v", older.RequestID, err)
		}

		const labels = `outcome="refused",code="STALE_EPOCH",caller_class="session"`
		before, counted := ts.heldRows(t), ts.answersCounted(t, labels)
		for _, name := range []string{"APP_KEY", "WORKER_TOKEN"} {
			if status, body := requestWrite(t, ts, pod, name, "").send(t, "INFRA/4"); status != http.StatusConflict || decode[wireError](t, body).Code != "STALE_EPOCH" {
				t.Errorf("%s at epoch 4 = %d %s, want 409 STALE_EPOCH, not the live epoch-4 grant %s", name, status, body, *older.GrantID)
			}
		}
		if n := tokenRequests(); n != 0 {
			t.Errorf("the stale requests sent GitHub %d access_tokens requests, want none: the fence refuses a request before its check mint", n)
		}
		if changed := changedTables(before, ts.heldRows(t)); len(changed) != 0 {
			t.Errorf("the stale requests changed the rows of %v, want none: no request, audit row, reused or ended grant", changed)
		}
		testwait.Until(t, "broker_answers_total to count both stale requests under STALE_EPOCH", func() (int, bool) {
			n := ts.answersCounted(t, labels)
			return n, n == counted+2
		})

		// The control: the same profile at epoch 5 is checked against GitHub before its person is
		// asked, so the zero count above is the fence's.
		if status, body := requestWrite(t, ts, pod, "APP_KEY", "").send(t, "INFRA/5"); status != http.StatusOK || decode[wireCreateRequestResponse](t, body).State != "pending" {
			t.Fatalf("APP_KEY at epoch 5 = %d %s, want 200 pending", status, body)
		}
		if n := tokenRequests(); n == 0 {
			t.Errorf("APP_KEY at epoch 5 sent GitHub no access_tokens request, want its check mint")
		}
	})
}

// TestAWriteWithNoEpochIsServedAsBefore: the fence is off for a write that carries no epoch and for
// a login that proved no ServiceAccount. Each daemon write of L1 with no Legion-Epoch header is
// served, by an account that holds a fence row for INFRA, and by one that holds none beside another
// account's. A person's machine login, which proved no ServiceAccount, enrols a session, asks for a
// secret, which stores no epoch, and ends the session with a Legion-Epoch header below the
// daemon's fence, and is served each time.
func TestAWriteWithNoEpochIsServedAsBefore(t *testing.T) {
	t.Parallel()
	for _, raiser := range []struct{ what, account string }{
		{"an account that holds a fence row", daemonAccount},
		{"an account that holds none, beside another account's", otherDaemonAccount},
	} {
		for _, row := range fencedWrites {
			t.Run(row.name+" by "+raiser.what, func(t *testing.T) {
				t.Parallel()
				w := row.setUp(t)
				w.ts.raised(t, raiser.account, "INFRA/5")
				if status, body := w.send(t); status != w.served {
					t.Errorf("%s with no %s header = %d %s, want %d", row.name, epochfence.Header, status, body, w.served)
				}
			})
		}
	}

	t.Run("a login that proved no ServiceAccount", func(t *testing.T) {
		t.Parallel()
		ts := newTestServer(t)
		ts.raised(t, daemonAccount, "INFRA/5")
		id, key := ts.mintLauncherCredential(t, testApprover, "example-host-fence")
		person := launcherLogin{id: id, key: key}
		sessionKey := newSigningKey(t)
		status, body := ts.sendWithEpoch(t, http.MethodPost, "/v1/enrollments", ts.launcherProof(t, person, http.MethodPost, "/v1/enrollments"), []string{"INFRA/4"},
			map[string]any{"kind": "session", "runtime_id": uuid.NewString(), "thumbprint": thumbprintOf(t, sessionKey)})
		if status != http.StatusCreated {
			t.Fatalf("a person's session enrolment with epoch 4 = %d %s, want 201", status, body)
		}
		session := enrolled{id: decode[wireEnrolled](t, body).EnrollmentID, key: sessionKey}

		status, body = requestWrite(t, ts, session, "WORKER_TOKEN", "").send(t, "INFRA/4")
		created := decode[wireCreateRequestResponse](t, body)
		if status != http.StatusOK || created.GrantID == nil {
			t.Fatalf("the person's session's request with epoch 4 = %d %s, want 200 with a grant", status, body)
		}
		if stored := ts.column(t, `select coalesce(legion_project || '/' || legion_epoch, 'none') from requests where id = $1`, created.RequestID); !slices.Equal(stored, []string{"none"}) {
			t.Errorf("the person's request stores the epoch %v, want none: its login proved no ServiceAccount", stored)
		}

		path := "/v1/enrollments/" + session.id
		if status, body := ts.sendWithEpoch(t, http.MethodDelete, path, ts.launcherProof(t, person, http.MethodDelete, path), []string{"INFRA/4"}, nil); status != http.StatusNoContent {
			t.Errorf("the person's revoke of the session with epoch 4 = %d %s, want 204", status, body)
		}
	})
}

// TestARequestMadeWithAnEpochStoresItOnItsGrant: a request a daemon's pod makes at epoch 5 stores
// the project and the epoch on its row (requests.legion_project and legion_epoch), which its grant
// carries through its request, and its grant's AirlockConnection carries them, with the fence's
// account of the daemon's login, as does the read of the enrollment's other grants
// (ProxyGrantsOfEnrollment) that a call carried under another grant reads. A request at epoch 5 is
// handed back no live grant of no epoch or of epoch 4, and joins no pending request of either; one
// at epoch 5 is handed back the grant, and joins the pending request, of epoch 5, and one of no
// epoch those of no epoch.
func TestARequestMadeWithAnEpochStoresItOnItsGrant(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	daemon := ts.serviceLogin(t)
	ts.raised(t, daemonAccount, "INFRA/5")
	ask := func(t *testing.T, e enrolled, name string, epoch ...string) (int, wireCreateRequestResponse, []byte) {
		t.Helper()
		status, body := requestWrite(t, ts, e, name, "").send(t, epoch...)
		var created wireCreateRequestResponse
		if status == http.StatusOK {
			created = decode[wireCreateRequestResponse](t, body)
		}
		return status, created, body
	}
	granted := func(t *testing.T, e enrolled, epoch ...string) wireCreateRequestResponse {
		t.Helper()
		status, created, body := ask(t, e, "WORKER_TOKEN", epoch...)
		if status != http.StatusOK || created.GrantID == nil {
			t.Fatalf("WORKER_TOKEN at %v = %d %s, want 200 with a grant", epoch, status, body)
		}
		return created
	}
	pending := func(t *testing.T, e enrolled, epoch ...string) wireCreateRequestResponse {
		t.Helper()
		status, created, body := ask(t, e, "DEEL_API_KEY", epoch...)
		if status != http.StatusOK || created.State != "pending" {
			t.Fatalf("DEEL_API_KEY at %v = %d %s, want 200 pending", epoch, status, body)
		}
		return created
	}
	storedEpoch := func(t *testing.T, request string) string {
		t.Helper()
		stored := ts.column(t, `select coalesce(legion_project || '/' || legion_epoch, 'none') from requests where id = $1`, request)
		if len(stored) != 1 {
			t.Fatalf("request %s has %d rows", request, len(stored))
		}
		return stored[0]
	}
	stamp := func(t *testing.T, request string, epoch int64) {
		t.Helper()
		if _, err := ts.Store.Pool.Exec(context.Background(), `update requests set legion_project = 'INFRA', legion_epoch = $2 where id = $1`, request, epoch); err != nil {
			t.Fatalf("stamp request %s with epoch %d: %v", request, epoch, err)
		}
	}

	t.Run("the request row holds the project and epoch, and its grant is that request's", func(t *testing.T) {
		pod := ts.enrolPod(t, daemon, "", "stores-epoch")
		created := granted(t, pod, "INFRA/5")
		if got := storedEpoch(t, created.RequestID); got != "INFRA/5" {
			t.Errorf("the granted request stores the epoch %s, want INFRA/5", got)
		}
		if of := ts.column(t, `select request_id::text from grants where id = $1`, *created.GrantID); !slices.Equal(of, []string{created.RequestID}) {
			t.Errorf("grant %s is of the requests %v, want %s", *created.GrantID, of, created.RequestID)
		}
		if got := storedEpoch(t, pending(t, pod, "INFRA/5").RequestID); got != "INFRA/5" {
			t.Errorf("the pending request stores the epoch %s, want INFRA/5", got)
		}
	})

	t.Run("its grant's AirlockConnection carries them, and so does a read of the enrollment's other grants", func(t *testing.T) {
		// A server of its own, behind whose airlock WORKER_TOKEN is released: the connection is
		// read by the placeholder a release names.
		proxied := newProxiedTestServer(t, []string{"WORKER_TOKEN"}, func(*api.Deps) {})
		proxiedDaemon := proxied.serviceLogin(t)
		proxied.raised(t, daemonAccount, "INFRA/5")
		pod := proxied.enrolPod(t, proxiedDaemon, "", "airlock-epoch")
		connectionOf := func(t *testing.T, epoch ...string) requests.AirlockConnection {
			t.Helper()
			status, body := requestWrite(t, proxied, pod, "WORKER_TOKEN", "").send(t, epoch...)
			created := decode[wireCreateRequestResponse](t, body)
			if status != http.StatusOK || created.GrantID == nil {
				t.Fatalf("WORKER_TOKEN at %v = %d %s, want 200 with a grant", epoch, status, body)
			}
			status, body = proxied.session(t, pod.key, pod.id, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", nil)
			released := decode[wireAirlockValues](t, body)
			if status != http.StatusOK || released.Airlock == nil {
				t.Fatalf("the release of grant %s = %d %s, want 200 behind the airlock", *created.GrantID, status, body)
			}
			conn, err := proxied.machine.AirlockConnection(context.Background(), released.Airlock.ProxyPassword)
			if err != nil || conn.GrantID != *created.GrantID {
				t.Fatalf("the connection of grant %s's placeholder = %+v, %v", *created.GrantID, conn, err)
			}
			return conn
		}
		account := epochfence.Account(daemonAccount)
		atFive := connectionOf(t, "INFRA/5")
		if want := (epochfence.Epoch{Project: "INFRA", Value: 5}); atFive.Account != account || atFive.Epoch == nil || *atFive.Epoch != want {
			t.Errorf("the connection of the grant at INFRA/5 carries account %q and epoch %v, want %q and %v", atFive.Account, atFive.Epoch, account, want)
		}
		none := connectionOf(t)
		if none.Account != account || none.Epoch != nil {
			t.Errorf("the connection of the grant of no epoch carries account %q and epoch %v, want %q and none", none.Account, none.Epoch, account)
		}
		others, err := proxied.machine.ProxyGrantsOfEnrollment(context.Background(), pod.id, none.GrantID, []string{"WORKER_TOKEN"})
		if err != nil || len(others) != 1 || others[0].GrantID != atFive.GrantID || others[0].Account != account || others[0].Epoch == nil || *others[0].Epoch != *atFive.Epoch {
			t.Errorf("the enrollment's other grants beside %s = %+v, %v; want the grant %s at INFRA/5 of %s", none.GrantID, others, err, atFive.GrantID, account)
		}
	})

	t.Run("a request at epoch 5 is handed back no live grant of no epoch or of epoch 4", func(t *testing.T) {
		pod := ts.enrolPod(t, daemon, "", "reuses-epoch")
		none := granted(t, pod)
		older := granted(t, pod, "INFRA/5")
		if *older.GrantID == *none.GrantID {
			t.Fatalf("WORKER_TOKEN at epoch 5 was handed back the grant %s of no epoch", *none.GrantID)
		}
		stamp(t, older.RequestID, 4)
		newer := granted(t, pod, "INFRA/5")
		if *newer.GrantID == *none.GrantID || *newer.GrantID == *older.GrantID {
			t.Fatalf("WORKER_TOKEN at epoch 5 was handed back %s, want a grant of its own, not the grant %s of no epoch nor %s of epoch 4", *newer.GrantID, *none.GrantID, *older.GrantID)
		}
		if again := granted(t, pod, "INFRA/5"); *again.GrantID != *newer.GrantID {
			t.Errorf("WORKER_TOKEN at epoch 5 again was granted %s, want the epoch-5 grant %s back", *again.GrantID, *newer.GrantID)
		}
		if again := granted(t, pod); *again.GrantID != *none.GrantID {
			t.Errorf("WORKER_TOKEN with no epoch again was granted %s, want the grant %s of no epoch back", *again.GrantID, *none.GrantID)
		}
	})

	t.Run("a request at epoch 5 joins no pending request of no epoch or of epoch 4", func(t *testing.T) {
		for _, other := range []struct {
			what  string
			epoch []string
			stamp int64
		}{
			{"no epoch", nil, 0},
			{"epoch 4", []string{"INFRA/5"}, 4},
		} {
			pod := ts.enrolPod(t, daemon, "", "joins-"+strings.ReplaceAll(other.what, " ", "-"))
			kept := pending(t, pod, other.epoch...)
			if other.stamp != 0 {
				stamp(t, kept.RequestID, other.stamp)
			}
			if status, _, body := ask(t, pod, "DEEL_API_KEY", "INFRA/5"); status != http.StatusConflict || decode[wireError](t, body).Code != "REQUEST_PENDING" {
				t.Errorf("DEEL_API_KEY at epoch 5 beside the pending request of %s = %d %s, want 409 REQUEST_PENDING, not joined to it", other.what, status, body)
			}
			if other.stamp == 0 {
				if joined := pending(t, pod); joined.RequestID != kept.RequestID || !joined.Coalesced {
					t.Errorf("DEEL_API_KEY with no epoch again = %+v, want it joined to %s", joined, kept.RequestID)
				}
			}
		}
		pod := ts.enrolPod(t, daemon, "", "joins-epoch-5")
		kept := pending(t, pod, "INFRA/5")
		if joined := pending(t, pod, "INFRA/5"); joined.RequestID != kept.RequestID || !joined.Coalesced {
			t.Errorf("DEEL_API_KEY at epoch 5 again = %+v, want it joined to the epoch-5 request %s", joined, kept.RequestID)
		}
	})
}
