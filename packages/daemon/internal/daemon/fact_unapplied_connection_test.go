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

	"github.com/cybermonklabs/legion/packages/daemon/internal/alertline"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
)

const refusedDialDSN = "postgres://legion@127.0.0.1:1/legion?sslmode=disable&connect_timeout=2"

const (
	attemptLine      = "legion daemon's attempt to apply a claim's fact failed"
	storeRefusedText = "legion daemon could not apply a claim's fact: the store refused it, and the daemon stops"
)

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

type refusingHandler struct{ refusal error }

func (h refusingHandler) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if _, ok := fact.(intake.ClaimReady); ok {
		return intake.Result{}, h.refusal
	}
	return intake.Result{}, nil
}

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
