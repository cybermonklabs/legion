package main

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/openanswer"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheBrokerClosesTheOpenAnswerOfAnEndedAccount runs the compiled broker. Two accounts ask for the machine
// logins, whose table another transaction holds, and the operator ends one of them.
func TestTheBrokerClosesTheOpenAnswerOfAnEndedAccount(t *testing.T) {
	t.Parallel()
	const (
		inTime  = 10 * time.Second
		leaked  = "example-leaked@example-project.iam.gserviceaccount.com"
		sound   = "example-sound@example-project.iam.gserviceaccount.com"
		machine = "/v1/launcher-credentials?approver=" + powersApprover
	)
	google := oidctest.New(t)
	key := google.PublishKey(t, "google-key")
	databaseURL := storetest.URL(t)
	secretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(secretsFile, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	broker := startBroker(t, brokerOptions{Env: []string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + secretsFile,
		"BROKER_GOOGLE_OIDC_ISSUER=" + google.URL(),
		"BROKER_GOOGLE_OIDC_AUDIENCE=" + machineAudience,
		"BROKER_VM_SERVICES=" + pinnedFleetService + "=" + googleVMAccount,
		"BROKER_API_ACCOUNTS=dispatch=google:" + leaked + " dispatch=google:" + sound,
	}})
	connect := func() *pgx.Conn {
		conn, err := pgx.Connect(t.Context(), databaseURL)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	holder, database := connect(), connect()

	type answered struct {
		status int
		body   string
		err    error
	}
	ask := func(account string) answered {
		claims := google.Claims("1234567890", machineAudience)
		claims["email"], claims["email_verified"] = account, true
		claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(50*time.Minute).Unix()
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://"+broker.Addr+machine, nil)
		if err != nil {
			return answered{err: err}
		}
		request.Header.Set("Authorization", "Bearer "+google.Mint(t, key, claims))
		response, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(request)
		if err != nil {
			return answered{err: err}
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		return answered{response.StatusCode, string(body), err}
	}
	for _, account := range []string{leaked, sound} {
		if got := ask(account); got.err != nil || got.status != http.StatusOK {
			t.Fatalf("the machine logins as %s = %d %s, %v, want 200", account, got.status, got.body, got.err)
		}
	}

	lock, err := holder.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Exec(t.Context(), `lock table launcher_credentials in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	answers := map[string]chan answered{leaked: make(chan answered, 1), sound: make(chan answered, 1)}
	waiting := map[string]int{leaked: 1, sound: 2}
	for _, account := range []string{leaked, sound} {
		go func() { answers[account] <- ask(account) }()
		testwait.UntilBeforeAnswer(t, "its call waits for the table", "the call of "+account, answers[account], func() (int, bool) {
			var waiters int
			if err := database.QueryRow(t.Context(), `select count(*) from pg_stat_activity where wait_event_type = 'Lock' and datname = current_database() and query like '%launcher_credentials%'`).Scan(&waiters); err != nil {
				t.Fatal(err)
			}
			return waiters, waiters >= waiting[account]
		})
	}
	err = pgx.BeginTxFunc(t.Context(), database, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		_, err := serviceends.StoreEnd(t.Context(), tx, serviceends.End{Kind: serviceends.KindAccount, Record: leaked, Reason: "its token leaked", By: "operator"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if got := testwait.Receive(t, "the open answer of the ended account to close", answers[leaked]); got.err == nil {
		t.Fatalf("the ended account got %d %s, want a closed connection", got.status, got.body)
	}
	if took := time.Since(start); took >= inTime {
		t.Errorf("the open answer closed %s after the end, want less than %s", took, inTime)
	}
	broker.AwaitRecord(t, openanswer.ClosedMessage, map[string]any{"account": leaked})
	if got := ask(leaked); got.status != http.StatusForbidden || !strings.Contains(got.body, "service_ended") {
		t.Errorf("a new call of the ended account = %d %s, %v, want 403 service_ended", got.status, got.body, got.err)
	}
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the answer of the other account", answers[sound]); got.err != nil || got.status != http.StatusOK {
		t.Errorf("the account beside it got %d %s, %v, want 200", got.status, got.body, got.err)
	}
}

// TestTheServersSpeakHTTP1Alone holds what the close of an open answer rests on: a connection carries one
// answer at a time. On HTTP/2 it would carry those of other callers too.
func TestTheServersSpeakHTTP1Alone(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.Proto) })
	apiServer := newAPIServer(mux, nil)
	for name, configured := range map[string]*http.Server{"the API": apiServer, "the edge": newEdgeServer(mux, nil, slog.New(slog.DiscardHandler), apiServer)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewUnstartedServer(nil)
			server.Config = configured
			server.Start()
			t.Cleanup(server.Close)

			prior := new(http.Protocols)
			prior.SetUnencryptedHTTP2(true)
			client := &http.Client{Transport: &http.Transport{Protocols: prior}}
			if response, err := client.Get(server.URL); err == nil {
				response.Body.Close()
				t.Errorf("the server answered an HTTP/2 client over %s", response.Proto)
			}

			conn, err := net.Dial("tcp", server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: broker.test\r\nConnection: Upgrade, HTTP2-Settings\r\nUpgrade: h2c\r\nHTTP2-Settings: AAMAAABkAAQAoAAAAAIAAAAA\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			response, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			if err != nil || response.StatusCode != http.StatusOK || string(body) != "HTTP/1.1" {
				t.Errorf("the server answered a request to change to HTTP/2 with %d %q, %v, want HTTP/1.1 kept", response.StatusCode, body, err)
			}
		})
	}
}
