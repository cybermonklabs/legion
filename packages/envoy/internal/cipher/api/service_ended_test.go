package api_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/internal/ratelimit"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/serviceends"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

const (
	leakedPod = "0f7c1c0e-1111-4222-8333-00000000000a"
	soundPod  = "0f7c1c0e-1111-4222-8333-00000000000b"
)

func (ts *testServer) endsPod(t *testing.T, pod string) {
	t.Helper()
	if _, err := ts.deps.Enroll.EndService(testwait.Context(t), serviceends.End{Kind: serviceends.KindPod, Record: pod, Reason: "its token leaked", By: holdOperatorAccount}); err != nil {
		t.Fatal(err)
	}
}

func statusAndCode(status int, body []byte) string {
	var refusal struct{ Code, Error string }
	_ = json.Unmarshal(body, &refusal)
	if refusal.Code == "" {
		refusal.Code = refusal.Error
	}
	return strings.TrimSpace(fmt.Sprintf("%d %s", status, refusal.Code))
}

type prover struct {
	id  string
	key *ecdsa.PrivateKey
}

func TestAnEndedPodsLoginsLeaveTheCeilingOfItsAccount(t *testing.T) {
	t.Parallel()
	free := ratelimit.Limit{Every: time.Microsecond, Burst: 1 << 20}
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.LauncherLimits = &api.LauncherLimits{PerAddress: free, PerLogin: free, PerAccount: ratelimit.Limit{Every: time.Hour, Burst: 1}}
	})
	ts.endsPod(t, leakedPod)
	for range 3 {
		if got := ts.logsIn(t, leakedPod); got != "403 service_ended" {
			t.Fatalf("the login of the ended pod = %s, want 403 service_ended", got)
		}
	}
	if got := ts.logsIn(t, soundPod); got != "200" {
		t.Errorf("the login of another pod = %s, want 200: the ended pod's logins spent the ceiling of their account", got)
	}
}

func (ts *testServer) logsIn(t *testing.T, pod string) string {
	t.Helper()
	return statusAndCode(ts.tokenLogin(t, ts.accountToken(t, daemonAccount, pod, time.Hour), ts.daemonRequest(t, newSigningKey(t))))
}

func TestAnEndedServiceIsRefusedOnEveryRoute(t *testing.T) {
	t.Parallel()
	const (
		ended  = "403 service_ended"
		unread = "503 DATABASE_UNAVAILABLE"
	)
	free := ratelimit.Limit{Every: time.Microsecond, Burst: 1 << 20}
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.AccountLimit, d.IntrospectionLimit = &free, &free
		d.LauncherLimits = &api.LauncherLimits{PerAddress: free, PerLogin: free, PerAccount: free}
	})
	hold := newHoldRig(t)
	reader, readerKey := hold.withGoogleReader()
	hold.deps.AccountLimit = &free
	hold.restart()

	withoutACredential := map[string]string{
		"POST /v1/launcher-credentials/token":           "a token login, below",
		"POST /v1/oauth/token":                          "TestTokensEndWithTheirOrigin",
		"POST /v1/oauth/exchange/pane-sessions":         "TestTokensEndWithTheirOrigin",
		"POST /v1/oauth/exchange/pane-sessions/release": "a pane's release, below",
		"POST /v1/oauth/device_authorization":           "a person approves the login",
		"POST /v1/secrets/{name}/reread":                "the caller gets no value",
		"GET /.well-known/oauth-authorization-server":   "the same answer for everybody",
		"GET /v1/settings":                              "the same answer for everybody",
		"GET /healthz":                                  "the same answer for everybody",
		"GET /approve/assets/approve.css":               "the same answer for everybody",
		"GET /signin/status":                            "a person's sign-in",
	}
	ask := func(t *testing.T, route api.CallerRoute, pod string) string {
		t.Helper()
		base, token := ts.URL, ""
		switch route.Class {
		case api.KeySetOperator, api.KeySetHoldRead:
			claims, now := hold.issuer.Claims(holdOperatorAccount, holdNATSAudience), time.Now()
			claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(30*time.Minute).Unix()
			claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod}}
			base, token = hold.url, hold.issuer.Mint(t, hold.signer, claims)
		case api.KeySetService:
			token = ts.accountToken(t, daemonAccount, pod, time.Hour)
		case api.KeySetAccount, api.KeySetEdgeListener:
			token = ts.accountToken(t, dispatchAccount, pod, time.Hour)
		default:
			t.Fatalf("api.CallerRoutes names the class %q, which this test cannot call as", route.Class)
		}
		got := send(t, http.DefaultClient, request(t, route.Method, base+concretePath(route.Pattern), nil, map[string]string{"Authorization": "Bearer " + token}))
		return statusAndCode(got.status, got.body)
	}
	proves := map[string]struct {
		refused string
		sign    func(key *ecdsa.PrivateKey, id, method, target string, at time.Time) (string, error)
		of      func(pod string) prover
	}{
		api.CallerLauncher: {"401 LAUNCHER_INVALID", proof.SignLauncher, func(pod string) prover {
			key := newSigningKey(t)
			return prover{ts.podLogin(t, key, pod), key}
		}},
		api.CallerSession: {"401 PROOF_INVALID", proof.Sign, func(pod string) prover {
			id, key := ts.newSessionEnrollment(t, pod, testApprover)
			if _, err := ts.Store.Pool.Exec(t.Context(), `update enrollments set kind = 'pod' where id = $1`, id); err != nil {
				t.Fatal(err)
			}
			return prover{id, key}
		}},
	}
	prove := func(t *testing.T, route api.CallerRoute, who prover) string {
		t.Helper()
		target := ts.URL + concretePath(route.Pattern)
		signed, err := proves[route.Class].sign(who.key, who.id, route.Method, target, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		got := send(t, http.DefaultClient, request(t, route.Method, target, nil, map[string]string{"Proof": signed}))
		return statusAndCode(got.status, got.body)
	}

	var routes, proofRoutes []api.CallerRoute
	before := map[string]string{}
	for _, route := range api.CallerRoutes() {
		name := route.Method + " " + route.Pattern
		_, byProof := proves[route.Class]
		switch {
		case route.Class == api.CallerPerson:
			continue
		case route.Class == api.CallerPublic:
			if withoutACredential[name] == "" {
				t.Errorf("%s asks for no credential: say why an ended pod gains nothing by it, or which test ends its caller", name)
			}
			continue
		case byProof:
			proofRoutes = append(proofRoutes, route)
			before[name] = prove(t, route, proves[route.Class].of(uuid.NewString()))
		default:
			routes = append(routes, route)
			before[name] = ask(t, route, leakedPod)
		}
		if before[name] == ended || before[name] == unread || strings.HasPrefix(before[name], "401 ") {
			t.Fatalf("%s = %s before anything ended", name, before[name])
		}
	}
	readsTheHold := func(t *testing.T, issued time.Time) string {
		t.Helper()
		claims := holdReaderClaims(reader)
		claims["iat"], claims["exp"] = issued.Unix(), issued.Add(50*time.Minute).Unix()
		got := hold.do(http.MethodGet, "/v1/nats-hold", reader.Mint(t, readerKey, claims), nil)
		return statusAndCode(got.status, got.body)
	}
	releasesAPane := func(t *testing.T, pod string) string {
		t.Helper()
		token := ts.machineToken(t, ciphertest.DaemonExchangeAccount, pod)
		return statusAndCode(ts.paneCall(t, "/v1/oauth/exchange/pane-sessions/release", token, map[string]any{"session": "example-pane"}))
	}

	for _, route := range proofRoutes {
		name, want, pod := route.Method+" "+route.Pattern, proves[route.Class].refused, uuid.NewString()
		if strings.HasSuffix(route.Pattern, "/renew") {
			want = "401 ENROLLMENT_NOT_LIVE"
		}
		who := proves[route.Class].of(pod)
		ts.endsPod(t, pod)
		if got := prove(t, route, who); got != want {
			t.Errorf("%s from a %s of the ended pod = %s, want %s", name, route.Class, got, want)
		}
	}
	ts.endsPod(t, leakedPod)
	storeEnd(t, hold.pool, serviceends.KindPod, leakedPod, time.Time{})
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if got := ask(t, route, leakedPod); got != ended {
			t.Errorf("%s from the ended pod = %s, want %s", name, got, ended)
		}
		if got := ask(t, route, soundPod); got != before[name] {
			t.Errorf("%s from another pod = %s, want %s as before the end", name, got, before[name])
		}
	}
	if got := ts.logsIn(t, leakedPod); got != ended {
		t.Errorf("the login of the ended pod = %s, want %s", got, ended)
	}
	if got := ts.logsIn(t, soundPod); got != "200" {
		t.Errorf("the login of another pod = %s, want 200", got)
	}
	if got := releasesAPane(t, leakedPod); got != ended {
		t.Errorf("a pane's release by the ended pod = %s, want %s", got, ended)
	}

	at := time.Now().Add(-5 * time.Minute).Truncate(time.Second)
	storeEnd(t, hold.pool, serviceends.KindAccount, holdGoogleReader, at.Add(500*time.Millisecond))
	for issued, want := range map[time.Time]bool{at.Add(-time.Minute): true, at: true, at.Add(time.Second): false} {
		if got := readsTheHold(t, issued); (got == ended) != want {
			t.Errorf("the hold's reader with a token made %s after its account's end = %s, want it refused: %t", issued.Sub(at), got, want)
		}
	}

	launcher := proves[api.CallerLauncher].of(soundPod)
	for _, pool := range []*pgxpool.Pool{ts.Store.Pool, hold.pool} {
		if _, err := pool.Exec(t.Context(), `alter table service_ends rename to away_service_ends`); err != nil {
			t.Fatal(err)
		}
	}
	for _, route := range routes {
		want := unread
		if strings.HasPrefix(route.Pattern, "/v1/nats/sessions") {
			want = "503 try_again"
		}
		if got := ask(t, route, soundPod); got != want {
			t.Errorf("%s %s while nobody can read the ends = %s, want %s", route.Method, route.Pattern, got, want)
		}
	}
	for _, route := range proofRoutes {
		if route.Class != api.CallerLauncher {
			continue
		}
		if got := prove(t, route, launcher); got != unread {
			t.Errorf("%s %s from a launcher while nobody can read the ends = %s, want %s", route.Method, route.Pattern, got, unread)
		}
	}
	if got := ts.logsIn(t, soundPod); got != unread {
		t.Errorf("a login while nobody can read the ends = %s, want %s", got, unread)
	}
	if got := releasesAPane(t, soundPod); got != unread {
		t.Errorf("a pane's release while nobody can read the ends = %s, want %s", got, unread)
	}
}

func TestAnEndedServiceGetsNothingWhileItsRowIsHeld(t *testing.T) {
	t.Parallel()
	const account = ciphertest.GoogleMachineAccount
	for name, end := range map[string]serviceends.End{
		"a pod":                   {Kind: serviceends.KindPod, Record: leakedPod},
		"a session of an account": {Kind: serviceends.KindAccount, Record: account},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			ts := newTestServer(t)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := ts.Store.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			type holder struct {
				prover
				grant string
			}
			enrolled := func(kind, runtime string) holder {
				id, key := ts.newSessionEnrollment(t, runtime, testApprover)
				grant := ts.askForGrant(t, id, key, "WORKER_TOKEN", 0, false).GrantID
				exec(`insert into airlock_placeholders (placeholder_sha256, placeholder, grant_id, name, slot) values ($1, $1, $2, 'WORKER_TOKEN', 'value')`, "password-of-"+*grant, *grant)
				exec(`update enrollments set kind = $2 where id = $1`, id, kind)
				exec(`update launcher_credentials set service = 'example-fleet', subject = $2, expires_at = now() + interval '59 minutes'
					where id = (select launcher_credential_id from enrollments where id = $1)`, id, google.MachineSubject(google.Identity{Account: account}, id))
				return holder{prover{id, key}, *grant}
			}
			gets := func(who holder) [2]string {
				t.Helper()
				return [2]string{
					statusAndCode(ts.session(t, who.key, who.id, http.MethodPost, "/v1/grants/"+who.grant+"/values", nil)),
					statusAndCode(ts.session(t, who.key, who.id, http.MethodPost, "/v1/requests", map[string]any{
						"request": signAgentSecretRequest(t, who.key, ts.URL, "read it once more", "WORKER_TOKEN"), "session_id": "session-a", "fresh_grant": true,
					})),
				}
			}
			passwords := func(who holder) (left int) {
				t.Helper()
				if err := ts.Store.Pool.QueryRow(ctx, `select count(*) from airlock_placeholders where grant_id = $1`, who.grant).Scan(&left); err != nil {
					t.Fatal(err)
				}
				return left
			}
			kind := "session"
			if end.Kind == serviceends.KindPod {
				kind = "pod"
			}
			ending, staying := enrolled(kind, leakedPod), enrolled("pod", soundPod)
			served := [2]string{"200", "200"}
			for _, who := range []holder{ending, staying} {
				if got := gets(who); got != served {
					t.Fatalf("before the end the values and a new request = %q, want %q", got, served)
				}
			}

			conn, err := pgx.ConnectConfig(ctx, ts.Store.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close(context.Background()) })
			if _, err := conn.Exec(ctx, `begin`); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec(ctx, `select from enrollments where id = $1 for share`, ending.id); err != nil {
				t.Fatal(err)
			}
			renewed := make(chan error, 1)
			go func() {
				_, err := ts.deps.Enroll.Renew(ctx, ending.id, "")
				renewed <- err
			}()
			testwait.UntilBeforeAnswer(t, "it waits for the row with the lock of the end", "the renewal", renewed, func() ([]int32, bool) {
				waiting := storetest.LockWaitersBehind(t, ts.Store.Pool, conn.PgConn().PID())
				return waiting, len(waiting) == 1
			})
			end.Reason, end.By = "its token leaked", holdOperatorAccount
			ends := func() error {
				limited, cancel := context.WithTimeout(ctx, 4*time.Second)
				defer cancel()
				_, err := ts.deps.Enroll.EndService(limited, end)
				return err
			}
			if err := ends(); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the end whose row somebody holds answered %v; want it to run out of time", err)
			}
			if got, want := gets(ending), [2]string{"401 PROOF_INVALID", "401 PROOF_INVALID"}; got != want {
				t.Errorf("after the end the values and a new request = %q, want %q", got, want)
			}
			if left := passwords(ending); left != 0 {
				t.Errorf("the ended service keeps %d airlock passwords", left)
			}
			if got := gets(staying); got != served {
				t.Errorf("for a pod that goes on the values and a new request = %q, want %q", got, served)
			}
			if left := passwords(staying); left != 1 {
				t.Errorf("a pod that goes on has %d airlock passwords, want 1", left)
			}
			if _, err := conn.Exec(ctx, `rollback`); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the renewal that was let in", renewed); err != nil {
				t.Logf("the renewal that was let in = %v", err)
			}
			if err := ends(); err != nil {
				t.Errorf("the same end once the row is free = %v", err)
			}
			if got, want := gets(ending), [2]string{"401 PROOF_INVALID", "401 PROOF_INVALID"}; got != want {
				t.Errorf("after a renewal that was let in the values and a new request = %q, want %q", got, want)
			}
		})
	}
}
