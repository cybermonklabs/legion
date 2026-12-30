package api_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/cipherappops"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/openanswer"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	leakedPod = "0f7c1c0e-1111-4222-8333-00000000000a"
	soundPod  = "0f7c1c0e-1111-4222-8333-00000000000b"
)

type endsOf func(ctx context.Context, origins []serviceends.Origin) ([]bool, error)

func (f endsOf) Ended(ctx context.Context, origins ...serviceends.Origin) ([]bool, error) {
	return f(ctx, origins)
}

var nobodyEnded endsOf = func(_ context.Context, origins []serviceends.Origin) ([]bool, error) {
	return make([]bool, len(origins)), nil
}

type endsAtAQuestion struct {
	mu    sync.Mutex
	asked int
	at    int
	fails error
}

func (e *endsAtAQuestion) Ended(_ context.Context, origins ...serviceends.Origin) ([]bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.asked++
	answers := make([]bool, len(origins))
	if e.at > 0 && e.asked >= e.at {
		if e.fails != nil {
			return nil, e.fails
		}
		for i := range answers {
			answers[i] = true
		}
	}
	return answers, nil
}

func (e *endsAtAQuestion) from(question int, fails error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.asked, e.at, e.fails = 0, question, fails
}

func endService(t *testing.T, pool *pgxpool.Pool, end serviceends.End, also ...string) {
	t.Helper()
	end.Reason, end.By = "its token leaked", holdOperatorAccount
	err := pgx.BeginTxFunc(testwait.Context(t), pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := serviceends.StoreEnd(t.Context(), tx, end); err != nil {
			return err
		}
		for _, statement := range also {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func endForGood(t *testing.T, ts *testServer, end serviceends.End) {
	t.Helper()
	end.Reason, end.By = "its token leaked", holdOperatorAccount
	err := pgx.BeginTxFunc(testwait.Context(t), ts.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		_, err := ts.deps.Enroll.EndService(t.Context(), tx, end)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (ts *testServer) podLauncher(t *testing.T, pod string) launcherLogin {
	t.Helper()
	key := newSigningKey(t)
	return launcherLogin{id: ts.podLogin(t, key, pod), key: key}
}

func (ts *testServer) podSession(t *testing.T, pod string) enrolled {
	t.Helper()
	id, key := ts.newSessionEnrollment(t, pod, testApprover)
	if _, err := ts.Store.Pool.Exec(t.Context(), `update enrollments set kind = 'pod' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	return enrolled{id: id, key: key}
}

const noEndCanBeRead = `alter table service_ends rename to away_service_ends`

func statusAndCode(status int, body []byte) string {
	var refusal struct{ Code, Error string }
	_ = json.Unmarshal(body, &refusal)
	if refusal.Code == "" {
		refusal.Code = refusal.Error
	}
	return strings.TrimSpace(fmt.Sprintf("%d %s", status, refusal.Code))
}

func podClaims(claims map[string]any, pod string) map[string]any {
	now := time.Now()
	claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(30*time.Minute).Unix()
	if pod != "" {
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod}}
	}
	return claims
}

func TestAnEndedServiceIsRefusedOnEveryRoute(t *testing.T) {
	t.Parallel()
	const (
		ended  = "403 service_ended"
		unread = "503 DATABASE_UNAVAILABLE"
	)
	free := &ratelimit.Limit{Every: time.Microsecond, Burst: 1 << 20}
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.AccountLimit, d.IntrospectionLimit = free, free
		d.LauncherLimits = &api.LauncherLimits{PerAddress: *free, PerLogin: *free, PerAccount: *free}
	})
	hold := newHoldRig(t)
	reader, readerKey := hold.withGoogleReader()
	hold.deps.AccountLimit = free
	hold.restart()

	whatDecides := map[string]string{
		api.CallerPerson: "a person's sign-in, which is no service's",
	}
	publicRoutes := map[string]string{
		"POST /v1/launcher-credentials/token":               "asked in a_token_login",
		"POST /v1/oauth/token":                              "the exchange asks for its subject and its actor in its own transaction",
		"POST /v1/oauth/exchange/pane-sessions":             "the registration asks for the machine in its own transaction",
		"POST /v1/oauth/exchange/pane-sessions/release":     "the check of the machine's token asks for it",
		"POST /v1/oauth/exchange/actor-bindings/{id}/renew": "the renewal asks for the binding's pod in its own transaction",
		"POST /v1/oauth/device_authorization":               "a person approves the login, and nothing of a service is shown",
		"POST /v1/secrets/{name}/reread":                    "nobody is named, and the caller gets no value",
		"GET /.well-known/oauth-authorization-server":       "the same answer for everybody",
		"GET /v1/settings":                                  "the same answer for everybody",
		"GET /healthz":                                      "the same answer for everybody",
		"GET /approve/assets/approve.css":                   "the same answer for everybody",
		"GET /signin/status":                                "a person's sign-in, which is no service's",
	}
	ask := func(t *testing.T, route api.CallerRoute, pod string) string {
		t.Helper()
		base, token := ts.URL, ""
		switch route.Class {
		case api.KeySetOperator, api.KeySetHoldRead:
			base, token = hold.url, hold.issuer.Mint(t, hold.signer, podClaims(hold.issuer.Claims(holdOperatorAccount, holdNATSAudience), pod))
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

	type prover struct {
		id  string
		key *ecdsa.PrivateKey
	}
	proves := map[string]struct {
		refused string
		sign    func(key *ecdsa.PrivateKey, id, method, target string, at time.Time) (string, error)
		of      func(pod string) prover
		reads   api.CallerRoute
	}{
		api.CallerLauncher: {"401 LAUNCHER_INVALID", proof.SignLauncher, func(pod string) prover { return prover(ts.podLauncher(t, pod)) },
			api.CallerRoute{Class: api.CallerLauncher, Method: http.MethodPost, Pattern: "/v1/enrollments/carried"}},
		api.CallerSession: {"401 PROOF_INVALID", proof.Sign, func(pod string) prover {
			session := ts.podSession(t, pod)
			return prover{session.id, session.key}
		}, api.CallerRoute{Class: api.CallerSession, Method: http.MethodGet, Pattern: "/v1/requests/{id}"}},
	}
	prove := func(route api.CallerRoute, who prover) string {
		target := ts.URL + concretePath(route.Pattern)
		signed, err := proves[route.Class].sign(who.key, who.id, route.Method, target, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		got := send(t, http.DefaultClient, request(t, route.Method, target, nil, map[string]string{"Proof": signed}))
		return statusAndCode(got.status, got.body)
	}

	var routes, proofRoutes []api.CallerRoute
	before, held, leakedPods := map[string]string{}, map[string]prover{}, []string{leakedPod}
	for _, route := range api.CallerRoutes() {
		name := route.Method + " " + route.Pattern
		if whatDecides[route.Class] != "" {
			continue
		}
		if route.Class == api.CallerPublic {
			if publicRoutes[name] == "" {
				t.Errorf("%s asks for no credential: say in publicRoutes why an ended pod gains nothing by it, or what asks", name)
			}
			delete(publicRoutes, name)
			continue
		}
		if class := proves[route.Class]; class.of != nil {
			proofRoutes = append(proofRoutes, route)
			pod := uuid.NewString()
			before[name], held[name], leakedPods = prove(route, class.of(uuid.NewString())), class.of(pod), append(leakedPods, pod)
			for what, got := range map[string]string{name: before[name], "a read of its caller": prove(class.reads, held[name])} {
				if strings.HasPrefix(got, "401 ") {
					t.Fatalf("%s: %s = %s before anything ended", name, what, got)
				}
			}
			continue
		}
		routes = append(routes, route)
		before[name] = ask(t, route, leakedPod)
		if before[name] == ended || before[name] == unread {
			t.Fatalf("%s = %s before anything ended", name, before[name])
		}
	}
	for name := range publicRoutes {
		t.Errorf("publicRoutes names %s, which the broker does not serve without a credential", name)
	}
	readsTheHold := func(t *testing.T, issued time.Time) string {
		claims := holdReaderClaims(reader)
		claims["iat"], claims["exp"] = issued.Unix(), issued.Add(50*time.Minute).Unix()
		got := hold.do(http.MethodGet, "/v1/nats-hold", reader.Mint(t, readerKey, claims), nil)
		return statusAndCode(got.status, got.body)
	}

	for _, pod := range leakedPods {
		endForGood(t, ts, serviceends.End{Kind: serviceends.KindPod, Record: pod})
	}
	endService(t, hold.pool, serviceends.End{Kind: serviceends.KindPod, Record: leakedPod})
	for _, route := range proofRoutes {
		name, want := route.Method+" "+route.Pattern, proves[route.Class].refused
		if strings.HasSuffix(route.Pattern, "/renew") {
			want = "401 ENROLLMENT_NOT_LIVE"
		}
		if got := prove(route, held[name]); got != want {
			t.Errorf("%s from a %s of the ended pod = %s, want %s", name, route.Class, got, want)
		}
		if got := prove(route, proves[route.Class].of(soundPod)); got != before[name] {
			t.Errorf("%s from a %s of the pod that has not ended = %s, want %s as before the end", name, route.Class, got, before[name])
		}
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if got := ask(t, route, leakedPod); got != ended {
			t.Errorf("%s from the ended pod = %s, want %s", name, got, ended)
		}
		for _, pod := range []string{soundPod, ""} {
			if got := ask(t, route, pod); got != before[name] {
				t.Errorf("%s from the pod %q, which has not ended = %s, want %s as before the end", name, pod, got, before[name])
			}
		}
	}

	t.Run("a_token_login", func(t *testing.T) {
		logins := func() (n int) {
			if err := ts.Store.Pool.QueryRow(t.Context(), `select count(*) from launcher_credentials`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		before := logins()
		if got := statusAndCode(ts.tokenLogin(t, ts.accountToken(t, daemonAccount, leakedPod, time.Hour), ts.daemonRequest(t, newSigningKey(t)))); got != ended || logins() != before {
			t.Fatalf("the login of an ended pod = %s and %d logins more, want %s and none", got, logins()-before, ended)
		}
		for i, pod := range []string{uuid.NewString(), ""} {
			if got := statusAndCode(ts.tokenLogin(t, ts.accountToken(t, daemonAccount, pod, time.Hour), ts.daemonRequest(t, newSigningKey(t)))); got != "200" || logins() != before+i+1 {
				t.Fatalf("the login of the pod %q, which has not ended = %s, want 200", pod, got)
			}
		}
	})
	t.Run("the_other_pods_keep_their_accounts_ceiling", func(t *testing.T) {
		once := ratelimit.Limit{Every: time.Hour, Burst: 1}
		ts := newTestServerWith(t, withLimits(&api.LauncherLimits{PerAddress: *free, PerLogin: *free, PerAccount: once}))
		endService(t, ts.Store.Pool, serviceends.End{Kind: serviceends.KindPod, Record: leakedPod})
		for range 3 {
			if got := statusAndCode(ts.tokenLogin(t, ts.accountToken(t, daemonAccount, leakedPod, time.Hour), ts.daemonRequest(t, newSigningKey(t)))); got != ended {
				t.Fatalf("the login of an ended pod = %s, want %s", got, ended)
			}
		}
		if got := statusAndCode(ts.tokenLogin(t, ts.accountToken(t, daemonAccount, soundPod, time.Hour), ts.daemonRequest(t, newSigningKey(t)))); got != "200" {
			t.Fatalf("the login of another pod of its account = %s, want 200: the ended pod's logins spent the ceiling", got)
		}
	})
	t.Run("a_Google_account", func(t *testing.T) {
		if got := readsTheHold(t, time.Now().Add(-5*time.Second)); got == ended {
			t.Fatalf("the hold's reader is ended before its account is")
		}
		at := time.Now().Add(-5 * time.Minute).Truncate(time.Second)
		endService(t, hold.pool, serviceends.End{Kind: serviceends.KindAccount, Record: holdGoogleReader, At: at.Add(500 * time.Millisecond)})
		for issued, want := range map[time.Time]bool{at.Add(-time.Minute): true, at: true, at.Add(time.Second): false, at.Add(61 * time.Second): false} {
			if got := readsTheHold(t, issued); (got == ended) != want {
				t.Errorf("the hold's reader with a token made %s after the end = %s, want it refused: %t", issued.Sub(at), got, want)
			}
		}
	})
	t.Run("nobody_can_read_the_ends", func(t *testing.T) {
		launcher := ts.podLauncher(t, soundPod)
		for _, pool := range []*pgxpool.Pool{ts.Store.Pool, hold.pool} {
			if _, err := pool.Exec(t.Context(), noEndCanBeRead); err != nil {
				t.Fatal(err)
			}
		}
		for _, route := range routes {
			if got := ask(t, route, soundPod); got != unread {
				t.Errorf("%s %s while nobody can read the ends = %s, want %s", route.Method, route.Pattern, got, unread)
			}
		}
		for _, route := range proofRoutes {
			if route.Class != api.CallerLauncher {
				continue
			}
			if got := prove(route, prover(launcher)); got != unread {
				t.Errorf("%s %s from a launcher while nobody can read the ends = %s, want %s", route.Method, route.Pattern, got, unread)
			}
		}
		pane := ts.machineToken(t, ciphertest.DaemonExchangeAccount, soundPod)
		if got := statusAndCode(ts.paneCall(t, "/v1/oauth/exchange/pane-sessions/release", pane, map[string]any{"session": "example-pane"})); got != unread {
			t.Errorf("the release of a pane while nobody can read the ends = %s, want %s", got, unread)
		}
		if got := statusAndCode(ts.tokenLogin(t, ts.accountToken(t, daemonAccount, soundPod, time.Hour), ts.daemonRequest(t, newSigningKey(t)))); got != unread {
			t.Errorf("a login while nobody can read the ends = %s, want %s", got, unread)
		}
	})
}

func TestNothingNewStartsAfterAnEnd(t *testing.T) {
	t.Parallel()
	outcomes := []struct {
		name  string
		fails error
		want  string
	}{
		{"ended", nil, "403 service_ended"},
		{"ends_unread", errors.New("the ends cannot be read"), "503 DATABASE_UNAVAILABLE"},
	}

	t.Run("the_commit_of_a_hold_step", func(t *testing.T) {
		t.Parallel()
		rig := newHoldRig(t)
		ends := &endsAtAQuestion{}
		rig.deps.OpenAnswers = openanswer.New(ends)
		rig.restart()
		step := func(method, path string, body any) {
			t.Helper()
			const admission, commit = 1, 2
			for _, outcome := range outcomes {
				before := rig.holdTables()
				ends.from(commit, outcome.fails)
				if got := rig.do(method, path, rig.operator(), body); statusAndCode(got.status, got.body) != outcome.want {
					t.Errorf("%s %s whose caller is %s before the commit = %d %s, want %s", method, path, outcome.name, got.status, got.body, outcome.want)
				}
				if after := rig.holdTables(); after != before {
					t.Fatalf("%s %s whose caller is %s before the commit was stored:\nbefore %s\nafter %s", method, path, outcome.name, before, after)
				}
			}
			ends.from(0, nil)
			if got := rig.do(method, path, rig.operator(), body); got.status/100 != 2 {
				t.Fatalf("%s %s of a caller that has not ended = %d %s", method, path, got.status, got.body)
			}
			if ends.asked != commit {
				t.Errorf("%s %s asked %d times whether its caller has ended, want at its admission (%d) and at its commit (%d)", method, path, ends.asked, admission, commit)
			}
		}
		step(http.MethodPost, "/v1/nats-hold/restore", rig.restoreBody(1, "released", ""))
		step(http.MethodPut, "/v1/nats-hold", rig.moveBody(1, "prepare", "hold-w"))
		step(http.MethodPut, "/v1/nats-hold/records", rig.recordBody("hold-w", "cohort", "cohort", 0, `{"threshold":3}`))
		step(http.MethodDelete, rig.signedDelete("hold-w", "cohort", "cohort", 1), nil)
		rig.move(2, "held", "hold-w")
		step(http.MethodPut, "/v1/nats-hold/cutover", rig.cutoverBody("session", "done", "hold-w", 3))
	})

	t.Run("the_commit_of_a_path_change", func(t *testing.T) {
		t.Parallel()
		rig := newHoldRig(t)
		ends := &endsAtAQuestion{}
		rig.deps.OpenAnswers = openanswer.New(ends)
		rig.deps.SessionPaths.Store = sessionpath.Store{Pool: rig.pool, Schema: rig.deps.NATSHold.Store.Schema}
		rig.deps.SessionPaths.Rules = sessionpath.Rules{Offer: sessionpath.Offered}
		rig.restart()
		for _, outcome := range outcomes {
			ends.from(2, outcome.fails)
			want := outcome.want
			if outcome.fails != nil {
				want = "503 try_again"
			}
			if got := rig.do(http.MethodPut, pathRoute, rig.operator(), json.RawMessage(pathStep)); statusAndCode(got.status, got.body) != want {
				t.Errorf("the change of a path whose caller is %s before the commit = %d %s, want %s", outcome.name, got.status, got.body, want)
			}
			if stored := rig.count(`select count(*) from session_paths`); stored != 0 {
				t.Fatalf("%d paths are stored for a caller that is %s before the commit", stored, outcome.name)
			}
		}
		ends.from(0, nil)
		rig.do(http.MethodPut, pathRoute, rig.operator(), json.RawMessage(pathStep)).require(t, "the change of a caller that has not ended", http.StatusOK, "")
		if stored := rig.count(`select count(*) from session_paths`); stored != 1 {
			t.Fatalf("%d paths are stored, want 1", stored)
		}
	})

	t.Run("an_operation_as_the_App", func(t *testing.T) {
		t.Parallel()
		ends := &endsAtAQuestion{}
		rig := newAppOpsRig(t, appOpsSetup{ends: ends})
		refuse := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }
		getApp := `{"operation": "` + wire.AppOperationGetApp + `"}`
		redeliver := `{"operation": "` + wire.AppOperationRedeliverHookDelivery + `", "delivery_id": 9}`
		if status, body := rig.post(t, dispatchAccount, getApp); status != http.StatusOK {
			t.Fatalf("the first operation = %d %s, want 200", status, body)
		}
		for _, row := range []struct {
			name, body string
			refused    bool
			ends, sent int
		}{
			{"the_first_send", redeliver, false, 2, 0},
			{"the_send_with_a_new_JSON_Web_Token", getApp, true, 3, 1},
		} {
			for _, outcome := range outcomes {
				rig.github.reset()
				if row.refused {
					rig.github.answerOnce("GET /app", refuse)
				}
				ends.from(row.ends, outcome.fails)
				status, body := rig.post(t, dispatchAccount, row.body)
				if got := statusAndCode(status, []byte(body)); got != outcome.want {
					t.Errorf("%s of a caller that is %s = %s, want %s", row.name, outcome.name, got, outcome.want)
				}
				if sent := rig.github.requests(); len(sent) != row.sent {
					t.Errorf("%s of a caller that is %s: GitHub got %v, want %d calls", row.name, outcome.name, sent, row.sent)
				}
			}
			rig.github.reset()
			if row.refused {
				rig.github.answerOnce("GET /app", refuse)
			}
			ends.from(0, nil)
			if status, body := rig.post(t, dispatchAccount, row.body); status/100 != 2 || len(rig.github.requests()) != row.sent+1 {
				t.Errorf("%s of a caller that has not ended = %d %s after %d calls, want GitHub's answer after %d", row.name, status, body, len(rig.github.requests()), row.sent+1)
			}
		}
	})

	t.Run("the_other_service_has_the_write_already", func(t *testing.T) {
		t.Parallel()
		ends := &endsAtAQuestion{}
		rig := newAppOpsRig(t, appOpsSetup{ends: ends})
		entered, answer := make(chan struct{}), make(chan struct{})
		rig.github.answerOnce("POST /app/hook/deliveries/9/attempts", func(w http.ResponseWriter, _ *http.Request) {
			close(entered)
			<-answer
			w.WriteHeader(http.StatusAccepted)
		})
		outcome := make(chan error, 1)
		client := rig.client(t, dispatchAccount)
		go func() {
			_, err := client.RedeliverHookDelivery(testContext(), 9)
			outcome <- err
		}()
		testwait.Receive(t, "GitHub to get the write", entered)
		ends.from(1, nil)
		if err := rig.open.Look(t.Context()); err != nil {
			t.Fatal(err)
		}
		err := testwait.Receive(t, "the answer of the ended caller to close", outcome)
		if refused := (*cipherappops.RefusedError)(nil); err == nil || errors.As(err, &refused) {
			t.Errorf("the ended caller got %v, want a connection that closed: nobody can say whether GitHub made the write", err)
		}
		close(answer)
		ends.from(0, nil)
		if status, body := rig.post(t, dispatchAccount, `{"operation": "`+wire.AppOperationGetApp+`"}`); status != http.StatusOK {
			t.Fatalf("the next caller = %d %s, want 200", status, body)
		}
		sent := 0
		for _, call := range rig.github.requests() {
			if call.method == http.MethodPost {
				sent++
			}
		}
		if sent != 1 {
			t.Errorf("GitHub got the write %d times, want once: %v", sent, rig.github.requests())
		}
	})
}

type smallBuffers struct{ net.Listener }

func (l smallBuffers) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetWriteBuffer(4 << 10)
	}
	return conn, err
}

type watchedEnds struct {
	serviceends.Store
	failed chan struct{}
}

func (e *watchedEnds) Ended(ctx context.Context, origins ...serviceends.Origin) ([]bool, error) {
	answers, err := e.Store.Ended(ctx, origins...)
	if err != nil {
		e.failed <- struct{}{}
	}
	return answers, err
}

type openCall struct {
	conn     *net.TCPConn
	response *http.Response
	err      error
}

// TestAnOpenAnswerClosesInTime runs on the machine's clock and a server's own connections. Each caller has one
// answer that waits for a locked table, and one of 4 MiB that it does not read.
func TestAnOpenAnswerClosesInTime(t *testing.T) {
	t.Parallel()
	const inTime = 10 * time.Second
	for _, row := range []struct {
		name  string
		away  []string
		close bool
	}{
		{"the_ends_can_be_read", nil, true},
		{"nobody_can_read_the_ends", []string{noEndCanBeRead}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ends := &watchedEnds{failed: make(chan struct{}, 100)}
			open := openanswer.New(ends)
			ts := newTestServerWith(t, func(d *api.Deps) {
				ends.Pool = d.Enroll.Store.Pool
				d.OpenAnswers = open
			})
			server := httptest.NewUnstartedServer(ts.handler)
			server.Listener = smallBuffers{server.Listener}
			open.Watch(server.Config)
			server.Start()
			t.Cleanup(server.Close)
			running, stop := context.WithCancel(t.Context())
			var ending sync.WaitGroup
			ending.Go(func() { open.Run(running) })
			t.Cleanup(func() { stop(); ending.Wait() })

			ts.mintLauncherCredential(t, testApprover, "example-host")
			if _, err := ts.Store.Pool.Exec(t.Context(), `update launcher_credentials set host = repeat('x', $1)`, 4<<20); err != nil {
				t.Fatal(err)
			}
			call := func(pod string) *openCall {
				conn, err := net.Dial("tcp", server.Listener.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = conn.Close() })
				tcp := conn.(*net.TCPConn)
				_ = tcp.SetReadBuffer(4 << 10)
				r := request(t, http.MethodGet, server.URL+"/v1/launcher-credentials?approver="+testApprover, nil,
					map[string]string{"Authorization": "Bearer " + ts.accountToken(t, dispatchAccount, pod, time.Hour)})
				if err := r.Write(conn); err != nil {
					t.Fatal(err)
				}
				return &openCall{conn: tcp}
			}
			begin := func(c *openCall) { c.response, c.err = http.ReadResponse(bufio.NewReader(c.conn), nil) }
			pods := []string{leakedPod, soundPod}
			unread, held := map[string]*openCall{}, map[string]*openCall{}
			for _, pod := range pods {
				unread[pod] = call(pod)
				if begin(unread[pod]); unread[pod].err != nil || unread[pod].response.StatusCode != http.StatusOK {
					t.Fatalf("the answer to the pod %s = %+v, %v, want 200", pod, unread[pod].response, unread[pod].err)
				}
			}
			lock, err := ts.Store.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
			if _, err := lock.Exec(t.Context(), `lock table launcher_credentials in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			answered := make(chan string, len(pods))
			for i, pod := range pods {
				held[pod] = call(pod)
				testwait.Until(t, "the call of the pod "+pod+" to wait for the table", func() (int, bool) {
					waiting := lockWaiters(t, ts.Store.Pool, "launcher_credentials")
					return waiting, waiting == i+1
				})
				go func() {
					begin(held[pod])
					answered <- pod
				}()
			}

			endService(t, ts.Store.Pool, serviceends.End{Kind: serviceends.KindPod, Record: leakedPod}, row.away...)
			start := time.Now()
			if row.close {
				if pod := testwait.Receive(t, "the held answer of the ended caller to close", answered); pod != leakedPod || held[leakedPod].err == nil {
					t.Fatalf("the first call to end is of the pod %s with %v, want the ended pod's with a closed connection", pod, held[pod].err)
				}
				testwait.Until(t, "the connection of the ended caller that reads nothing to close", func() (error, bool) {
					_, err := unread[leakedPod].conn.Write([]byte("x"))
					return err, err != nil
				})
				if took := time.Since(start); took >= inTime {
					t.Errorf("the ended caller's answers closed %s after the end, want less than %s", took, inTime)
				}
				if body, err := io.ReadAll(unread[leakedPod].response.Body); err == nil {
					t.Errorf("the ended caller read its answer whole, %d bytes", len(body))
				}
				testwait.Until(t, "the held answer to be counted as one whose caller has gone", func() (int, bool) {
					counted := ts.answersCounted(t, `outcome="cancelled",code="HTTP_500",caller_class="account"`)
					return counted, counted == 1
				})
				pods = pods[1:]
			} else {
				for range 2 {
					testwait.Receive(t, "a reading of the ends to fail", ends.failed)
				}
			}
			if err := lock.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			for range pods {
				testwait.Receive(t, "a held answer", answered)
			}
			for _, pod := range pods {
				for what, c := range map[string]*openCall{"held": held[pod], "unread": unread[pod]} {
					if c.err != nil {
						t.Errorf("the %s answer to the pod %s ended with %v, want it whole", what, pod, c.err)
						continue
					}
					body, err := io.ReadAll(c.response.Body)
					if err != nil || c.response.StatusCode != http.StatusOK || len(body) < 4<<20 || !json.Valid(body) {
						t.Errorf("the %s answer to the pod %s = %d with %d bytes, %v, want it whole", what, pod, c.response.StatusCode, len(body), err)
					}
				}
			}
		})
	}
}

type answeredCall struct {
	response *http.Response
	err      error
}

// closesWithItsOrigin sends both calls while another transaction holds table, which each of them reads, stores end
// and makes one reading of the ends: ended's connection closes, and sound gets its answer.
func closesWithItsOrigin(t *testing.T, pool *pgxpool.Pool, open *openanswer.Answers, table string, end serviceends.End, ended, sound func() (*http.Response, error)) {
	t.Helper()
	lock, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(t.Context(), `lock table `+table+` in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	waits := func(what string, waiting int, call func() (*http.Response, error)) <-chan answeredCall {
		answered := make(chan answeredCall, 1)
		go func() {
			response, err := call()
			answered <- answeredCall{response, err}
		}()
		testwait.UntilBeforeAnswer(t, "it waits for the table", what, answered, func() (int, bool) {
			now := lockWaiters(t, pool, table)
			return now, now == waiting
		})
		return answered
	}
	endedAnswer, soundAnswer := waits("the call that the end takes", 1, ended), waits("the call beside it", 2, sound)
	endService(t, pool, end)
	if err := open.Look(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the open answer of the ended caller to close", endedAnswer); got.err == nil {
		t.Errorf("the ended caller got %s, want a closed connection", got.response.Status)
	}
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the answer of the other caller", soundAnswer)
	if got.err != nil {
		t.Fatalf("the other caller got %v, want its answer", got.err)
	}
	body, err := io.ReadAll(got.response.Body)
	if err != nil || got.response.StatusCode >= http.StatusInternalServerError || !json.Valid(body) {
		t.Errorf("the other caller got %s %q, %v, want its answer whole", got.response.Status, body, err)
	}
}

func aloneOnItsConnection() *http.Transport { return &http.Transport{DisableKeepAlives: true} }

// TestTheOpenAnswerOfAProofClosesWithItsOrigin is a launcher and a session. A proof names neither a pod nor an
// account, so the login and the enrollment that it proves have to.
func TestTheOpenAnswerOfAProofClosesWithItsOrigin(t *testing.T) {
	t.Parallel()
	call := func(r *http.Request) func() (*http.Response, error) {
		return func() (*http.Response, error) { return aloneOnItsConnection().RoundTrip(r) }
	}
	launcher := func(t *testing.T, ts *testServer, login launcherLogin) func() (*http.Response, error) {
		const path = "/v1/enrollments/carried"
		signed, err := proof.SignLauncher(login.key, login.id, http.MethodPost, ts.URL+path, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return call(request(t, http.MethodPost, ts.URL+path, strings.NewReader(`{"session_ids": ["example-session"]}`), map[string]string{"Proof": signed}))
	}
	machine := func(t *testing.T, ts *testServer) launcherLogin {
		key := newSigningKey(t)
		thumbprint, issued := thumbprintOf(t, key), time.Now().Add(-time.Minute)
		id, err := ts.deps.Enroll.IssueTokenLogin(t.Context(), enroll.TokenLogin{
			Subject: google.MachineSubject(google.Identity{Account: vmAccount}, thumbprint), Service: vmFleet, Host: "example-machine",
			Issued: issued, TokenExpires: issued.Add(time.Hour), Expires: issued.Add(time.Hour), Thumbprint: thumbprint, JWK: json.RawMessage(`{"kty":"EC"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		return launcherLogin{id: id.String(), key: key}
	}
	session := func(t *testing.T, ts *testServer, pod string) func() (*http.Response, error) {
		who := ts.podSession(t, pod)
		return call(ts.sessionCall(t, who.key, who.id, http.MethodGet, "/v1/requests/"+uuid.NewString(), nil, nil))
	}
	pod, account := serviceends.End{Kind: serviceends.KindPod, Record: leakedPod}, serviceends.End{Kind: serviceends.KindAccount, Record: vmAccount}
	for _, row := range []struct {
		name, table  string
		end          serviceends.End
		ended, sound func(t *testing.T, ts *testServer) func() (*http.Response, error)
	}{
		{"a_launcher_of_a_pod", "enrollments", pod,
			func(t *testing.T, ts *testServer) func() (*http.Response, error) {
				return launcher(t, ts, ts.podLauncher(t, leakedPod))
			},
			func(t *testing.T, ts *testServer) func() (*http.Response, error) {
				return launcher(t, ts, ts.podLauncher(t, soundPod))
			}},
		{"a_launcher_of_a_Google_account", "enrollments", account,
			func(t *testing.T, ts *testServer) func() (*http.Response, error) {
				return launcher(t, ts, machine(t, ts))
			},
			func(t *testing.T, ts *testServer) func() (*http.Response, error) {
				return launcher(t, ts, ts.podLauncher(t, soundPod))
			}},
		{"a_session", "requests", pod,
			func(t *testing.T, ts *testServer) func() (*http.Response, error) { return session(t, ts, leakedPod) },
			func(t *testing.T, ts *testServer) func() (*http.Response, error) { return session(t, ts, soundPod) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ts := newTestServerWith(t, func(d *api.Deps) { d.Enroll.Policy = fleetPolicy(t, map[string]string{vmAccount: vmFleet}) })
			closesWithItsOrigin(t, ts.Store.Pool, ts.deps.OpenAnswers, row.table, row.end, row.ended(t, ts), row.sound(t, ts))
		})
	}
}

// TestTheOpenAnswerOfADaemonsMintClosesWithItsPod is the one caller that shows a token of the broker and comes
// from a pod: a daemon that mints a token for a session it registered.
func TestTheOpenAnswerOfADaemonsMintClosesWithItsPod(t *testing.T) {
	t.Parallel()
	f := ciphertest.NewDelegationRig(t)
	mint := func(pod string) func() (*http.Response, error) {
		key := newSigningKey(t)
		traded := ciphertest.TokenForm(t, f.Broker.URL, key, ciphertest.PodExchangeForm(f.Broker.MintSubjectToken(t, ciphertest.DelegationDaemonAccount, pod), ""))
		if traded.Status != http.StatusOK || traded.AccessToken == "" {
			t.Fatalf("the trade of the daemon's pod %s = %d %s, want an access token", pod, traded.Status, traded.Body)
		}
		r := request(t, http.MethodPost, f.Broker.URL+"/v1/oauth/token", strings.NewReader(ciphertest.DelegationForm(f.Subject.Session, traded.AccessToken).Encode()),
			map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
		return func() (*http.Response, error) {
			return cipherclient.NewDPoPTransport(key, aloneOnItsConnection()).RoundTrip(r)
		}
	}
	closesWithItsOrigin(t, f.Broker.Store.Pool, f.Broker.OpenAnswers, "pod_session_registrars",
		serviceends.End{Kind: serviceends.KindPod, Record: leakedPod}, mint(leakedPod), mint(soundPod))
}

// endsAndOne answers as the database does, and that one more origin has ended. A write that is under way keeps
// the database from storing the end of its caller, so a test can only tell the open answers of it like this.
type endsAndOne struct {
	serviceends.Store
	one atomic.Pointer[serviceends.End]
}

func (e *endsAndOne) Ended(ctx context.Context, origins ...serviceends.Origin) ([]bool, error) {
	answers, err := e.Store.Ended(ctx, origins...)
	if end := e.one.Load(); end != nil && err == nil {
		for i, origin := range origins {
			answers[i] = answers[i] || end.Kind == serviceends.KindPod && origin.Pod == end.Record ||
				end.Kind == serviceends.KindAccount && origin.Account == end.Record && !origin.Issued.After(end.At)
		}
	}
	return answers, err
}

func TestTheOpenAnswerOfATradeAndOfAPaneCallClosesWithItsOrigins(t *testing.T) {
	t.Parallel()
	const account, subject = ciphertest.GoogleMachineAccount, "110" + ciphertest.GoogleMachineAccount
	cutoff := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	older, newer := cutoff.Add(-time.Minute), cutoff.Add(time.Minute)
	ofAccount := serviceends.End{Kind: serviceends.KindAccount, Record: account, At: cutoff}
	trade := func(t *testing.T, r *accountRig, form url.Values) func() (*http.Response, error) {
		call := request(t, http.MethodPost, r.URL+"/v1/oauth/token", strings.NewReader(form.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
		return func() (*http.Response, error) {
			return cipherclient.NewDPoPTransport(newSigningKey(t), aloneOnItsConnection()).RoundTrip(call)
		}
	}
	for _, row := range []struct {
		name, table string
		end         serviceends.End
		call        func(t *testing.T, r *accountRig, ended bool) func() (*http.Response, error)
	}{
		{"a_trade_of_a_pod", "oauth_access_tokens", serviceends.End{Kind: serviceends.KindPod, Record: leakedPod}, func(t *testing.T, r *accountRig, ended bool) func() (*http.Response, error) {
			pod := soundPod
			if ended {
				pod = leakedPod
			}
			return trade(t, r, podExchangeForm(r.audienceToken(t, ciphertest.ExchangeAccount, pod, ciphertest.ExchangeAudience, time.Hour), ciphertest.ExchangeSession))
		}},
		{"a_trade_of_a_Google_account", "oauth_access_tokens", ofAccount, func(t *testing.T, r *accountRig, ended bool) func() (*http.Response, error) {
			issued := newer
			if ended {
				issued = older
			}
			return trade(t, r, r.googleForm(r.googleToken(t, account, subject, issued), ciphertest.GoogleMachineSession, ""))
		}},
		{"a_persons_sign_in_on_a_Google_account", "oauth_access_tokens", ofAccount, func(t *testing.T, r *accountRig, ended bool) func() (*http.Response, error) {
			issued := newer
			if ended {
				issued = older
			}
			return trade(t, r, r.signInForm(t, r.googleToken(t, account, subject, issued)))
		}},
		{"a_pane_registration", "oauth_pane_sessions", ofAccount, func(t *testing.T, r *accountRig, ended bool) func() (*http.Response, error) {
			issued := newer
			if ended {
				issued = older
			}
			call := request(t, http.MethodPost, r.URL+"/v1/oauth/exchange/pane-sessions",
				jsonBody(t, map[string]any{"session": "example-pane", "thumbprint": thumbprintOf(t, newSigningKey(t)), "generation": 1}), map[string]string{
					"Authorization": "Bearer " + r.googleToken(t, account, subject, issued), "X-Subject-Token-Type": oauthwire.SubjectTokenTypeGoogle, "Content-Type": "application/json",
				})
			return func() (*http.Response, error) { return aloneOnItsConnection().RoundTrip(call) }
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			issuer := oidctest.New(t)
			r := &accountRig{issuer: issuer, key: issuer.PublishKey(t, "google-key"), testServer: newProfiledTestServer(t, "", func(*api.Deps) {},
				ciphertest.WithGoogleIssuer(issuer), ciphertest.WithGooglePaneRegistrar())}
			for _, ended := range []bool{true, false} {
				r.ends.one.Store(nil)
				lock, err := r.Store.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
				if _, err := lock.Exec(t.Context(), `lock table `+row.table+` in access exclusive mode`); err != nil {
					t.Fatal(err)
				}
				call, answered := row.call(t, r, ended), make(chan answeredCall, 1)
				go func() {
					response, err := call()
					answered <- answeredCall{response, err}
				}()
				testwait.UntilBeforeAnswer(t, "it waits for the table", "the call", answered, func() (int, bool) {
					waiting := lockWaiters(t, r.Store.Pool, row.table)
					return waiting, waiting == 1
				})
				r.ends.one.Store(&row.end)
				if err := r.deps.OpenAnswers.Look(t.Context()); err != nil {
					t.Fatal(err)
				}
				if ended {
					if got := testwait.Receive(t, "the open answer of the ended caller to close", answered); got.err == nil {
						t.Errorf("the ended caller got %s, want a closed connection", got.response.Status)
					}
				}
				if err := lock.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				if ended {
					continue
				}
				if got := testwait.Receive(t, "the answer of the other caller", answered); got.err != nil || got.response.StatusCode != http.StatusOK {
					t.Errorf("the caller beside the end got %+v, %v, want 200", got.response, got.err)
				}
			}
		})
	}
}

// heldAccess holds Dispatch's answer about a project until the test lets it go.
type heldAccess struct {
	asked, answer chan struct{}
}

func (h heldAccess) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	h.asked <- struct{}{}
	select {
	case <-h.answer:
		return projectaccess.Answer{Project: project, Visibility: projectaccess.VisibilityPrivate, Owner: person, Person: person,
			MemberKind: projectaccess.MemberFull, Visible: true, AskedAt: time.Now()}, nil
	case <-ctx.Done():
		return projectaccess.Answer{}, ctx.Err()
	}
}

func (heldAccess) MemberKind(context.Context, string) (string, error) {
	return projectaccess.MemberFull, nil
}

func (heldAccess) States(context.Context, []string) (map[string]projectaccess.Answer, error) {
	return nil, errors.New("this test asks for no states")
}

func TestASignInNamesItsMachineBeforeItWaitsForDispatch(t *testing.T) {
	t.Parallel()
	const account, subject = ciphertest.GoogleMachineAccount, "110" + ciphertest.GoogleMachineAccount
	cutoff := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	end := serviceends.End{Kind: serviceends.KindAccount, Record: account, At: cutoff}
	held := heldAccess{asked: make(chan struct{}, 2), answer: make(chan struct{}, 1)}
	issuer := oidctest.New(t)
	r := &accountRig{issuer: issuer, key: issuer.PublishKey(t, "google-key"), testServer: newProfiledTestServer(t, "", func(*api.Deps) {},
		ciphertest.WithGoogleIssuer(issuer), ciphertest.WithExchangeAccess(held))}
	for _, row := range []struct {
		name   string
		issued time.Time
		ended  bool
	}{
		{"a machine whose account ended", cutoff.Add(-time.Minute), true},
		{"a machine with a newer token", cutoff.Add(time.Minute), false},
	} {
		r.ends.one.Store(nil)
		form := r.signInForm(t, r.googleToken(t, account, subject, row.issued))
		form.Set(oauthwire.FormProjects, ciphertest.ExchangeProject)
		call := request(t, http.MethodPost, r.URL+"/v1/oauth/token", strings.NewReader(form.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
		transport, answered := cipherclient.NewDPoPTransport(newSigningKey(t), aloneOnItsConnection()), make(chan answeredCall, 1)
		go func() {
			response, err := transport.RoundTrip(call)
			answered <- answeredCall{response, err}
		}()
		testwait.Receive(t, "the question to Dispatch about "+row.name, held.asked)
		r.ends.one.Store(&end)
		if err := r.deps.OpenAnswers.Look(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !row.ended {
			held.answer <- struct{}{}
		}
		got := testwait.Receive(t, "the end of the sign-in on "+row.name, answered)
		if row.ended && got.err == nil {
			t.Errorf("the sign-in on %s got %s, want a closed connection", row.name, got.response.Status)
		}
		if !row.ended && (got.err != nil || got.response.StatusCode != http.StatusOK) {
			t.Errorf("the sign-in on %s got %+v, %v, want 200", row.name, got.response, got.err)
		}
	}
}

func lockWaiters(t *testing.T, pool *pgxpool.Pool, table string) (waiting int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select count(*) from pg_locks where not granted and relation = $1::regclass and database = (select oid from pg_database where datname = current_database())`, table).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	return waiting
}
