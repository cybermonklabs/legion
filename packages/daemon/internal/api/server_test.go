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
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type fakeSource struct {
	state    State
	claims   []supervise.Claim
	observed State
	err      error
	// claimErr is Claim's failure alone, when set: State, Record and ObservedState still answer.
	claimErr error
}

func (f fakeSource) State(_ context.Context, _ pgx.Tx) (State, []supervise.Claim, error) {
	if f.err != nil {
		return State{}, nil, f.err
	}
	return f.state, f.claims, nil
}

// Record is the state's record of one issue, answered as State answers the whole state.
func (f fakeSource) Record(ctx context.Context, tx pgx.Tx, _ string, _ *runtime.CallerPod) (State, []supervise.Claim, error) {
	return f.State(ctx, tx)
}

func (f fakeSource) ObservedState(_ context.Context, _ pgx.Tx) (State, []supervise.Claim, error) {
	if f.err != nil {
		return State{}, nil, f.err
	}
	return f.observed, f.claims, nil
}

// Claim is the claim of token among the claims the source answers beside its state, and false
// where none holds token, or claimErr alone where that is set.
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

// serveWithTransactions asks target of a daemon over src and txs, with the operator's bearer, the
// credential a state read presents (stateReader).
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
	// err is the begin's failure, when set.
	err error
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
	// bounded is whether the route has run its statement bound on this transaction.
	bounded bool
	// commitErr is the commit's answer, nil for one that committed.
	commitErr error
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

// Exec takes the one statement a route runs of its own on this transaction — the state route's
// bound on its own statements — and refuses every other: those belong to a state source, and the
// sources here are fakes that run none.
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
	// A nil Go slice or map on the wire is `null`, which the plugin's schema refuses. The empty
	// record must still be an array and an object — `wakesWaiting` among them, which is empty at
	// every moment outside a wave (contract 53).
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

// The consumers' lag is read from NATS once the state's snapshot has committed, so no NATS read
// holds it open, and served beside the state, each consumer's oldest waiting message and its age
// null when nothing waits or it could not be read, and its last handled null before the first; a
// read NATS did not answer is the consumer's `unavailable`, and the state is still served. A daemon
// with no consumers serves an empty list.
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
	// The handler logs the failure; a logger of the server's own keeps it out of the test output.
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

// A caller that hangs up mid-read — an operator who interrupts the read, a poll past its own
// timeout, a proxy that drops the connection — cuts the state read short with its own context,
// and that says nothing about the daemon: the route answers as it must and logs the read at
// Debug, never as an ERROR line an operator is meant to act on. The daemon's own tests read its
// ERROR lines to judge a boot (internal/daemon's every-installation-read-failed boot), so an
// ERROR logged for a caller's hang-up is a failure reported against the daemon that had none.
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
// The state route's log line names the step of its transaction that failed, with the words each
// step logged before the read ran through store.TransactWith: the begin, or the commit of a read
// that succeeded, which the server answered as not committed. A search for either line still
// finds it.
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

// The daemon resolves no review thread for anyone: the reviewer names the bot threads it accepted
// to the implementer, who resolves them with plain gh as the pull request's author. The route a
// plugin built before DaemonAPIVersion's LEGION-631 entry would post to is no route at all.
func TestTheDeletedThreadsResolveRouteAnswersNoRoute(t *testing.T) {
	t.Parallel()
	recorder := serve(t, fakeSource{}, http.MethodPost, "/legion/v1/threads/resolve")

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", recorder.Code)
	}
	if got := strings.TrimSpace(recorder.Body.String()); got != `{"error":"no route"}` {
		t.Fatalf("body = %s, want {\"error\":\"no route\"}", got)
	}
}
