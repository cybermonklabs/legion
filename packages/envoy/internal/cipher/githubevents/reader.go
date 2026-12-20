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
	// Clock is the time events reach the reader and stamps are taken at, and the timer each
	// settle waits on (interestSettle); nil is the wall clock.
	Clock clock.Clock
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

// connectionMessage is the message of each line the reader writes of its connection: its connect
// and each reconnect once settled, each disconnect and slow consumer, a settle whose flush failed,
// a failed reconnect attempt at most once a natsconn.ReconnectErrorInterval, and every other error
// nats.go reports of it. An error is written by its class (natsconn.ConnectionClass), never its
// text, which can name the server by the host its URL spells.
const connectionMessage = "broker: the GitHub event reader's connection"

// interestSettle is how long after the server the reader connected to answers a flush sent behind
// its subscriptions the reader waits before it lets a stamp be fresh. The other members of a
// clustered hub hear of the subscriptions over their routes only after that server took them, and
// a message one of them takes before it hears is dropped, not delayed: nats-server keeps interest
// per member, and no client can ask the other members whether they have heard. On a three-member
// cluster with production's cluster block that window measured 0.93 ms median and 4.4 ms at most;
// a second is that window and room for a busy route. It does not cover a member that restarted,
// which opens its client port before its routes form (nats-server v2.15.4 server.go:3334 and 3351,
// route.go:2914), nor any route outage: either can lose events for longer, and such a loss is
// bounded by the fresh limit, as any event the bus loses is.
const interestSettle = time.Second

// settleFlushTimeout bounds a settle's flush: a server that does not answer it within this leaves
// the reader unsettled until the next reconnect.
const settleFlushTimeout = 5 * time.Second

// Reader is a running reader, the View a store reads.
type Reader struct {
	nc    *nats.Conn
	subs  []*nats.Subscription
	clock clock.Clock
	log   *slog.Logger
	limit time.Duration
	epoch atomic.Uint64
	// connected is whether the reader may answer fresh: each connect and reconnect sets it once it
	// has settled (settle), moving the epoch first, and each disconnect clears it, moving the epoch
	// after. Fresh reads it rather than nats.Conn.IsConnected, which takes the connection's lock: a
	// reconnect holds that lock through its dial and its wait for the server's INFO, up to the
	// connect timeout (2 s), so a request on the store's path would wait that long.
	connected atomic.Bool
	// state orders the two transitions that move the epoch and the connected flag together, a
	// disconnect and a settle's commit, so no disconnect lands between a settle's check and its
	// commit. links counts the connects, reconnects and disconnects, so a settle that a later one
	// overtook commits nothing.
	state sync.Mutex
	links uint64
	// subscribed is closed once Start has sent every subscription: nats.go may report the first
	// connect before Start subscribes, and a settle's flush must follow the subscriptions. done is
	// closed when Start's context ends, or before a Start that fails returns, and ends every settle
	// still waiting, so none logs after it.
	subscribed chan struct{}
	done       chan struct{}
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
// sent once it connects. No stamp is fresh until the connection has settled (settle). Its inbox
// prefix is natsgrant.CipherInbox, under the reply root, so a request made on the connection is
// answered there. It refuses no URLs, no credential, and a negative limit.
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
		clock: s.Clock, log: s.Log, limit: s.Limit, subscribed: make(chan struct{}), done: make(chan struct{}),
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
		// The first connect settles too, so no answer stamped before it is fresh: events published
		// before every member of the hub heard the reader's subscriptions never reached it.
		nats.ConnectHandler(func(nc *nats.Conn) {
			r.reconnectFailureLogged = time.Time{}
			r.settle(nc, "connected")
		}),
		// A disconnect with no error is one the reader asked for, a token renewal's reconnect
		// (natscred.Keeper), so it is logged at INFO; any other at WARN.
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			r.state.Lock()
			r.links++
			r.connected.Store(false)
			epoch := r.epoch.Add(1)
			r.state.Unlock()
			if err == nil {
				r.log.Info(connectionMessage, "event", "disconnected", "epoch", epoch)
				return
			}
			r.log.Warn(connectionMessage, "event", "disconnected", "epoch", epoch, "error", natsconn.ConnectionClass(err))
		}),
		// Each outage logs its own first failed attempt at once.
		nats.ReconnectHandler(func(nc *nats.Conn) {
			r.reconnectFailureLogged = time.Time{}
			r.settle(nc, "reconnected")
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
			// Every settle a connect started waits for subscribed, which never closes now, so done
			// ends them before the connection closes and before Start returns.
			close(r.done)
			nc.Close()
			return nil, fmt.Errorf("githubevents: subscribe %s: %w", subject, err)
		}
		r.subs = append(r.subs, sub)
	}
	close(r.subscribed)
	r.nc = nc
	registry.NewGaugeFunc(epochMetric, epochHelp, func() int64 { return int64(r.epoch.Load()) })
	registry.NewCounterFunc(droppedMetric, droppedHelp, func() int64 { return int64(r.dropped()) })
	registry.NewGaugeFunc(pendingMetric, pendingHelp, r.pendingBytes)
	if s.Keeper != nil {
		go s.Keeper.Keep(ctx, nc)
	}
	go func() {
		<-ctx.Done()
		close(r.done)
		nc.Close()
	}()
	return r, nil
}

// settle is the connect and reconnect handlers' work, event naming which. It takes the next link,
// so a later connect, reconnect or disconnect overtakes it, and waits on a goroutine of its own,
// never on nats.go's callback goroutine, which runs every callback in turn and would hold the
// disconnect and slow-consumer callbacks behind it: until Start has sent the subscriptions, then
// for the server's answer to a flush sent behind them, which confirms that server holds them, then
// interestSettle on the reader's clock, for the other members to hear of them. It then commits
// (settled), unless it was overtaken. A flush that fails commits nothing, logged at WARN as event
// settle_failed unless the reader is ending: the disconnect that failed it moved the epoch, and the
// reconnect after it settles again.
func (r *Reader) settle(nc *nats.Conn, event string) {
	r.state.Lock()
	r.links++
	link := r.links
	r.state.Unlock()
	go func() {
		select {
		case <-r.subscribed:
		case <-r.done:
			return
		}
		if err := nc.FlushTimeout(settleFlushTimeout); err != nil {
			select {
			case <-r.done:
			default:
				r.log.Warn(connectionMessage, "event", "settle_failed", "settling", event, "error", natsconn.ConnectionClass(err))
			}
			return
		}
		timer := r.clock.NewTimer(interestSettle)
		defer timer.Stop()
		select {
		case <-timer.C():
		case <-r.done:
			return
		}
		r.settled(event, link)
	}()
}

// settled moves the epoch and then sets the reader connected for the connect or reconnect link
// counts, under the lock a disconnect takes, unless a later connect, reconnect or disconnect came
// first. A committed settle is logged at INFO with its epoch, an overtaken one at DEBUG.
func (r *Reader) settled(event string, link uint64) {
	r.state.Lock()
	defer r.state.Unlock()
	if r.links != link {
		r.log.Debug(connectionMessage, "event", "overtaken", "settling", event)
		return
	}
	epoch := r.epoch.Add(1)
	r.connected.Store(true)
	r.log.Info(connectionMessage, "event", event, "epoch", epoch)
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
