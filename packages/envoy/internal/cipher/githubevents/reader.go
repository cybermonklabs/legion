// Package githubevents is the broker's reader of GitHub's CI events: one core NATS connection of
// the broker's own, kind cipher (natsgrant.Cipher), whose subscriptions read every workflow_run,
// workflow_job and status the webhook listener publishes on the CI lane and on GitHub's lane
// (natsgrant.CipherEvents). It keeps a generation for each run and commit those events name, the
// last time an event of each kind reached it from each repository, completion marks for runs'
// attempts and jobs, a connection epoch and the count of messages nats.go dropped. A store of
// GitHub's answers reads them through View, which answers an answer fresh only while all of these
// say nothing moved (Reader.Fresh). It reads no stream: a message published while it is away is
// not read, and the epoch makes every answer stamped before the absence stale.
package githubevents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// Clock is the part of clock.Clock the reader reads: the time each event reaches it and each
// stamp is taken at.
type Clock interface {
	Now() time.Time
}

// Settings is how the reader connects and what it reports to.
type Settings struct {
	// URLs are the hub's servers, BROKER_NATS_URLS.
	URLs []string
	// Credential and Keeper are natscred.Service's two results for the broker's own projected
	// token (natscred.ServiceFile, BROKER_CIPHER_NATS_TOKEN_FILE): the CONNECT user and token the
	// auth service admits as kind cipher, and the keeper that moves the connection to a later
	// token before the one it presented lapses, whose reconnect moves the epoch. A nil Keeper runs
	// none.
	Credential nats.Option
	Keeper     natscred.Keeper
	// Name is the connection's name before its build (buildversion.ConnectionBuild):
	// cipher/<pod>.
	Name string
	// Limit is how long after its stamp an answer may be fresh, 0 to 10 minutes
	// (BROKER_GITHUB_FRESH_LIMIT): 0 observes only, and answers nothing fresh.
	Limit time.Duration
	// Clock is the time events reach the reader and stamps are taken at; nil is the wall clock.
	Clock Clock
	// Metrics registers the reader's metrics; nil registers them nowhere a scrape reads.
	Metrics *metrics.Registry
	// Log is where the reader writes its connection's events; nil is slog.Default().
	Log *slog.Logger
}

// The bound of each subscription's list of messages nats.go holds for its callback: past either,
// nats.go drops each new message, counts it (nats.Subscription.Dropped), and reports the slow
// consumer once as the subscription enters that state. The callback takes a message in
// microseconds, so the list grows only while it cannot run; 10,000 messages is minutes of the
// busiest CI lane hour (about 97,000 workflow_job deliveries), and 16 MiB is five subscriptions'
// worth within the broker's 1 GiB, where nats.go's own default is 64 MiB each.
const (
	pendingLimitMessages = 10_000
	pendingLimitBytes    = 16 << 20
)

// connectionMessage is the message of each line the reader writes of its connection: its connect,
// each disconnect, reconnect and slow consumer, a failed reconnect attempt at most once a
// natsconn.ReconnectErrorInterval, and every other error nats.go reports of it. An error is
// written by its class (natsconn.ConnectionClass), never its text, which can name the server by
// the host its URL spells.
const connectionMessage = "broker: the GitHub event reader's connection"

// Reader is a running reader, the View a store reads.
type Reader struct {
	nc    *nats.Conn
	subs  []*nats.Subscription
	clock Clock
	log   *slog.Logger
	limit time.Duration
	epoch atomic.Uint64
	// connected is whether the connection is up, as its connect, disconnect and reconnect handlers
	// last said, each moving the epoch before it sets the flag up. Fresh reads it rather than
	// nats.Conn.IsConnected, which takes the connection's lock: a reconnect holds that lock through
	// its dial and its wait for the server's INFO, up to the connect timeout (2 s), so a request on
	// the store's path would wait that long. The handlers run on nats.go's callback goroutine, in
	// the order of the events, a moment after each.
	connected atomic.Bool
	// reconnectFailureLogged is when the last failed reconnect attempt was logged, zero since the
	// connection last came up. Only nats.go's callback goroutine reads and writes it.
	reconnectFailureLogged time.Time

	events *metrics.Counter
	lag    *metrics.Histogram

	mu              sync.Mutex
	lastGeneration  uint64
	generations     map[Object]generation
	generationOrder queue[Object]
	coverage        map[coverageKey]time.Time
	completions     map[completionKey]time.Time
	completionOrder queue[completionKey]
	hooks           []func(Object)
}

var _ View = (*Reader)(nil)

// Start connects to the hub as s.Credential names, subscribes natsgrant.CipherEvents, and keeps
// what they say until ctx ends, which closes the connection. The hub need not answer yet: the
// connection is retried in the background, forever, a second apart, and the subscriptions are
// sent once it connects. Its inbox prefix is natsgrant.CipherInbox, under the reply root, so a
// request made on the connection is answered there. It refuses no URLs, no credential, and a
// negative limit.
func Start(ctx context.Context, s Settings) (*Reader, error) {
	if len(s.URLs) == 0 {
		return nil, errors.New("githubevents: no hub URL")
	}
	if s.Credential == nil {
		return nil, errors.New("githubevents: no credential")
	}
	if s.Limit < 0 {
		return nil, fmt.Errorf("githubevents: a negative limit, %s", s.Limit)
	}
	r := &Reader{
		clock: s.Clock, log: s.Log, limit: s.Limit,
		generations: map[Object]generation{}, coverage: map[coverageKey]time.Time{},
		completions: map[completionKey]time.Time{},
	}
	if r.clock == nil {
		r.clock = clock.Real()
	}
	if r.log == nil {
		r.log = slog.Default()
	}
	registry := s.Metrics
	if registry == nil {
		registry = metrics.New()
	}
	r.events = registry.NewCounter(eventsMetric, eventsHelp)
	r.lag = registry.NewHistogram(lagMetric, lagHelp, lagBuckets)

	name := s.Name
	if build := buildversion.ConnectionBuild(); build != "" {
		name += " " + build
	}
	nc, err := nats.Connect(strings.Join(s.URLs, ","), s.Credential, nats.Name(name),
		nats.CustomInboxPrefix(natsgrant.CipherInbox),
		nats.MaxReconnects(-1), nats.RetryOnFailedConnect(true), nats.ReconnectWait(time.Second),
		// Pings a second apart, two outstanding at most, as the NATS auth service's own connection
		// to the same hub (bus.WithSilentCutDetection): a connection the network cut silently is
		// found within about three seconds, and its disconnect moves the epoch, rather than reading
		// as connected while it receives nothing.
		nats.PingInterval(time.Second), nats.MaxPingsOutstanding(2),
		// The first connect moves the epoch too, so no answer stamped before it is fresh: events
		// published before the reader connected never reached it.
		nats.ConnectHandler(func(*nats.Conn) {
			epoch := r.epoch.Add(1)
			r.connected.Store(true)
			r.reconnectFailureLogged = time.Time{}
			r.log.Info(connectionMessage, "event", "connected", "epoch", epoch)
		}),
		// A disconnect with no error is one the reader asked for, a token renewal's reconnect
		// (natscred.Keeper), so it is logged at INFO; any other at WARN.
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			r.connected.Store(false)
			epoch := r.epoch.Add(1)
			if err == nil {
				r.log.Info(connectionMessage, "event", "disconnected", "epoch", epoch)
				return
			}
			r.log.Warn(connectionMessage, "event", "disconnected", "epoch", epoch, "error", natsconn.ConnectionClass(err))
		}),
		// The epoch moves before the flag goes up, so an answer stamped while the reader was away
		// is never fresh between the two. Each outage logs its own first failed attempt at once.
		nats.ReconnectHandler(func(*nats.Conn) {
			epoch := r.epoch.Add(1)
			r.connected.Store(true)
			r.reconnectFailureLogged = time.Time{}
			r.log.Info(connectionMessage, "event", "reconnected", "epoch", epoch)
		}),
		// A failed reconnect attempt is otherwise silent: nats.go retries a second apart, forever.
		// The first of an outage is logged, and then one a natsconn.ReconnectErrorInterval on the
		// reader's clock, as the bus logs its own (internal/bus, reconnectErrThrottle).
		nats.ReconnectErrHandler(func(_ *nats.Conn, err error) {
			now := r.clock.Now()
			if !r.reconnectFailureLogged.IsZero() && now.Sub(r.reconnectFailureLogged) < natsconn.ReconnectErrorInterval {
				return
			}
			r.reconnectFailureLogged = now
			r.log.Warn(connectionMessage, "event", "reconnect_failed", "epoch", r.epoch.Load(), "error", natsconn.ConnectionClass(err))
		}),
		nats.ErrorHandler(func(_ *nats.Conn, sub *nats.Subscription, err error) {
			subject := ""
			if sub != nil {
				subject = sub.Subject
			}
			if errors.Is(err, nats.ErrSlowConsumer) {
				epoch := r.epoch.Add(1)
				dropped := 0
				if sub != nil {
					dropped, _ = sub.Dropped()
				}
				r.log.Warn(connectionMessage, "event", "slow_consumer", "epoch", epoch, "subject", subject, "dropped", dropped)
				return
			}
			r.log.Error(connectionMessage, "event", "error", "subject", subject, "error", natsconn.ConnectionClass(err))
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("githubevents: connect to the hub's %d BROKER_NATS_URLS entries: %w", len(s.URLs), err)
	}
	for _, subject := range natsgrant.CipherEvents() {
		sub, err := nc.Subscribe(subject, r.handle)
		if err == nil {
			err = sub.SetPendingLimits(pendingLimitMessages, pendingLimitBytes)
		}
		if err != nil {
			nc.Close()
			return nil, fmt.Errorf("githubevents: subscribe %s: %w", subject, err)
		}
		r.subs = append(r.subs, sub)
	}
	r.nc = nc
	registry.NewGaugeFunc(epochMetric, epochHelp, func() int64 { return int64(r.epoch.Load()) })
	registry.NewCounterFunc(droppedMetric, droppedHelp, func() int64 { return int64(r.dropped()) })
	registry.NewGaugeFunc(pendingMetric, pendingHelp, r.pendingBytes)
	if s.Keeper != nil {
		go s.Keeper.Keep(ctx, nc)
	}
	go func() {
		<-ctx.Done()
		nc.Close()
	}()
	return r, nil
}

// handle is each subscription's callback, which nats.go runs on that subscription's one delivery
// goroutine: it counts the message by kind and form, observes its lag, and keeps what it says,
// then calls the change hooks with the object it moved, holding no lock.
func (r *Reader) handle(msg *nats.Msg) {
	received := r.clock.Now()
	e := decode(msg.Subject, msg.Data)
	r.events.Inc([2]string{"kind", e.kind}, [2]string{"form", e.form})
	if e.form == formUndecodable {
		r.log.Debug("broker: the GitHub event reader's undecodable message", "subject", msg.Subject, "kind", e.kind, "why", e.why)
		return
	}
	if !e.bodyTime.IsZero() {
		r.lag.Observe(max(received.Sub(e.bodyTime).Seconds(), 0), [2]string{"kind", e.kind})
	}
	moved, hooks := r.record(e, received)
	if moved == nil {
		return
	}
	for _, hook := range hooks {
		hook(*moved)
	}
}

// dropped is the messages nats.go has dropped across the reader's subscriptions.
func (r *Reader) dropped() uint64 {
	var total uint64
	for _, sub := range r.subs {
		if n, err := sub.Dropped(); err == nil && n > 0 {
			total += uint64(n)
		}
	}
	return total
}

// pendingBytes is the bytes nats.go holds for the reader's callbacks across its subscriptions.
func (r *Reader) pendingBytes() int64 {
	var total int64
	for _, sub := range r.subs {
		if _, bytes, err := sub.Pending(); err == nil {
			total += int64(bytes)
		}
	}
	return total
}
