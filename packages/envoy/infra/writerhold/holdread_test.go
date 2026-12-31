package writerhold

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/holdrecord/holdrecordtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// holdStack is the writer hold's whole stack (startHoldStack) with the stack's own replica of the
// auth service closed, so every decision is made by the replicas the row starts itself.
func holdStack(t *testing.T) *testStack {
	t.Helper()
	s := startHoldStack(t, holdtest.Options{})
	s.Auth.Close()
	return s
}

// holdClient is a connection to the stack's hub with every asynchronous error the server sent it,
// a permissions violation among them.
type holdClient struct {
	*nats.Conn
	errs chan error
}

// connectToHold connects to the hub's first member with opts and no reconnect, and answers the
// server's refusal. One member, because nats.go tries every server it is given before it answers
// a refused connect, and each try is one decision of the auth service: a row counts decisions.
func connectToHold(s *testStack, opts ...nats.Option) (*holdClient, error) {
	c := &holdClient{errs: make(chan error, 64)}
	all := append([]nats.Option{nats.NoReconnect(), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		select {
		case c.errs <- err:
		default:
		}
	})}, opts...)
	nc, err := s.Connect(s.Cluster.URLs()[0], all...)
	c.Conn = nc
	return c, err
}

// connectListener connects as the listener entry of the stack's first machine.
func connectListener(s *testStack, opts ...nats.Option) (*holdClient, error) {
	return connectToHold(s, append([]nats.Option{s.ListenerCredential(holdtest.ListenerMachines[0])}, opts...)...)
}

// connectOperator connects as the operator, with its inbox prefix.
func connectOperator(s *testStack, opts ...nats.Option) (*holdClient, error) {
	return connectToHold(s, append(s.OperatorCredential(), opts...)...)
}

// requireRefusedAt requires err to be the hub's refusal of a connect.
func requireRefusedAt(t *testing.T, err error, what string) {
	t.Helper()
	require.ErrorIs(t, err, nats.ErrAuthorization, "%s was not refused", what)
}

// awaitDecisions waits until r has counted at least want refusals of a service for reason: the auth
// service answers the hub before it counts, so the refused client can be first.
func awaitDecisions(t *testing.T, r *holdtest.Replica, reason string, want int64) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the replica to count %d refusals for %s", want, reason), func() bool {
		return r.Decisions("service", "refused", reason) >= want
	})
}

// requireDecisions awaits want refusals of a service for reason on r, and fails on one more.
func requireDecisions(t *testing.T, r *holdtest.Replica, reason string, want int64, what ...any) {
	t.Helper()
	awaitDecisions(t, r, reason, want)
	require.Equal(t, want, r.Decisions("service", "refused", reason), what...)
}

// grantedOn reports whether c's grant lets it send a request to subject: the server answers it,
// or refuses the publish with a permissions violation naming subject.
func grantedOn(t *testing.T, c *holdClient, subject string) bool {
	t.Helper()
	sub, err := c.SubscribeSync(c.NewInbox())
	require.NoError(t, err)
	defer func() { _ = sub.Unsubscribe() }()
	require.NoError(t, c.PublishRequest(subject, sub.Subject, nil))
	require.NoError(t, c.Flush())
	var granted bool
	testwait.Eventually(t, "an answer to, or the refusal of, "+subject, func() bool {
		select {
		case err := <-c.errs:
			if errors.Is(err, nats.ErrPermissionViolation) && strings.Contains(err.Error(), subject) {
				granted = false
				return true
			}
		default:
		}
		if _, err := sub.NextMsg(10 * time.Millisecond); err == nil {
			granted = true
			return true
		}
		return false
	})
	return granted
}

// operatorPhase is the phase whose grant the operator's connection c holds, read from what the
// hub lets it send: STREAM.NAMES is held's alone, and the STREAM.INFO of KV_legion_agents is
// prepare's and held's.
func operatorPhase(t *testing.T, c *holdClient) natsgrant.OperatorPhase {
	t.Helper()
	switch {
	case grantedOn(t, c, natsserver.JSApiStreams):
		return natsgrant.OperatorPhaseHeld
	case grantedOn(t, c, fmt.Sprintf(natsserver.JSApiStreamInfoT, kvStreamPrefix+bus.LegionAgentBucket)):
		return natsgrant.OperatorPhasePrepare
	}
	return natsgrant.OperatorPhaseReleased
}

// lastReading is the last reading of the row r decided on.
func lastReading(t *testing.T, r *holdtest.Replica) holdtest.Reading {
	t.Helper()
	readings := r.Readings()
	require.NotEmpty(t, readings, "the replica read no row")
	return readings[len(readings)-1]
}

// keepFor is a view the auth service does not take: a read that fails answers the
// last reading that succeeded, while that reading is younger than window. Its control rows show
// what that view admits.
func keepFor(window time.Duration) func(holdtest.HoldRead) holdtest.HoldRead {
	return func(read holdtest.HoldRead) holdtest.HoldRead {
		var mu sync.Mutex
		var last natshold.Reading
		var at time.Time
		return func(ctx context.Context) (natshold.Reading, bool, error) {
			reading, found, err := read(ctx)
			mu.Lock()
			defer mu.Unlock()
			if err == nil && found {
				last, at = reading, time.Now()
				return reading, found, nil
			}
			if !at.IsZero() && time.Since(at) < window {
				return last, true, nil
			}
			return reading, found, err
		}
	}
}

// failOpen is a view that maps every reading the auth service reads as unknown to released: a
// failed read, no row, a row no key of keys verifies, and a row below the highest gen it has
// answered each answer a fresh released one gen above every answer before, signed with key so the
// replica's own checks pass it, its floor among them (signedrecord.Floor keeps each gen's
// row digest, so a different row at a gen already read is a fork). Its control rows show what the
// unknown answer stops.
func failOpen(keys []ed25519.PublicKey, key ed25519.PrivateKey) func(holdtest.HoldRead) holdtest.HoldRead {
	return func(read holdtest.HoldRead) holdtest.HoldRead {
		var mu sync.Mutex
		var last uint64
		var made bool // the last answer was one failOpen made
		return func(ctx context.Context) (natshold.Reading, bool, error) {
			reading, found, err := read(ctx)
			mu.Lock()
			defer mu.Unlock()
			if err == nil && found && (reading.Gen > last || reading.Gen == last && !made) &&
				signedrecord.Verify(keys, reading.Sig, signedrecord.HoldRow(reading.Gen, reading.Phase, reading.HoldID, reading.SignedAt)) == nil {
				last, made = reading.Gen, false
				return reading, true, nil
			}
			last, made = last+1, true
			at := time.Now().UTC().Truncate(time.Microsecond)
			sig, signErr := signedrecord.Sign(key, signedrecord.HoldRow(last, string(natsgrant.OperatorPhaseReleased), "", at))
			if signErr != nil {
				return natshold.Reading{}, false, signErr
			}
			return natshold.Reading{Gen: last, Phase: string(natsgrant.OperatorPhaseReleased), SignedAt: at, Sig: sig}, true, nil
		}
	}
}

// moveRow moves the hold row from its current gen to phase under holdID, as the operator does.
func moveRow(t *testing.T, s *testStack, phase natsgrant.OperatorPhase, holdID string) {
	t.Helper()
	row, err := s.Records.Row(t.Context())
	require.NoError(t, err)
	_, err = s.Records.MoveRow(t.Context(), row.Gen, phase, holdID, "the row's schedule")
	require.NoError(t, err, "move the row from %s at gen %d to %s %s", row.Phase, row.Gen, phase, holdID)
}

// redTeamSchedule runs the red team's schedule on s under hold holdID, with replica A reading the
// row through wrap (nil for the auth service's own view), and reports whether a writer that
// connects through A after the census was admitted. A reads prepare; the operator writes held;
// A's reads then time out, its path to Postgres stalled; B reads held, and the operator, decided
// by B, runs the writer census under the held grant; B closes, so the writer is decided by A
// alone. The row is released at the end.
func redTeamSchedule(t *testing.T, s *testStack, holdID string, wrap func(holdtest.HoldRead) holdtest.HoldRead) (bool, *holdtest.Replica) {
	t.Helper()
	ctx := t.Context()
	a := s.StartReplica(t, holdtest.ReplicaConfig{Wrap: wrap})
	defer a.Close()
	moveRow(t, s, natsgrant.OperatorPhasePrepare, holdID)
	listener, err := connectListener(s)
	require.NoError(t, err, "a listener under prepare, decided by A")
	listener.Close()
	require.Equal(t, string(natsgrant.OperatorPhasePrepare), lastReading(t, a).Phase, "A's reading under prepare")
	readPrepare := time.Now()

	b := s.StartReplica(t, holdtest.ReplicaConfig{})
	moveRow(t, s, natsgrant.OperatorPhaseHeld, holdID)
	a.Postgres.Freeze()
	var census *holdClient
	testwait.Eventually(t, "an operator connection decided by B under held", func() bool {
		op, err := connectOperator(s)
		if errors.Is(err, nats.ErrAuthorization) {
			return false
		}
		require.NoError(t, err, "the operator's connect")
		if operatorPhase(t, op) == natsgrant.OperatorPhaseHeld {
			census = op
			return true
		}
		op.Close()
		return false
	})
	require.Equal(t, string(natsgrant.OperatorPhaseHeld), lastReading(t, b).Phase, "B's reading under held")
	_, err = TakeCensus(ctx, census.Conn, nil, nil)
	require.NoError(t, err, "the writer census under the held grant")
	b.Close()

	writer, err := connectListener(s)
	admitted := err == nil
	if admitted {
		writer.Close()
	} else {
		requireRefusedAt(t, err, "the writer")
	}
	t.Logf("schedule under %s: A read prepare %s before the writer connected; the writer admitted: %v; A's readings %v",
		holdID, time.Since(readPrepare).Round(time.Millisecond), admitted, a.Readings())
	a.Postgres.Restore()
	moveRow(t, s, natsgrant.OperatorPhaseReleased, holdID)
	return admitted, a
}

// TestHoldReadTheRedTeamsSchedule shows the hold-read contract on the red team's schedule, on two
// replicas A and B of the auth service over one test Postgres: A reads prepare,
// the operator writes held, A's reads then time out, and B reads held; after the census, a writer
// that connects through A is refused, because A answers unknown (hold_unknown). Control, run
// first: a view that keeps A's cached prepare for 60 s (keepFor) admits the writer after the
// census. The row fails if the auth service's view keeps any reading across a failed read.
func TestHoldReadTheRedTeamsSchedule(t *testing.T) {
	s := holdStack(t)

	admitted, _ := redTeamSchedule(t, s, "h-red-team-control", keepFor(60*time.Second))
	require.True(t, admitted, "control: a view that keeps A's prepare for 60 s across failed reads did not admit the writer after the census")
	t.Logf("control: a view that keeps A's prepare for 60 s across failed reads admitted the writer through A after the census, under a held row")

	admitted, a := redTeamSchedule(t, s, "h-red-team", nil)
	require.False(t, admitted, "A admitted the writer after the census while its reads timed out")
	awaitDecisions(t, a, "hold_unknown", 1)
	require.Error(t, lastReading(t, a).Err, "A's last reading, the writer's")
	t.Logf("A refused the writer hold_unknown: %d hold_unknown refusals, its last reading's error: %v",
		a.Decisions("service", "refused", "hold_unknown"), lastReading(t, a).Err)
}

// TestHoldReadAFailureAfterHeldIsUnknown shows that the auth service caches nothing: a read
// that fails right after a read of held answers unknown at once, which still refuses a listener,
// sets broker_nats_callout_hold_unknown and refuses the operator, which would otherwise keep
// released's grant while the row holds held; the next read that succeeds answers held again. Control, run first: a view that keeps its last reading
// answers held after the failed read, so the listener is refused held, the gauge stays 0 and the
// operator is given held's grant from a reading Postgres never gave. The row fails if the view
// answers a failed read with any earlier reading.
func TestHoldReadAFailureAfterHeldIsUnknown(t *testing.T) {
	s := holdStack(t)
	moveRow(t, s, natsgrant.OperatorPhasePrepare, "h-a21")
	moveRow(t, s, natsgrant.OperatorPhaseHeld, "h-a21")

	failAfterHeld := func(r *holdtest.Replica) (listenerReason string, operator natsgrant.OperatorPhase, operatorErr error) {
		t.Helper()
		_, err := connectListener(s)
		requireRefusedAt(t, err, "a listener under held")
		requireDecisions(t, r, "held", int64(1), "the replica's refusal under held")
		require.Equal(t, string(natsgrant.OperatorPhaseHeld), lastReading(t, r).Phase)
		require.Equal(t, "0", r.HoldUnknown())
		before := len(r.Readings())
		r.Postgres.Cut()
		_, err = connectListener(s)
		requireRefusedAt(t, err, "a listener after the failed read")
		readings := r.Readings()[before:]
		require.Len(t, readings, 1, "the decision read the row once")
		switch {
		case r.Decisions("service", "refused", "hold_unknown") == 1:
			listenerReason = "hold_unknown"
		case r.Decisions("service", "refused", "held") == 2:
			listenerReason = "held"
		}
		op, operatorErr := connectOperator(s)
		if operatorErr == nil {
			operator = operatorPhase(t, op)
			op.Close()
		}
		t.Logf("after a read of held, the read failed (%v): the listener was refused %s, broker_nats_callout_hold_unknown %s, the operator given %q's grant (error %v)",
			readings[0].Err, listenerReason, r.HoldUnknown(), operator, operatorErr)
		r.Postgres.Restore()
		return listenerReason, operator, operatorErr
	}

	cached := s.StartReplica(t, holdtest.ReplicaConfig{Wrap: keepFor(60 * time.Second)})
	reason, operator, err := failAfterHeld(cached)
	require.NoError(t, err, "control: the cached view refused the operator")
	require.Equal(t, "held", reason, "control: the cached view")
	require.Equal(t, natsgrant.OperatorPhaseHeld, operator, "control: the cached view")
	require.Equal(t, "0", cached.HoldUnknown(), "control: the cached view")
	cached.Close()

	r := s.StartReplica(t, holdtest.ReplicaConfig{})
	reason, _, err = failAfterHeld(r)
	require.Equal(t, "hold_unknown", reason, "a failed read right after held")
	requireRefusedAt(t, err, "the operator after the failed read")
	_, err = connectListener(s)
	requireRefusedAt(t, err, "a listener once Postgres answers again")
	require.Equal(t, string(natsgrant.OperatorPhaseHeld), lastReading(t, r).Phase, "the next read, once Postgres answers")
	require.Equal(t, "0", r.HoldUnknown())
}

func operatorTokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "operator-token")
	require.NoError(t, os.WriteFile(path, []byte(holdrecordtest.OperatorToken), 0o600))
	return path
}

func TestHoldReadAFailureAtTheOperatorsReconnect(t *testing.T) {
	s := holdStack(t)
	moveRow(t, s, natsgrant.OperatorPhasePrepare, "h-reconnect")
	moveRow(t, s, natsgrant.OperatorPhaseHeld, "h-reconnect")
	r := s.StartReplica(t, holdtest.ReplicaConfig{})

	nc, err := ConnectOperator(s.Cluster.URLs(), operatorTokenFile(t), "hold under test")
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	op := &holdClient{Conn: nc, errs: make(chan error, 64)}
	nc.SetErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		select {
		case op.errs <- err:
		default:
		}
	})
	require.Equal(t, natsgrant.OperatorPhaseHeld, operatorPhase(t, op), "the operator's grant before the failed read")

	reconnected := func() bool { return nc.Stats().Reconnects > 0 && nc.IsConnected() }
	thriceByOneServer := int64(2*len(s.Cluster.URLs()) + 1)
	r.Postgres.Cut()
	require.NoError(t, nc.ForceReconnect())
	testwait.Eventually(t, "the operator refused on failed reads, or admitted", func() bool {
		return r.Decisions("service", "refused", "hold_unknown") >= thriceByOneServer || reconnected()
	})
	r.Postgres.Restore()
	testwait.Eventually(t, "the operator to reconnect", reconnected)
	require.Equal(t, natsgrant.OperatorPhaseHeld, operatorPhase(t, op), "the operator's grant after a failed read at its reconnect")
}

// The operator's connection is lost while the restart's wait reads a stream, and a replica that reads
// no row decides its login again: the grant it gives refuses that read, and the wait ends there.
func TestHoldReadTheRestartsWaitEndsWhenAnUnawareReplicaDecidesTheReconnect(t *testing.T) {
	s := holdStack(t)
	moveRow(t, s, natsgrant.OperatorPhasePrepare, "h-unaware")
	moveRow(t, s, natsgrant.OperatorPhaseHeld, "h-unaware")
	aware := s.StartReplica(t, holdtest.ReplicaConfig{})
	nc, err := ConnectOperator(s.Cluster.URLs(), operatorTokenFile(t), "hold under test")
	require.NoError(t, err)
	t.Cleanup(nc.Close)

	agents := kvStreamPrefix + bus.LegionAgentBucket
	_, found, err := streams.StreamInfo(t.Context(), nc, agents)
	require.NoError(t, err, "a read of %s under held's grant", agents)
	require.False(t, found, "%s exists, so the wait would end at its first read", agents)
	before := nc.Stats().InMsgs
	const limit = 30 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		ended <- awaitStreamLed(ctx, nc, "after pod envoy-nats-0's restart", agents, streamRead)
	}()
	testwait.Eventually(t, "the wait's first read answered under held's grant", func() bool { return nc.Stats().InMsgs > before })

	unaware := s.StartReplica(t, holdtest.ReplicaConfig{NoHoldRead: true})
	aware.Close()
	require.NoError(t, nc.ForceReconnect())
	err = <-ended
	requireUnknown(t, err, StepRestart, agents, "after pod envoy-nats-0's restart", "the row stays held")
	require.ErrorIs(t, err, nats.ErrPermissionViolation, "the wait read on to its limit, %s, on a login that may not read %s", limit, agents)
	testwait.Eventually(t, "the unaware replica to count its admission of the operator", func() bool {
		return unaware.Decisions("service", "admitted", "") > 0
	})
}

// TestHoldReadUnknownAdmitsOnlyTheOperator shows that every reading the auth service cannot trust
// is unknown, and that of the clients it signs in unknown admits at most the operator. While the row is held, a read that
// fails refuses the operator hold_unknown as it does a listener, and the operator is given held's
// grant once the read answers: Postgres stopped (the replica's path to it cut), and a read held past
// natshold.ReadDeadline (the table locked by another transaction). A row that only the operator can
// restore admits it with released's reads and refuses a listener: the row deleted by the instance
// admin, a row with a bad sig (a database writer's forged release) and a row below the replica's
// floor (the bootstrap's own signed released replayed). The hub closes the operator admitted over a
// missing row, authentication expired, when its user ends, while a listener admitted earlier stays;
// that such a user ends within 10 minutes is natscallout's TestALoginEndsItsSpanAfterTheHubsRequest.
// Control, run first: a view that maps each of these readings to released admits a
// listener in every case. The row fails if any of the five readings answers anything but unknown.
func TestHoldReadUnknownAdmitsOnlyTheOperator(t *testing.T) {
	ctx := t.Context()
	s := holdStack(t)
	pool := s.Broker.Pool
	type row struct {
		gen                       int64
		phase, holdID, reason, by string
		updatedAt, signedAt       time.Time
		sig                       string
	}
	readRow := func() row {
		t.Helper()
		var r row
		require.NoError(t, pool.QueryRow(ctx, `select gen, phase, hold_id, reason, updated_by, updated_at, signed_at, sig from nats_hold`).
			Scan(&r.gen, &r.phase, &r.holdID, &r.reason, &r.by, &r.updatedAt, &r.signedAt, &r.sig))
		return r
	}
	writeRow := func(r row) {
		t.Helper()
		_, err := pool.Exec(ctx, `insert into nats_hold (id, gen, phase, hold_id, reason, updated_by, updated_at, signed_at, sig)
			values (1, $1, $2, $3, $4, $5, $6, $7, $8)
			on conflict (id) do update set gen = excluded.gen, phase = excluded.phase, hold_id = excluded.hold_id, reason = excluded.reason,
				updated_by = excluded.updated_by, updated_at = excluded.updated_at, signed_at = excluded.signed_at, sig = excluded.sig`,
			r.gen, r.phase, r.holdID, r.reason, r.by, r.updatedAt, r.signedAt, r.sig)
		require.NoError(t, err)
	}
	bootstrap := readRow()
	moveRow(t, s, natsgrant.OperatorPhasePrepare, "h-unknown")
	moveRow(t, s, natsgrant.OperatorPhaseHeld, "h-unknown")
	held := readRow()

	var replica *holdtest.Replica
	var lock func()
	cases := []struct {
		name       string
		readFails  bool
		make, undo func()
	}{
		{"Postgres stopped", true, func() { replica.Postgres.Cut() }, func() { replica.Postgres.Restore() }},
		{"a read held past 500 ms", true, func() {
			tx, err := pool.Begin(ctx)
			require.NoError(t, err)
			_, err = tx.Exec(ctx, `lock table nats_hold in access exclusive mode`)
			require.NoError(t, err)
			lock = func() { require.NoError(t, tx.Rollback(context.Background())) }
		}, func() { lock() }},
		{"the row deleted by the instance admin", false, func() {
			_, err := pool.Exec(ctx, `delete from nats_hold`)
			require.NoError(t, err)
		}, func() { writeRow(held) }},
		{"a row with a bad sig", false, func() {
			_, err := pool.Exec(ctx, `update nats_hold set phase = 'released'`)
			require.NoError(t, err)
		}, func() { writeRow(held) }},
		{"a row below the floor", false, func() { writeRow(bootstrap) }, func() { writeRow(held) }},
	}

	// Control: a view that maps each unknown reading to released admits a listener in every case.
	replica = s.StartReplica(t, holdtest.ReplicaConfig{Wrap: failOpen([]ed25519.PublicKey{s.Broker.VerifyKey}, s.Broker.SigningKey)})
	_, err := connectListener(s)
	requireRefusedAt(t, err, "a listener under held, before the control's cases")
	for _, c := range cases {
		c.make()
		listener, err := connectListener(s)
		require.NoError(t, err, "control: the fail-open view refused a listener with %s", c.name)
		listener.Close()
		t.Logf("control, %s: the view that maps it to released admitted a listener while the row is held", c.name)
		c.undo()
	}
	replica.Close()

	replica = s.StartReplica(t, holdtest.ReplicaConfig{})
	_, err = connectListener(s)
	requireRefusedAt(t, err, "a listener under held")
	requireDecisions(t, replica, "held", int64(1))
	refusals := int64(0)
	for _, c := range cases {
		c.make()
		_, err := connectListener(s)
		requireRefusedAt(t, err, "a listener with "+c.name)
		refusals++
		requireDecisions(t, replica, "hold_unknown", refusals, "%s: the listener's refusal", c.name)
		reading := lastReading(t, replica)
		op, err := connectOperator(s)
		if c.readFails {
			requireRefusedAt(t, err, "the operator with "+c.name)
			refusals++
			requireDecisions(t, replica, "hold_unknown", refusals, "%s: the operator's refusal", c.name)
			require.Equal(t, "1", replica.HoldUnknown(), "%s: broker_nats_callout_hold_unknown after the operator's refusal", c.name)
			c.undo()
			testwait.Eventually(t, "the operator admitted once the row is read again after "+c.name, func() bool {
				op, err = connectOperator(s)
				if errors.Is(err, nats.ErrAuthorization) {
					refusals++
					return false
				}
				require.NoError(t, err, "%s: the operator's connect", c.name)
				return true
			})
			phase := operatorPhase(t, op)
			op.Close()
			require.Equal(t, natsgrant.OperatorPhaseHeld, phase, "%s: the operator's grant once the row is read again", c.name)
			t.Logf("%s: the listener and the operator refused hold_unknown (read error %v), then the operator admitted with held's grant", c.name, reading.Err)
			continue
		}
		require.NoError(t, err, "%s: the operator, who alone can restore the row", c.name)
		phase := operatorPhase(t, op)
		op.Close()
		require.Equal(t, natsgrant.OperatorPhaseReleased, phase, "%s: the operator's grant while the row is unknown", c.name)
		require.Equal(t, "1", replica.HoldUnknown(), "%s: broker_nats_callout_hold_unknown", c.name)
		t.Logf("%s: the listener refused hold_unknown (reading: phase %q, found %v, error %v), the operator admitted with released's grant",
			c.name, reading.Phase, reading.Found, reading.Err)
		c.undo()
	}
	replica.Close()

	// A login's end counts from the hub's own request, so no clock of a replica brings it within a
	// test's time: the operator's token does, which has 5 s left when the operator connects.
	moveRow(t, s, natsgrant.OperatorPhaseReleased, "h-unknown")
	replica = s.StartReplica(t, holdtest.ReplicaConfig{})
	listener, err := connectListener(s)
	require.NoError(t, err, "a listener under released")
	_, err = pool.Exec(ctx, `delete from nats_hold`)
	require.NoError(t, err)
	const left = 5 * time.Second
	s.SetTokenLife(5*time.Second + left)
	closed := make(chan struct{})
	op, err := connectOperator(s, nats.ClosedHandler(func(*nats.Conn) { close(closed) }))
	require.NoError(t, err, "the operator while the row is missing")
	connected := time.Now()
	testwait.Eventually(t, "the hub to close the operator's connection at its user's expiry", func() bool {
		select {
		case <-closed:
			return true
		default:
			return false
		}
	})
	// The server's -ERR 'User Authentication Expired' reaches nats.go's error handler as
	// ErrAuthExpired; the close that follows can leave LastError the socket's EOF.
	var expired error
	for len(op.errs) > 0 && expired == nil {
		if err := <-op.errs; errors.Is(err, nats.ErrAuthExpired) {
			expired = err
		}
	}
	require.ErrorIs(t, expired, nats.ErrAuthExpired, "the operator's connection closed for another reason; its last error %v", op.LastError())
	lived := time.Since(connected)
	require.Less(t, lived, left+30*time.Second, "the operator's connection outlived its user")
	require.True(t, listener.IsConnected(), "control: the listener admitted before the operator was closed too")
	t.Logf("the operator's user, admitted while the row was missing, expired %s after its connect (%v); the listener admitted before it is still connected",
		lived.Round(100*time.Millisecond), expired)
}
