package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// refusedDialDSN names a Postgres nothing listens for: every dial to 127.0.0.1:1 is refused, as
// while Postgres or its proxy restarts.
const refusedDialDSN = "postgres://legion@127.0.0.1:1/legion?sslmode=disable&connect_timeout=2"

// attemptLine and storeRefusedText are the lines the daemon writes of a failed attempt of a live
// apply and of a fact the store refused (fact_unapplied.go), spelled out so a test of them fails on
// a release that writes other words.
const (
	attemptLine      = "legion daemon's attempt to apply a claim's fact failed"
	storeRefusedText = "legion daemon could not apply a claim's fact: the store refused it, and the daemon stops"
)

// refusedDialPool is a store pool whose every dial is refused.
func refusedDialPool(t *testing.T) *store.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(refusedDialDSN)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(raw.Close)
	return store.NewPool(raw)
}

// refusedDialHandler answers every claim's ready with the error of a real dial the store refuses,
// as a handler that opens a connection of its own while Postgres restarts would.
type refusedDialHandler struct{}

func (refusedDialHandler) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if _, ok := fact.(intake.ClaimReady); !ok {
		return intake.Result{}, nil
	}
	conn, err := pgconn.Connect(ctx, refusedDialDSN)
	if err == nil {
		conn.Close(ctx)
		return intake.Result{}, errors.New("a dial to 127.0.0.1:1 was answered")
	}
	return intake.Result{}, err
}

// refusingHandler answers every claim's ready with refusal.
type refusingHandler struct{ refusal error }

func (h refusingHandler) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if _, ok := fact.(intake.ClaimReady); ok {
		return intake.Result{}, h.refusal
	}
	return intake.Result{}, nil
}

// connectionRuntime is a runtime over pool with handler, logging to a buffer, alerting through a
// route with no topic, and stopping after life (w.life), which ends a live apply's retries.
func connectionRuntime(t *testing.T, pool *store.Pool, handler intake.Handler, life time.Duration) (*workflowRuntime, *testlog.Buffer) {
	t.Helper()
	logged := &testlog.Buffer{}
	log := slog.New(slog.NewJSONHandler(logged, nil))
	alerts, err := alertline.NewRoute(t.Context(), log, "LEGION", "")
	if err != nil {
		t.Fatal(err)
	}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{handler}, log: log, alerts: alerts, dispatchProject: "LEGION",
		limits: replayLimits, failed: make(chan error, 1)}
	w.life, w.endLife = context.WithTimeout(context.Background(), life)
	t.Cleanup(w.endLife)
	return w, logged
}

// A live ready applied while the store refuses every dial (a real refused dial, a
// *pgconn.ConnectError with no SQLSTATE and no SafeToRetry mark) is the store's failure: the
// daemon stops (w.failed), as every failed fact stopped it before, and the fact is not left
// unapplied as its own, its claim held back for the boot, or alerted. The red run reads the dial
// as the fact's own failure.
func TestALiveFactOnARefusedDialStopsTheDaemon(t *testing.T) {
	t.Parallel()
	w, logged := connectionRuntime(t, refusedDialPool(t), refusingHandler{}, 5*time.Second)
	c := terminalClaims(t, "legion", 1)[0]
	w.terminal(c, supervise.StateReady)
	select {
	case err := <-w.failed:
		var connect *pgconn.ConnectError
		if !errors.As(err, &connect) {
			t.Errorf("the daemon stopped with %v, want the refused dial's *pgconn.ConnectError", err)
		}
	default:
		t.Errorf("the daemon did not stop on a fact the store refused to connect for")
	}
	if w.leftFacts.holds(c.Token) {
		t.Errorf("the claim is held back for the boot behind a fact the store could not reach")
	}
	if got, refused := len(jsonLines(t, logged, unappliedLine)), len(jsonLines(t, logged, storeRefusedText)); got != 0 || refused != 1 {
		t.Errorf("the unapplied lines number %d and the store-refused lines %d, want 0 and 1", got, refused)
	}
}

// A boot's replay of a ready whose apply meets a real refused dial ends the boot, as a store
// failure does, and does not skip the fact as its own. The red run skips it and the boot goes on.
func TestABootReplayEndsTheBootOnARefusedDial(t *testing.T) {
	t.Parallel()
	w, logged := connectionRuntime(t, isolatedOutboxPool(t), refusedDialHandler{}, time.Minute)
	claims := terminalClaims(t, "legion", 1)
	err := w.replayTerminal(t.Context(), claims, bootTimeout)
	var connect *pgconn.ConnectError
	if !errors.As(err, &connect) {
		t.Errorf("the replay = %v, want the boot to end with the refused dial's *pgconn.ConnectError", err)
	}
	if w.leftFacts.holds(claims[0].Token) {
		t.Errorf("the claim is held back for the boot behind a fact the store could not reach")
	}
	if got := len(jsonLines(t, logged, unappliedLine)); got != 0 {
		t.Errorf("the unapplied lines number %d, want none: a refused dial is the store's failure", got)
	}
}

// A connection lost after the statement was sent, as pgx answers it with no SQLSTATE and no
// SafeToRetry mark (its read path: the raw *net.OpError, io.ErrUnexpectedEOF, or
// pgconn.ErrConnClosed), is the store's failure. The controls: a 57P01 the store sends for a lost
// backend is the store's, and a refusal of the workflow's own is not.
func TestAConnectionLostAfterTheStatementWasSentIsTheStoresFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"connection reset", fmt.Errorf("apply ready: failed to receive message: %w", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}), true},
		{"unexpected EOF", fmt.Errorf("apply ready: failed to receive message: %w", io.ErrUnexpectedEOF), true},
		{"connection closed", fmt.Errorf("apply ready: %w", pgconn.ErrConnClosed), true},
		{"control: 57P01", fmt.Errorf("apply ready: %w", &pgconn.PgError{Severity: "FATAL", Code: "57P01"}), true},
		{"control: the workflow's own refusal", errors.New("apply ready: its plan holds no such task"), false},
	} {
		if got := storeFailure(tc.err); got != tc.want {
			t.Errorf("%s: storeFailure = %t, want %t", tc.name, got, tc.want)
		}
	}
}

// A live ready the store keeps refusing for a cause it may clear (57P01) is tried again until the
// daemon stops, and each failed attempt is logged with the claim, the fact's event id, the attempt
// and the error: at WARN for the first three, at ERROR after them. Its life of 9 seconds holds four
// attempts (fault.Backoff waits 1, 2 and 4 seconds between them). Then the daemon stops (w.failed).
// The red run logs no attempt: the claim's machine waits in silence.
func TestALiveFactTheStoreKeepsRefusingLogsEachAttempt(t *testing.T) {
	t.Parallel()
	refusal := &pgconn.PgError{Severity: "FATAL", Code: "57P01", Message: "terminating connection due to administrator command"}
	w, logged := connectionRuntime(t, isolatedOutboxPool(t), refusingHandler{refusal: refusal}, 9*time.Second)
	c := terminalClaims(t, "legion", 1)[0]
	w.terminal(c, supervise.StateReady)
	attempts := jsonLines(t, logged, attemptLine)
	if len(attempts) < 4 {
		t.Fatalf("the attempt lines number %d, want at least 4:\n%s", len(attempts), logged.String())
	}
	for i, line := range attempts {
		want := "WARN"
		if i >= 3 {
			want = "ERROR"
		}
		if line["level"] != want || line["claim"] != string(c.Token) || line["event"] != terminalEventID(c, supervise.StateReady) ||
			line["attempt"] != float64(i+1) || logText(line["error"]) == "" {
			t.Errorf("the attempt line %d = %+v, want %s naming claim %s, the ready's event id, attempt %d and the error", i, line, want, c.Token, i+1)
		}
	}
	select {
	case <-w.failed:
	default:
		t.Errorf("the daemon did not stop once its life ended with the fact still refused")
	}
}
