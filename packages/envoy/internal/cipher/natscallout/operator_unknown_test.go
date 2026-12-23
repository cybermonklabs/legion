//go:build unix

package natscallout

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// outcomes counts connections the storm made, refused and admitted, from a moment the test marks.
type outcomes struct {
	admitted, refused atomic.Int64
}

// Postgres stopped refuses every client but the operator, and only while it is down. During a
// storm of listener and session connections, the hold's Postgres goes away: every client that
// connects while it is down is refused hold_unknown, the operator is admitted with released's
// grant, its user expiring at most 10 minutes after the decision, and once the hold's own pool
// reaches Postgres again every client is admitted.
//
// Run by hand, the control is a view that answers the last phase on an error: a listener is
// admitted during the outage, and the test fails naming it.
func TestAPostgresOutageRefusesOnlyWhileItLasts(t *testing.T) {
	t.Parallel()
	pool, direct, proxy, schema := proxiedHoldPool(t)
	table := holdTable{pool: direct, signer: newHoldSigner(t)}
	a := newSession(t, "ses_a", time.Hour)
	var phase atomic.Int32 // 0 before the outage, 1 during it, 2 after it, 3 while no phase is counted
	// stamped is err as a per-phase record keeps it: its time, then its text.
	stamped := func(err error) string { return time.Now().UTC().Format(time.RFC3339Nano) + " " + err.Error() }
	// lastFailedRead is, for each of phases 0 to 2, the last error the view's read returned there,
	// with its time: the cause of a hold_unknown refusal, which the refusal never carries. A read
	// that starts in one phase and ends in another is kept for neither.
	var lastFailedRead [3]atomic.Value
	read := func(ctx context.Context) (natshold.Reading, bool, error) {
		started := phase.Load()
		reading, found, err := natshold.Read(ctx, pool, schema)
		if ended := phase.Load(); err != nil && ended == started && ended <= 2 {
			lastFailedRead[ended].Store(stamped(err))
		}
		return reading, found, err
	}
	r := newOperatorRigSigned(t, read, table.signer, a)
	table.write(t, 1, natsgrant.OperatorPhaseReleased, "hold-1")
	testwait.Eventually(t, "the hold's pool reaching Postgres before the storm", func() bool {
		return holdPoolAnswers(pool, schema)
	})

	var before, during, after outcomes
	// lastRefused is, for each phase, the last error a worker counted refused there, with its time.
	var lastRefused [3]atomic.Value
	refusal := func(phase int) string {
		last, _ := lastRefused[phase].Load().(string)
		failed, _ := lastFailedRead[phase].Load().(string)
		return fmt.Sprintf("the last refusal: %q; the last failed read: %q; the replica counted: %s", last, failed, decisionCounts(t, r.registry))
	}
	stop := make(chan struct{})
	var storm sync.WaitGroup
	for worker := range 4 {
		storm.Add(1)
		go func() {
			defer storm.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				started := phase.Load()
				var err error
				if worker%2 == 0 {
					err = r.listen()
				} else {
					var nc *nats.Conn
					nc, err = connectSessionOnce(r.cluster.URL(), a)
					if err == nil {
						nc.Close()
					}
				}
				ended := phase.Load()
				if started != ended {
					continue
				}
				var counted *outcomes
				switch ended {
				case 0:
					counted = &before
				case 1:
					counted = &during
				case 2:
					counted = &after
				default:
					continue
				}
				if err == nil {
					counted.admitted.Add(1)
				} else {
					counted.refused.Add(1)
					lastRefused[ended].Store(stamped(err))
				}
			}
		}()
	}
	defer func() { close(stop); storm.Wait() }()

	// The storm runs on a real NATS cluster and a real Postgres, so the test waits on the fact, not
	// on a clock: both kinds of client admitted before the outage, up to Eventually's minute, a
	// ceiling a loaded machine does not reach.
	testwait.Eventually(t, "connections admitted before the outage", func() bool {
		return before.admitted.Load() >= 4
	})
	require.Zero(t, before.refused.Load(), "a client was refused before the outage (%d admitted); %s", before.admitted.Load(), refusal(0))
	proxy.Cut()
	// The outage is marked by Postgres's own answer through the relay, not by the view's gauge: a
	// view that hid the outage would hide it from the gauge too.
	testwait.Eventually(t, "Postgres unreachable through the cut relay", func() bool {
		return postgresAnswers(proxy.URL()) != nil
	})
	phase.Store(1)
	seen := r.decisions.count(operatorName)
	operator := r.connectOperator(t, hourLong(operatorAccount))
	requireOperatorDecision(t, r.decisions.after(t, operatorName, seen), natsgrant.OperatorPhaseReleased)
	operator.Close()
	testwait.Eventually(t, "connections during the outage", func() bool {
		return during.refused.Load()+during.admitted.Load() >= 8
	})
	phase.Store(3)
	require.Zero(t, during.admitted.Load(), "a listener or a session was admitted while the hold's Postgres was down (%d refused); the replica counted: %s", during.refused.Load(), decisionCounts(t, r.registry))
	// The replica counts a refusal after it sends it (callout.go), so the count is waited for.
	testwait.Until(t, "a refusal counted hold_unknown", func() (int, bool) {
		refused := refusedFor(t, r.registry, labelHoldUnknown)
		return refused, refused > 0
	})
	require.Equal(t, "1", holdUnknownGauge(t, r.registry), "broker_nats_callout_hold_unknown during the outage")

	proxy.Restore()
	// The outage's end is marked by the hold's own pool, which the outage emptied, not by a
	// connection of the test's own: the replica reads through that pool alone.
	testwait.Eventually(t, "the hold's pool reaching Postgres through the restored relay", func() bool {
		return holdPoolAnswers(pool, schema)
	})
	phase.Store(2)
	testwait.Eventually(t, "connections admitted after the outage", func() bool {
		return after.admitted.Load() >= 8
	})
	phase.Store(3)
	require.Zero(t, after.refused.Load(), "a client was refused after the hold's Postgres answered again (%d admitted); %s", after.admitted.Load(), refusal(2))
	require.Equal(t, "0", holdUnknownGauge(t, r.registry), "broker_nats_callout_hold_unknown after the outage")
}

// postgresAnswers connects to dsn on a connection of its own and pings it, within a second.
func postgresAnswers(dsn string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	return conn.Ping(ctx)
}

// holdPoolAnswers reports whether pool, the hold's own, reaches Postgres, within a second: it
// acquires every connection the pool may hold, keeping each while it takes the next so the pool
// must open each one, pings each, releases them all, and then reads schema's hold row with
// natshold.Read, the view's own read, which must find the row. The view's pool opens a connection
// only when a read needs one, inside that read's natshold.ReadDeadline, so a connection of the
// caller's own that reaches Postgres does not show that the pool does. Every connection it
// acquired is released before it answers, so a false holds back no connection from the pool's
// other readers.
func holdPoolAnswers(pool *pgxpool.Pool, schema string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	size := pool.Config().MaxConns
	conns := make([]*pgxpool.Conn, 0, size)
	release := func() {
		for _, conn := range conns {
			conn.Release()
		}
		conns = nil
	}
	defer release()
	for range size {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			return false
		}
		conns = append(conns, conn)
	}
	for _, conn := range conns {
		if conn.Ping(ctx) != nil {
			return false
		}
	}
	release()
	_, found, err := natshold.Read(ctx, pool, schema)
	return err == nil && found
}

// connectSessionOnce connects to url as s with no reconnect, outside a test's goroutine.
func connectSessionOnce(url string, s *session) (*nats.Conn, error) {
	sign := func(nonce []byte) ([]byte, error) {
		proof, err := cipherclient.ConnectionProof(s.key, s.token, string(nonce))
		return []byte(proof), err
	}
	return nats.Connect(url, nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(s.token),
		nats.Timeout(5*time.Second), nats.NoReconnect())
}

// The operator sets held; the test's admin deletes the row: a listener is then refused
// hold_unknown, and the operator is admitted with released's grant. The operator restores the row
// as held, at a gen above every logged one: the row is known again, and the operator is answered
// with held's grant. The operator writes released, after which the listener is admitted. The
// operator's writes are the signed rows the broker's routes store, written here by SQL.
//
// Run by hand, the control reads a missing row as released: the listener is admitted after the
// delete, and the test fails naming it.
func TestAMissingHoldRowFailsClosed(t *testing.T) {
	t.Parallel()
	pool, schema := holdPool(t)
	table := holdTable{pool: pool, signer: newHoldSigner(t)}
	read := func(ctx context.Context) (natshold.Reading, bool, error) { return natshold.Read(ctx, pool, schema) }
	r := newOperatorRigSigned(t, read, table.signer)
	table.write(t, 1, natsgrant.OperatorPhaseReleased, "hold-1")
	table.write(t, 2, natsgrant.OperatorPhasePrepare, "hold-1")
	table.write(t, 3, natsgrant.OperatorPhaseHeld, "hold-1")
	listen := r.listen
	require.NoError(t, listen(), "a listener was refused under held, which refuses no other client in this task; the replica counted: %s", decisionCounts(t, r.registry))

	table.admin(t, `delete from nats_hold`)
	require.ErrorIs(t, listen(), nats.ErrAuthorization, "the listener %s was admitted after the row was deleted", listenerAccount)
	// The replica sends its answer before it counts it (callout.go), so the count can come after
	// the refused connect has returned.
	refused := testwait.Until(t, "the listener's refusal counted hold_unknown", func() (int, bool) {
		count := refusedFor(t, r.registry, labelHoldUnknown)
		return count, count >= 1
	})
	require.Equal(t, 1, refused, "the replica counted: %s", decisionCounts(t, r.registry))
	seen := r.decisions.count(operatorName)
	operator := r.connectOperator(t, hourLong(operatorAccount))
	requireOperatorDecision(t, r.decisions.after(t, operatorName, seen), natsgrant.OperatorPhaseReleased)

	table.write(t, 4, natsgrant.OperatorPhaseHeld, "hold-1")
	seen = r.decisions.count(operatorName)
	operator.reconnect(t)
	requireOperatorDecision(t, r.decisions.after(t, operatorName, seen), natsgrant.OperatorPhaseHeld)

	table.write(t, 5, natsgrant.OperatorPhaseReleased, "hold-1")
	require.NoError(t, listen(), "the listener was refused after the operator wrote released; the replica counted: %s", decisionCounts(t, r.registry))
	require.Equal(t, 1, refusedFor(t, r.registry, labelHoldUnknown), "the replica counted: %s", decisionCounts(t, r.registry))
}
