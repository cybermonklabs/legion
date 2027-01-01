package api_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	leakedPod = "0f7c1c0e-1111-4222-8333-00000000000a"
	soundPod  = "0f7c1c0e-1111-4222-8333-00000000000b"
)

func (ts *testServer) endsPod(t *testing.T, pod string) {
	t.Helper()
	err := pgx.BeginTxFunc(testwait.Context(t), ts.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		_, err := ts.deps.Enroll.EndService(t.Context(), tx, serviceends.End{Kind: serviceends.KindPod, Record: pod, Reason: "its token leaked", By: holdOperatorAccount})
		return err
	})
	if err != nil {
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
