package api

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const shortCardHoldRenewal = `update duty_holds set expires_at = now() + make_interval(`

func TestShortCardHoldLossStopsTheModelAndLeavesTheNextHoldersRow(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	renewed := make(chan pgx.TraceQueryEndData, 1)
	gate := &shortCardHoldRenewalTrace{StatementGate: storetest.NewStatementGate(), renewed: renewed}
	renewing := make(chan struct{})
	continueRenewal := make(chan struct{})
	letRenew := sync.OnceFunc(func() { close(continueRenewal) })
	defer letRenew()
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		if !strings.HasPrefix(data.SQL, shortCardHoldRenewal) || len(data.Args) == 0 {
			return false
		}
		name, named := data.Args[0].(string)
		return named && strings.HasPrefix(name, "short-card:")
	}, func(ctx context.Context, _ *pgx.Conn) {
		close(renewing)
		select {
		case <-continueRenewal:
		case <-ctx.Done():
		}
	})
	model := heldReplicaCard{started: make(chan context.Context, 1), drain: make(chan struct{})}
	drain := sync.OnceFunc(func() { close(model.drain) })
	defer drain()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{store: base, tracer: gate, answerer: model})
	rig := goingRoutesRig{handler: handler, database: database, server: directServer(deps)}
	run := startWindowCard(t, handler, "alice", "Will the answer stop when its hold is lost?")
	call := testwait.Receive(t, "the short-card model call", model.started)
	var original uuid.UUID
	var name string
	if err := base.Pool.QueryRow(t.Context(), `select name, holder from duty_holds where holder = $1::uuid`, run.ID).Scan(&name, &original); err != nil {
		t.Fatalf("read the short-card holder: %v", err)
	}
	if original.String() != run.ID {
		t.Fatalf("short-card holder = %s, want request %s", original, run.ID)
	}
	select {
	case <-call.Done():
		t.Fatalf("the model stopped before the hold was taken over: %v", context.Cause(call))
	default:
	}
	testwait.Receive(t, "the short-card renewal before it reaches Postgres", renewing)
	other, tokenWrite := uuid.New(), uuid.New()
	const token = "the next holder's token"
	tag, err := base.Pool.Exec(t.Context(), `update duty_holds
		set holder = $2, token = $3, token_write = $4, expires_at = now() + interval '1 day'
		where name = $1 and holder = $5`, name, other, token, tokenWrite, original)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("take over the short-card row: affected %d rows, error %v", tag.RowsAffected(), err)
	}
	letRenew()
	result := testwait.Receive(t, "the short-card renewal to find its row belongs to another holder", renewed)
	if result.Err != nil || result.CommandTag.RowsAffected() != 0 {
		t.Fatalf("the taken-over hold's renewal affected %d rows, error %v; want zero rows and no error",
			result.CommandTag.RowsAffected(), result.Err)
	}
	testwait.Receive(t, "the model to stop after its renewal loses ownership", call.Done())
	if cause := context.Cause(call); cause == nil || cause.Error() != contracts.GoingErrorServerBusy {
		t.Fatalf("the model stopped with %v, want %s", cause, contracts.GoingErrorServerBusy)
	}
	drain()
	testwait.Returns(t, "the lost holder to join its renewal and release", served.detached.Wait)
	requireWindowFrame(t, rig, run.ID, contracts.GoingErrorServerBusy)
	var heldBy, writtenBy uuid.UUID
	var keptToken string
	var live bool
	if err := base.Pool.QueryRow(t.Context(), `select holder, token, token_write, expires_at > now()
		from duty_holds where name = $1`, name).Scan(&heldBy, &keptToken, &writtenBy, &live); err != nil {
		t.Fatalf("read the next holder's row after the old holder released: %v", err)
	}
	if heldBy != other || keptToken != token || writtenBy != tokenWrite || !live {
		t.Fatalf("row after the lost holder released = holder %s, token %q, write %s, live %t; want %s, %q, %s, true",
			heldBy, keptToken, writtenBy, live, other, token, tokenWrite)
	}
}

type shortCardHoldRenewalKey struct{}

type shortCardHoldRenewalTrace struct {
	*storetest.StatementGate
	renewed chan<- pgx.TraceQueryEndData
	once    sync.Once
}

func (r *shortCardHoldRenewalTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = r.StatementGate.TraceQueryStart(ctx, conn, data)
	if strings.HasPrefix(data.SQL, shortCardHoldRenewal) && len(data.Args) > 0 {
		if name, ok := data.Args[0].(string); ok && strings.HasPrefix(name, "short-card:") {
			return context.WithValue(ctx, shortCardHoldRenewalKey{}, true)
		}
	}
	return ctx
}

func (r *shortCardHoldRenewalTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	r.StatementGate.TraceQueryEnd(ctx, conn, data)
	if ctx.Value(shortCardHoldRenewalKey{}) != nil {
		r.once.Do(func() { r.renewed <- data })
	}
}
