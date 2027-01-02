package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/signinends"
)

const (
	// signInListEvery paces the requests where the service answers at once, as it does while it is at fault.
	signInListEvery = time.Second

	signInListStoreLimit  = 10 * time.Second
	signInListPoolSize    = 3
	connectionsOfTheList  = 1
	signInListCounts      = "broker: the sign-in service has confirmed its list of ends, so sessions get in by it"
	signInListUnknownKind = "broker: the sign-in service has ended records of a kind that this release does not know, so their NATS connections stay, and no session gets in until a release that knows the kind has read the whole list"
	signInListBroken      = "broker: the sign-in service's list of ends does not go on from where it was applied, so no session gets in until the whole list is read and confirmed"
	signInListDoubted     = "broker: the sign-in service's list of ends has gone back or contradicts itself, so no session gets in until the service begins a new history, or until somebody has looked at it and runs envoy-broker " + clearSignInDoubtCommand
)

var errNoSignInClient = errors.New(config.NATSSignInListURLVariable + " is set, and this release has no client that reads a sign-in service's list of ends: unset it until a release has one")

// newSignInClient is replaced in the build for the tests (test_signin_client.go).
var newSignInClient = func(config.SignInList, []signinends.Kind) (signinends.Client, error) { return nil, errNoSignInClient }

func openSignInClient(list config.SignInList) (signinends.Client, error) {
	if !list.On() {
		return nil, nil
	}
	return newSignInClient(list, signinlist.Kinds())
}

// lookWaits has a caller wait for a look that begins after it asks, and wakes the looks for it.
type lookWaits struct {
	wake chan struct{}

	mu      sync.Mutex
	waiting []chan struct{}
}

func newLookWaits() *lookWaits { return &lookWaits{wake: make(chan struct{}, 1)} }

func (w *lookWaits) wait(ctx context.Context) error {
	begun := make(chan struct{})
	w.mu.Lock()
	w.waiting = append(w.waiting, begun)
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
	select {
	case <-begun:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// take is called before a look begins, and settle with its answer once the look is over.
func (w *lookWaits) take() []chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-w.wake:
	default:
	}
	taken := w.waiting
	w.waiting = nil
	return taken
}

func (w *lookWaits) settle(taken []chan struct{}, begun bool) {
	if begun {
		for _, one := range taken {
			close(one)
		}
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.waiting = append(w.waiting, taken...)
}

func (w *lookWaits) sleep(ctx context.Context, on clock.Clock, d time.Duration) error {
	over := on.NewTimer(d)
	defer over.Stop()
	select {
	case <-over.C():
		return nil
	case <-w.wake:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type signInListMetrics struct {
	unknown, breaks *metrics.Counter
	confirmed       atomic.Int64
}

func newSignInListMetrics(registry *metrics.Registry) *signInListMetrics {
	m := &signInListMetrics{
		unknown: registry.NewCounter("broker_nats_signin_list_unknown_ends_total",
			"Ends on the sign-in service's list of a kind that this release does not know, each counted once by each auth process that was running. Their NATS connections stay."),
		breaks: registry.NewCounter("broker_nats_signin_list_breaks_total",
			"Times that the sign-in service's list did not go on from where it was applied, had gone back or contradicted itself, each reason in a row counted once. The log says why, and when sessions get in again."),
	}
	m.unknown.Declare()
	m.breaks.Declare()
	registry.NewGaugeFunc("broker_nats_signin_list_confirmed_timestamp_seconds",
		"When the last request was sent after which the sign-in service confirmed its list of ends and any auth process had applied it, by the login's database, as this process last read it; "+
			"0 until it has read one. Ten minutes after it no session gets in.",
		m.confirmed.Load)
	return m
}

// signInList applies the sign-in service's list of ends. Its next request tells the service that each end so
// far is applied, so it goes out only once a look has begun to close their connections (begun), also for the
// ends that another copy has stored.
type signInList struct {
	store   signinlist.Store
	reader  signinends.Reader
	begun   func(ctx context.Context) error
	clock   clock.Clock
	metrics *signInListMetrics

	cut     signinends.Position
	counts  bool
	unknown int
	broken  string
	failed  bool
}

func (l *signInList) run(ctx context.Context) {
	for {
		began := l.clock.Now()
		wait, err := l.read(ctx)
		if ctx.Err() != nil {
			return
		}
		l.log(err)
		if l.clock.Sleep(ctx, max(wait, signInListEvery-l.clock.Now().Sub(began))) != nil {
			return
		}
	}
}

func (l *signInList) read(ctx context.Context) (time.Duration, error) {
	start, err := l.start(ctx)
	for err == nil && start.Position != l.cut {
		if err := l.begun(ctx); err != nil {
			return 0, err
		}
		l.cut, l.broken = start.Position, ""
		start, err = l.start(ctx)
	}
	if err != nil {
		return 0, err
	}
	wait, err := l.reader.Read(ctx, start, l.apply)
	if err != nil {
		if now, failed := l.start(ctx); failed == nil && now.Position != start.Position {
			return wait, signinlist.ErrSuperseded
		}
	}
	return wait, err
}

func (l *signInList) start(ctx context.Context) (signinends.Start, error) {
	ctx, cancel := l.clock.WithTimeout(ctx, signInListStoreLimit)
	defer cancel()
	start, confirmed, err := l.store.Start(ctx)
	if !confirmed.IsZero() {
		l.metrics.confirmed.Store(confirmed.Unix())
	}
	return start, err
}

func (l *signInList) apply(ctx context.Context, reply signinends.Reply) error {
	storing, cancel := l.clock.WithTimeout(ctx, signInListStoreLimit)
	err := l.store.Apply(storing, reply)
	cancel()
	if err != nil {
		return err
	}
	l.tell(reply)
	if len(reply.Ends) > 0 {
		if err := l.begun(ctx); err != nil {
			return err
		}
	}
	if reply.Step == signinends.Current || reply.Step == signinends.CaughtUp {
		l.cut = reply.Position
	}
	return nil
}

func (l *signInList) tell(reply signinends.Reply) {
	switch reply.Step {
	case signinends.Current:
		if !l.counts {
			slog.Info(signInListCounts, "history", reply.Position.History, "number", reply.Position.Number)
		}
		l.counts, l.unknown, l.broken = true, 0, ""
	case signinends.Broken, signinends.Doubted:
		l.counts = false
		if reply.Why != l.broken {
			l.metrics.breaks.Inc()
			said := map[signinends.Step]string{signinends.Broken: signInListBroken, signinends.Doubted: signInListDoubted}[reply.Step]
			slog.Error(said, "history", reply.Start.Position.History, "number", reply.Start.Position.Number, "why", reply.Why)
		}
		l.broken = reply.Why
	case signinends.Unknown:
		l.counts = false
		if reply.Unknown > l.unknown {
			l.metrics.unknown.Add(int64(reply.Unknown - l.unknown))
			slog.Error(signInListUnknownKind, "ends", reply.Unknown)
		}
		l.unknown = reply.Unknown
	}
}

// log leaves out what tell has logged, and a reply that is void. A process that finds a stored doubt has logged
// none.
func (l *signInList) log(err error) {
	var unknown *signinends.UnsupportedKindError
	switch {
	case errors.Is(err, signinlist.ErrSuperseded), errors.As(err, &unknown):
		return
	case errors.Is(err, signinends.ErrBroken):
		if l.broken == "" {
			slog.Error(signInListDoubted, "error", err)
			l.broken = err.Error()
		}
		return
	}
	switch failed := err != nil; {
	case failed && !l.failed:
		slog.Error("broker: the sign-in service's list of ends cannot be read or applied, so what it ends stays connected, and ten minutes after the last confirmation no session gets in", "error", err)
	case !failed && l.failed:
		slog.Info("broker: the sign-in service's list of ends is read again")
	}
	l.failed = err != nil
}
