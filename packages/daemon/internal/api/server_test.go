package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type fakeSource struct {
	state    State
	claims   []supervise.Claim
	observed State
	err      error
	claimErr error
}

func (f fakeSource) State(_ context.Context, _ pgx.Tx) (State, []supervise.Claim, error) {
	if f.err != nil {
		return State{}, nil, f.err
	}
	return f.state, f.claims, nil
}

func (f fakeSource) Record(ctx context.Context, tx pgx.Tx, _ string) (State, error) {
	state, _, err := f.State(ctx, tx)
	return state, err
}

func (f fakeSource) ObservedState(_ context.Context, _ pgx.Tx) (State, error) {
	if f.err != nil {
		return State{}, f.err
	}
	return f.observed, nil
}

func (f fakeSource) Claim(_ context.Context, _ pgx.Tx, token claim.Token) (supervise.Claim, bool, error) {
	if f.claimErr != nil {
		return supervise.Claim{}, false, f.claimErr
	}
	for _, c := range f.claims {
		if c.Token == token {
			return c, true, nil
		}
	}
	return supervise.Claim{}, false, nil
}

func serve(t *testing.T, src StateSource, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	return serveWithTransactions(t, src, &fakeStateTransactions{tx: &fakeTx{}}, method, target)
}

func serveWithTransactions(t *testing.T, src StateSource, txs *fakeStateTransactions, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	server := NewServer("127.0.0.1", 8437, Options{State: src, StateTransactions: txs, Steps: config.DesignGateRootIssues.Steps(), OperatorToken: testOperatorToken})
	request := httptest.NewRequest(method, target, nil)
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	recorder := httptest.NewRecorder()
	server.Handler.ServeHTTP(recorder, request)
	return recorder
}

type fakeStateTransactions struct {
	tx   *fakeTx
	opts pgx.TxOptions
	err  error
}

func (f *fakeStateTransactions) BeginTx(_ context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	f.opts = opts
	if f.err != nil {
		return nil, f.err
	}
	return f.tx, nil
}

type fakeTx struct {
	committed  bool
	rolledBack bool
	bounded    bool
	commitErr  error
}

func (t *fakeTx) Begin(context.Context) (pgx.Tx, error) { return t, nil }
func (t *fakeTx) Commit(context.Context) error {
	t.committed = true
	return t.commitErr
}
func (t *fakeTx) Rollback(context.Context) error {
	t.rolledBack = true
	return nil
}
func (*fakeTx) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	return 0, errors.New("unexpected copy")
}
func (*fakeTx) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return nil }
func (*fakeTx) LargeObjects() pgx.LargeObjects                         { return pgx.LargeObjects{} }
func (*fakeTx) Prepare(context.Context, string, string) (*pgconn.StatementDescription, error) {
	return nil, errors.New("unexpected prepare")
}

func (t *fakeTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	if strings.HasPrefix(sql, "set local statement_timeout = ") {
		t.bounded = true
		return pgconn.CommandTag{}, nil
	}
	return pgconn.CommandTag{}, errors.New("unexpected exec: " + sql)
}
func (*fakeTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected query")
}
func (*fakeTx) QueryRow(context.Context, string, ...any) pgx.Row { return nil }
func (*fakeTx) Conn() *pgx.Conn                                  { return nil }

func TestStateRouteServesTheRecord(t *testing.T) {
	t.Parallel()
	src := fakeSource{state: State{
		Daemon:    DaemonInfo{Project: "legion", SchemaVersion: 1, Boots: 7},
		Admission: Admission{Cap: 2},
	}}

	recorder := serve(t, src, http.MethodGet, "/legion/v1/state")

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if contentType := recorder.Header().Get("Content-Type"); contentType != "application/json" {
		t.Fatalf("content-type = %q, want application/json", contentType)
	}
	var got State
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode body %s: %v", recorder.Body, err)
	}
	if got.Daemon.Project != "legion" || got.Daemon.Boots != 7 || got.Admission.Cap != 2 {
		t.Fatalf("state = %+v, want the source's project, boots and cap", got)
	}
	body := recorder.Body.String()
	for _, want := range []string{`"active":[]`, `"waiting":[]`, `"issues":{}`, `"wakesWaiting":[]`} {
		if !strings.Contains(body, want) {
			t.Fatalf("body %s is missing %s", body, want)
		}
	}
}

func TestStateRouteUsesARepeatableReadOnlyTransaction(t *testing.T) {
	t.Parallel()
	txs := &fakeStateTransactions{tx: &fakeTx{}}

	recorder := serveWithTransactions(t, fakeSource{state: State{}}, txs, http.MethodGet, "/legion/v1/state")

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if txs.opts.IsoLevel != pgx.RepeatableRead || txs.opts.AccessMode != pgx.ReadOnly {
		t.Fatalf("transaction options = %#v, want repeatable-read read-only", txs.opts)
	}
	if !txs.tx.committed {
		t.Fatal("state transaction was not committed")
	}
}

func TestStateRouteServesTheConsumersLagReadAfterTheCommit(t *testing.T) {
	t.Parallel()
	tx := &fakeTx{}
	handled := time.Date(2026, 10, 28, 9, 14, 2, 0, time.UTC)
	oldest := time.Date(2026, 10, 28, 9, 2, 26, 0, time.UTC)
	committedAtRead := false
	server := NewServer("127.0.0.1", 8437, Options{
		Steps: config.DesignGateRootIssues.Steps(), OperatorToken: testOperatorToken,
		State: fakeSource{}, StateTransactions: &fakeStateTransactions{tx: tx},
		ConsumerLag: func(context.Context) []intake.ConsumerLag {
			committedAtRead = tx.committed
			return []intake.ConsumerLag{
				{Name: "legion-go-LEGION-dispatch", LastHandledAt: handled},
				{Name: "legion-go-LEGION-wake", Unavailable: "read the consumer's info: context deadline exceeded"},
				{Name: "legion-go-LEGION-github", Waiting: 412, OldestAt: oldest, OldestAge: 754*time.Second + 600*time.Millisecond, Stalled: true, LastHandledAt: handled},
				{Name: "legion-go-LEGION-other", Waiting: 3, Unavailable: "read the oldest waiting message: nats: permissions violation"},
			}
		},
	})
	recorder := httptest.NewRecorder()
	server.Handler.ServeHTTP(recorder, operatorRead("/legion/v1/state"))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if !committedAtRead {
		t.Fatal("the consumers' lag was read before the state's transaction committed")
	}
	var body struct {
		Consumers json.RawMessage `json:"consumers"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %s: %v", recorder.Body, err)
	}
	want := `[{"name":"legion-go-LEGION-dispatch","waiting":0,"oldestAt":null,"oldestAgeSeconds":null,"lastHandledAt":"2026-10-28T09:14:02Z","stalled":false},` +
		`{"name":"legion-go-LEGION-wake","waiting":0,"oldestAt":null,"oldestAgeSeconds":null,"lastHandledAt":null,"stalled":false,"unavailable":"read the consumer's info: context deadline exceeded"},` +
		`{"name":"legion-go-LEGION-github","waiting":412,"oldestAt":"2026-10-28T09:02:26Z","oldestAgeSeconds":754,"lastHandledAt":"2026-10-28T09:14:02Z","stalled":true},` +
		`{"name":"legion-go-LEGION-other","waiting":3,"oldestAt":null,"oldestAgeSeconds":null,"lastHandledAt":null,"stalled":false,"unavailable":"read the oldest waiting message: nats: permissions violation"}]`
	if string(body.Consumers) != want {
		t.Fatalf("consumers = %s\nwant %s", body.Consumers, want)
	}

	if none := serve(t, fakeSource{}, http.MethodGet, "/legion/v1/state").Body.String(); !strings.Contains(none, `"consumers":[]`) {
		t.Fatalf("state with no consumers = %s, want an empty consumers list", none)
	}
}

func TestStateRouteReportsASourceFailure(t *testing.T) {
	t.Parallel()
	server := NewServer("127.0.0.1", 8437, Options{State: fakeSource{err: errors.New("dial db.internal: refused")},
		StateTransactions: &fakeStateTransactions{tx: &fakeTx{}}, Steps: config.DesignGateRootIssues.Steps(),
		OperatorToken: testOperatorToken, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	request := httptest.NewRequest(http.MethodGet, "/legion/v1/state", nil)
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	recorder := httptest.NewRecorder()
	server.Handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
	var body map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %s: %v", recorder.Body, err)
	}
	if body["error"] == "" {
		t.Fatalf("body = %v, want an error message", body)
	}
}

func TestStateRouteLogsNoErrorWhenTheCallerHangsUp(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	server := NewServer("127.0.0.1", 8437, Options{
		State: fakeSource{err: context.Canceled}, OperatorToken: testOperatorToken,
		StateTransactions: &fakeStateTransactions{tx: &fakeTx{}},
		Log:               slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	recorder := httptest.NewRecorder()

	server.Handler.ServeHTTP(recorder, operatorRead("/legion/v1/state").WithContext(ctx))

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
	if strings.Contains(logged.String(), `"level":"ERROR"`) {
		t.Fatalf("log = %s, want no ERROR line for a caller that hung up", logged.String())
	}
	if !strings.Contains(logged.String(), "api: state source failed") {
		t.Fatalf("log = %s, want the read logged at Debug", logged.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestStateRouteLogsWhichStepOfItsTransactionFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		step string
		txs  *fakeStateTransactions
		want string
	}{
		{"begin", &fakeStateTransactions{err: errors.New("connection refused")}, "api: begin state transaction failed"},
		{"commit", &fakeStateTransactions{tx: &fakeTx{commitErr: pgx.ErrTxCommitRollback}}, "api: commit state transaction failed"},
	} {
		t.Run(tc.step, func(t *testing.T) {
			var logged bytes.Buffer
			server := NewServer("127.0.0.1", 8437, Options{State: fakeSource{}, StateTransactions: tc.txs, OperatorToken: testOperatorToken,
				Log: slog.New(slog.NewJSONHandler(&logged, nil))})
			recorder := httptest.NewRecorder()
			server.Handler.ServeHTTP(recorder, operatorRead("/legion/v1/state"))
			if recorder.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body %s", recorder.Code, recorder.Body)
			}
			if !strings.Contains(logged.String(), `"`+tc.want+`"`) {
				t.Fatalf("log = %s, want the line %q", logged.String(), tc.want)
			}
		})
	}
}

func TestHealthzAnswersWithoutTheStore(t *testing.T) {
	t.Parallel()
	src := fakeSource{err: errors.New("dial db.internal: refused")}

	recorder := serve(t, src, http.MethodGet, "/healthz")

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
}

func TestUnknownPathIsARefusedRoute(t *testing.T) {
	t.Parallel()
	recorder := serve(t, fakeSource{}, http.MethodGet, "/legion/v1/trees")

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", recorder.Code)
	}
	if got := strings.TrimSpace(recorder.Body.String()); got != `{"error":"no route"}` {
		t.Fatalf("body = %s, want {\"error\":\"no route\"}", got)
	}
}

func TestServerBindsTheConfiguredAddressOnly(t *testing.T) {
	t.Parallel()
	server := NewServer("127.0.0.1", 8437, Options{State: fakeSource{}, Steps: config.DesignGateRootIssues.Steps()})
	if server.Addr != "127.0.0.1:8437" {
		t.Fatalf("addr = %q, want 127.0.0.1:8437", server.Addr)
	}
	if server.ReadHeaderTimeout == 0 {
		t.Fatal("ReadHeaderTimeout is unset: a slow-header client would hold the daemon's listener")
	}
}

// The server sends POST /v1/requests to the operator route beside the worker stream, and answers
// "no route" when the daemon serves none.
func TestTheServerMountsTheOperatorRouteOnlyWhenItIsSet(t *testing.T) {
	t.Parallel()
	var served []string
	route := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served = append(served, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusAccepted)
	})
	request := func(opts Options, method string) *httptest.ResponseRecorder {
		opts.State, opts.Steps = fakeSource{}, config.DesignGateRootIssues.Steps()
		recorder := httptest.NewRecorder()
		NewServer("127.0.0.1", 0, opts).Handler.ServeHTTP(recorder, httptest.NewRequest(method, "/v1/requests", strings.NewReader("{}")))
		return recorder
	}
	if got := request(Options{OperatorRequests: route}, http.MethodPost); got.Code != http.StatusAccepted || !slices.Equal(served, []string{"POST /v1/requests"}) {
		t.Fatalf("POST /v1/requests with the route set = %d, served %q, want the route's 202", got.Code, served)
	}
	if got := request(Options{OperatorRequests: route}, http.MethodGet); got.Code == http.StatusAccepted || len(served) != 1 {
		t.Errorf("GET /v1/requests with the route set = %d, served %q, want no route for a GET", got.Code, served)
	}
	if got := request(Options{}, http.MethodPost); got.Code != http.StatusNotFound || strings.TrimSpace(got.Body.String()) != `{"error":"no route"}` {
		t.Errorf("POST /v1/requests with no route = %d %s, want 404 no route", got.Code, got.Body)
	}
}
