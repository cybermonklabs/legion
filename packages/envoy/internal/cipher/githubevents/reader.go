// Package githubevents reads GitHub's CI events on the broker's own NATS connection. It reads
// GitHub-lane copies by core subscription and the CI lane through a per-reader JetStream consumer.
// It tracks object generations, repository coverage, completion marks, connection epochs and
// dropped messages. A store asks View whether its stamp is still fresh. A disconnect or a gap in
// the consumer's stream sequence invalidates earlier stamps, and catch-up ends before new stamps
// can be fresh.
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

// Bound the messages nats.go keeps for each subscription. A slow core subscription can drop
// messages even after its first slow-consumer callback, so Fresh also reads the dropped count.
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
	ciSub atomic.Pointer[nats.Subscription]
	clock clock.Clock
	log   *slog.Logger
	limit time.Duration
	epoch atomic.Uint64
	// connected is the reader's own readiness flag, not nats.Conn.IsConnected: that method takes
	// the connection lock, which a reconnect can hold for the dial timeout.
	connected atomic.Bool
	// state orders disconnects, core settles and CI catch-up. A link identifies one connection
	// generation, so work from an earlier connection cannot make a later one ready.
	state     sync.Mutex
	links     uint64
	coreLink  uint64
	ciLink    uint64
	linkEvent string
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

// Start connects to the hub, subscribes to GitHub copies and starts the CI stream consumer.
// It returns while the hub is unavailable and retries in the background. No stamp is fresh until
// the core subscriptions have settled and the CI consumer has caught up.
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
				var epoch uint64
				if sub != nil && sub == r.ciSub.Load() {
					epoch = r.invalidateCI()
				} else {
					epoch = r.epoch.Add(1)
				}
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
	go r.consumeCI(ctx, nc)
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
	r.linkEvent = event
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

// settled records a core settle only for the connection that started it.
func (r *Reader) settled(event string, link uint64) {
	r.state.Lock()
	defer r.state.Unlock()
	if r.links != link {
		r.log.Debug(connectionMessage, "event", "overtaken", "settling", event)
		return
	}
	r.coreLink = link
	r.activateLocked()
}

// activateLocked waits for both the core subscriptions and the CI consumer's catch-up.
func (r *Reader) activateLocked() {
	if r.links == 0 || r.coreLink != r.links || r.ciLink != r.links || r.connected.Load() {
		return
	}
	epoch := r.epoch.Add(1)
	r.connected.Store(true)
	r.log.Info(connectionMessage, "event", r.linkEvent, "epoch", epoch)
}

// invalidateCI makes a gap invalidate stamps immediately; no new stamp is fresh before catch-up.
func (r *Reader) invalidateCI() uint64 {
	r.state.Lock()
	defer r.state.Unlock()
	r.ciLink = 0
	if !r.connected.Swap(false) {
		return r.epoch.Load()
	}
	r.linkEvent = "caught_up"
	return r.epoch.Add(1)
}

func (r *Reader) currentLink() uint64 {
	r.state.Lock()
	defer r.state.Unlock()
	return r.links
}

func (r *Reader) ciCaughtUp(link uint64) {
	r.state.Lock()
	defer r.state.Unlock()
	if link != r.links {
		return
	}
	r.ciLink = link
	r.activateLocked()
}

func (r *Reader) ciNeedsCatchUp(link uint64) bool {
	r.state.Lock()
	defer r.state.Unlock()
	return r.links == link && r.ciLink != link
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
	if sub := r.ciSub.Load(); sub != nil {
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
	if sub := r.ciSub.Load(); sub != nil {
		if _, bytes, err := sub.Pending(); err == nil {
			total += int64(bytes)
		}
	}
	return total
}
