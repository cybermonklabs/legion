//go:build unix

package natscallout

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testpool"
)

const calloutFixtureSchema = "broker_test"

func calloutFixtureURL(t *testing.T) string {
	t.Helper()
	dsn, err := url.Parse(storetest.DatabaseURL(t))
	require.True(t, err == nil, "the test database's URL does not parse")
	query := dsn.Query()
	query.Set("search_path", calloutFixtureSchema)
	dsn.RawQuery = query.Encode()
	return dsn.String()
}

type holdSigner struct {
	key      ed25519.PrivateKey
	HoldKeys []ed25519.PublicKey
}

func newHoldSigner(t testing.TB) holdSigner {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	return holdSigner{key: private, HoldKeys: []ed25519.PublicKey{public}}
}

func (s holdSigner) reading(t testing.TB, gen uint64, phase natsgrant.OperatorPhase, holdID string) natshold.Reading {
	t.Helper()
	signedAt := time.Now().UTC().Truncate(time.Microsecond)
	sig, err := signedrecord.Sign(s.key, signedrecord.HoldRow(gen, string(phase), holdID, signedAt))
	require.NoError(t, err)
	return natshold.Reading{Gen: gen, Phase: string(phase), HoldID: holdID, SignedAt: signedAt, Sig: sig}
}

type holdAnswer struct {
	reading natshold.Reading
	found   bool
	err     error
}

func rowOf(reading natshold.Reading) holdAnswer { return holdAnswer{reading: reading, found: true} }

type holdStub struct {
	mu      sync.Mutex
	answers []holdAnswer
	calls   int
}

func (s *holdStub) set(answers ...holdAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers = answers
}

func (s *holdStub) read(context.Context) (natshold.Reading, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if len(s.answers) == 0 {
		return natshold.Reading{}, false, nil
	}
	answer := s.answers[0]
	if len(s.answers) > 1 {
		s.answers = s.answers[1:]
	}
	return answer.reading, answer.found, answer.err
}

func (s *holdStub) called() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func holdUnknownGauge(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	for _, line := range strings.Split(scrape(t, registry), "\n") {
		if value, ok := strings.CutPrefix(line, "broker_nats_callout_hold_unknown "); ok {
			return value
		}
	}
	return ""
}

func TestTheHoldViewMapsEveryReading(t *testing.T) {
	t.Parallel()
	signer, stranger := newHoldSigner(t), newHoldSigner(t)
	timeout := fmt.Errorf("natshold: read the hold row: %w", context.DeadlineExceeded)
	refused := errors.New("natshold: begin the hold read: dial tcp 127.0.0.1:5432: connect: connection refused")
	unsigned := signer.reading(t, 4, natsgrant.OperatorPhaseHeld, "h-1")
	unsigned.Sig = ""
	type step struct {
		answer holdAnswer
		phase  natsgrant.OperatorPhase
		known  bool
		counts string
	}
	known := func(gen uint64, phase natsgrant.OperatorPhase) step {
		return step{rowOf(signer.reading(t, gen, phase, "h-1")), phase, true, "ok"}
	}
	unknown := func(answer holdAnswer) step {
		switch {
		case answer.err != nil:
			return step{answer: answer, counts: "no_answer"}
		case answer == holdAnswer{}:
			return step{answer: answer, counts: "no_row"}
		}
		return step{answer: answer, counts: "bad_row"}
	}
	for _, row := range []struct {
		name  string
		steps []step
	}{
		{"a row holding released", []step{known(1, natsgrant.OperatorPhaseReleased)}},
		{"a row holding prepare", []step{known(2, natsgrant.OperatorPhasePrepare)}},
		{"a row holding held", []step{known(3, natsgrant.OperatorPhaseHeld)}},
		{"no row", []step{unknown(holdAnswer{})}},
		{"the phase paused, signed", []step{unknown(rowOf(signer.reading(t, 2, "paused", "h-1")))}},
		{"a Postgres error", []step{unknown(holdAnswer{err: refused})}},
		{"a timeout after released", []step{known(1, natsgrant.OperatorPhaseReleased), unknown(holdAnswer{err: timeout})}},
		{"a timeout after prepare", []step{known(2, natsgrant.OperatorPhasePrepare), unknown(holdAnswer{err: timeout})}},
		{"a timeout after held", []step{known(3, natsgrant.OperatorPhaseHeld), unknown(holdAnswer{err: timeout})}},
		{"a row signed by another key", []step{unknown(rowOf(stranger.reading(t, 3, natsgrant.OperatorPhaseReleased, "h-1")))}},
		{"a row with no signature", []step{unknown(rowOf(unsigned))}},
		{"a verified gen below the floor", []step{known(3, natsgrant.OperatorPhaseHeld), unknown(rowOf(signer.reading(t, 2, natsgrant.OperatorPhaseReleased, "h-1")))}},
		{"a known reading after an unknown one", []step{unknown(holdAnswer{err: refused}), known(5, natsgrant.OperatorPhasePrepare)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			registry := metrics.New()
			stub := &holdStub{}
			view := NewHoldView(stub.read, signer.HoldKeys, nil, NewMetrics(registry))
			counted := map[string]int{}
			for index, step := range row.steps {
				stub.set(step.answer)
				phase, known := view.State(t.Context())
				require.Equal(t, step.known, known, "reading %d: known", index+1)
				require.Equal(t, step.phase, phase, "reading %d: phase", index+1)
				gauge := "0"
				if !step.known {
					gauge = "1"
				}
				require.Equal(t, gauge, holdUnknownGauge(t, registry), "reading %d: broker_nats_callout_hold_unknown", index+1)
				counted["stop_record "+step.counts]++
				want := map[string]string{}
				for pair, count := range counted {
					want[pair] = strconv.Itoa(count)
				}
				require.Equal(t, want, countedReads(t, registry), "reading %d: broker_nats_callout_reads_total", index+1)
			}
			require.Equal(t, len(row.steps), stub.called(), "the view did not read the row at every State")
		})
	}
	t.Run("no read: the setting off", func(t *testing.T) {
		registry := metrics.New()
		view := NewHoldView(nil, signer.HoldKeys, nil, NewMetrics(registry))
		require.Nil(t, view, "a view over no read is the setting off, which is no view")
		phase, known := view.State(t.Context())
		require.True(t, known)
		require.Equal(t, natsgrant.OperatorPhaseReleased, phase)
		require.Equal(t, "0", holdUnknownGauge(t, registry))
	})
}

func TestDecisionsThroughOneDepsShareTheHoldFloor(t *testing.T) {
	t.Parallel()
	signer := newHoldSigner(t)
	stub := &holdStub{}
	now := time.Now()
	deps := Deps{
		ServiceToken: serviceTokens(map[string]platformToken{"listener-token": {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)}}),
		Hold:         NewHoldView(stub.read, signer.HoldKeys, nil, nil),
	}
	stub.set(rowOf(signer.reading(t, 3, natsgrant.OperatorPhasePrepare, "hold-1")))
	_, err := Decide(t.Context(), deps, holdServices, serviceRequest("listener-token"))
	require.NoError(t, err, "the listener was refused under the operator's signed prepare")
	stub.set(rowOf(signer.reading(t, 2, natsgrant.OperatorPhaseReleased, "hold-1")))
	decision, err := Decide(t.Context(), deps, holdServices, serviceRequest("listener-token"))
	var refused *Refusal
	require.True(t, errors.As(err, &refused), "the listener %s was admitted over the operator's older row put back: %+v", listenerAccount, decision)
	require.Equal(t, labelHoldUnknown, refused.Label)
	require.ErrorIs(t, refused.Cause, signedrecord.ErrReplay)
	require.Equal(t, 2, stub.called())
}

func TestAHoldRowsUnknownPhaseIsNotPrinted(t *testing.T) {
	t.Parallel()
	signer := newHoldSigner(t)
	stub := &holdStub{}
	now := time.Now()
	deps := Deps{
		ServiceToken: serviceTokens(map[string]platformToken{"listener-token": {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)}}),
		Hold:         NewHoldView(stub.read, signer.HoldKeys, nil, nil),
	}
	const canary = "CANARY-PHASE-4f1c"
	stub.set(rowOf(signer.reading(t, 2, canary, "hold-1")))
	_, err := Decide(t.Context(), deps, holdServices, serviceRequest("listener-token"))
	var refused *Refusal
	require.True(t, errors.As(err, &refused), "the listener %s was admitted under a phase none of the three", listenerAccount)
	require.Equal(t, labelHoldUnknown, refused.Label)
	require.ErrorContains(t, refused.Cause, "none of the three")
	require.NotContains(t, refused.Cause.Error(), canary, "the refusal's cause prints the row's phase")
	require.NotContains(t, err.Error(), canary)
}

func TestADifferentRowAtTheGenReadReadsUnknown(t *testing.T) {
	t.Parallel()
	signer := newHoldSigner(t)
	stub := &holdStub{}
	view := NewHoldView(stub.read, signer.HoldKeys, nil, nil)
	held := signer.reading(t, 3, natsgrant.OperatorPhaseHeld, "hold-1")
	stub.set(rowOf(held))
	phase, known := view.State(t.Context())
	require.True(t, known)
	require.Equal(t, natsgrant.OperatorPhaseHeld, phase)

	stub.set(rowOf(signer.reading(t, 3, natsgrant.OperatorPhaseReleased, "hold-1")))
	phase, err := view.phase(t.Context())
	require.ErrorIs(t, err, signedrecord.ErrFork, "the released row at the held row's gen read as %q", phase)

	stub.set(rowOf(held))
	phase, known = view.State(t.Context())
	require.True(t, known, "the held row read before is unknown after the fork")
	require.Equal(t, natsgrant.OperatorPhaseHeld, phase)
	stub.set(rowOf(signer.reading(t, 4, natsgrant.OperatorPhaseReleased, "hold-1")))
	phase, known = view.State(t.Context())
	require.True(t, known)
	require.Equal(t, natsgrant.OperatorPhaseReleased, phase)
}

func openPool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	pool, err := testpool.NewPool(t.Context(), dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func holdPool(t *testing.T) (pool *pgxpool.Pool, dsn string) {
	t.Helper()
	dsn = calloutFixtureURL(t)
	pool = openPool(t, dsn)
	_, err := pool.Exec(testwait.Context(t), `create schema `+calloutFixtureSchema+`
		create table nats_hold (
			id smallint primary key check (id = 1),
			gen bigint not null check (gen >= 0),
			phase text not null check (phase in ('released', 'prepare', 'held')),
			hold_id text not null,
			reason text not null,
			updated_at timestamptz not null,
			updated_by text not null,
			signed_at timestamptz not null,
			sig text not null
		)
		create table nats_hold_log (
			gen bigint primary key,
			phase text not null,
			hold_id text not null,
			reason text not null,
			written_at timestamptz not null,
			written_by text not null,
			signed_at timestamptz not null,
			sig text not null
		)`)
	require.NoError(t, err, "create the NATS writer hold fixture tables")
	return pool, dsn
}

func proxiedHoldPool(t *testing.T) (proxied, direct *pgxpool.Pool, proxy *testnats.Proxy) {
	t.Helper()
	direct, dsn := holdPool(t)
	proxy = testnats.StartProxy(t, dsn)
	return openPool(t, proxy.URL()+"&pool_max_conns=2"), direct, proxy
}

type holdTable struct {
	pool   *pgxpool.Pool
	signer holdSigner
}

func (h holdTable) write(t *testing.T, gen uint64, phase natsgrant.OperatorPhase, holdID string) natshold.Reading {
	t.Helper()
	row := h.signer.reading(t, gen, phase, holdID)
	_, err := h.pool.Exec(context.Background(), `with written as (
			insert into nats_hold (id, gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig)
			values (1, $1, $2, $3, 'test', now(), $4, $5, $6)
			on conflict (id) do update set gen = excluded.gen, phase = excluded.phase, hold_id = excluded.hold_id,
				reason = excluded.reason, updated_at = excluded.updated_at, updated_by = excluded.updated_by,
				signed_at = excluded.signed_at, sig = excluded.sig
			returning gen, phase, hold_id, reason, signed_at, sig)
		insert into nats_hold_log (gen, phase, hold_id, reason, written_at, written_by, signed_at, sig)
		select gen, phase, hold_id, reason, now(), $4, signed_at, sig from written`,
		int64(row.Gen), row.Phase, row.HoldID, operatorAccount, row.SignedAt, row.Sig)
	require.NoError(t, err, "write the hold row at gen %d", gen)
	return row
}

func (h holdTable) replace(t *testing.T, row natshold.Reading) {
	t.Helper()
	h.admin(t, `update nats_hold set gen = $1, phase = $2, hold_id = $3, signed_at = $4, sig = $5 where id = 1`,
		int64(row.Gen), row.Phase, row.HoldID, row.SignedAt, row.Sig)
}

func (h holdTable) admin(t *testing.T, statement string, args ...any) {
	t.Helper()
	_, err := h.pool.Exec(context.Background(), statement, args...)
	require.NoError(t, err, "%s", statement)
}

func TestAnUnsignedOrReplayedHoldRowReadsUnknown(t *testing.T) {
	t.Parallel()
	pool, _ := holdPool(t)
	table := holdTable{pool: pool, signer: newHoldSigner(t)}
	now := time.Now()
	registry := metrics.New()
	read := func(ctx context.Context) (natshold.Reading, bool, error) {
		return natshold.Read(ctx, pool, calloutFixtureSchema)
	}
	running := Deps{
		ServiceToken: serviceTokens(map[string]platformToken{"listener-token": {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)}}),
		Hold:         NewHoldView(read, table.signer.HoldKeys, nil, NewMetrics(registry)),
	}
	listener := func(deps Deps) error {
		_, err := Decide(t.Context(), deps, holdServices, serviceRequest("listener-token"))
		return err
	}
	requireUnknown := func(what string, cause error) {
		t.Helper()
		phase, known := running.Hold.State(t.Context())
		require.False(t, known, "%s read as %s", what, phase)
		err := listener(running)
		var refused *Refusal
		require.True(t, errors.As(err, &refused), "the listener %s was admitted after %s", listenerAccount, what)
		require.Equal(t, labelHoldUnknown, refused.Label)
		require.ErrorIs(t, refused.Cause, cause, "%s", what)
	}

	released := table.write(t, 2, natsgrant.OperatorPhaseReleased, "hold-1")
	held := table.write(t, 3, natsgrant.OperatorPhaseHeld, "hold-1")
	phase, known := running.Hold.State(t.Context())
	require.True(t, known)
	require.Equal(t, natsgrant.OperatorPhaseHeld, phase)
	err := listener(running)
	var refused *Refusal
	require.True(t, errors.As(err, &refused), "a listener was admitted under the operator's signed held")
	require.Equal(t, labelHeld, refused.Label)

	table.admin(t, `update nats_hold set phase = 'released' where id = 1`)
	requireUnknown("the admin's update of the phase to released", signedrecord.ErrBadSignature)

	table.replace(t, newHoldSigner(t).reading(t, 3, natsgrant.OperatorPhaseReleased, "hold-1"))
	requireUnknown("a released row signed by another key", signedrecord.ErrBadSignature)

	table.replace(t, released)
	requireUnknown("the operator's older released at gen 2, written back", signedrecord.ErrReplay)
	require.Equal(t, "1", holdUnknownGauge(t, registry))

	restarted := running
	restarted.Hold = NewHoldView(read, table.signer.HoldKeys, nil, nil)
	phase, known = restarted.Hold.State(t.Context())
	require.True(t, known, "a new view did not accept the older signed row: the residual is not what the design states")
	require.Equal(t, natsgrant.OperatorPhaseReleased, phase)
	require.NoError(t, listener(restarted))

	table.replace(t, held)
	phase, known = running.Hold.State(t.Context())
	require.True(t, known, "the operator's signed held at the floor read as unknown")
	require.Equal(t, natsgrant.OperatorPhaseHeld, phase)
}
