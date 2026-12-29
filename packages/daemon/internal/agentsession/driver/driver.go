// Package driver is the lease holder of harness sessions. It hears each session's log through
// sessionlog's Wake, takes the session's lease, rebuilds the pure core's State from the newest
// checkpoint and the events after it, and carries out the core's effects: fenced writes to the
// log, model calls, the executor's Run, Kill and Reconcile, and the driver-side tools. A session
// stays in a driver's memory only while it has work; once its turn ended and nothing waits, the
// driver releases its lease and forgets it. A notice of an event the session's loop had already
// read can reach the driver after that; while the driver keeps its record of what the loop read,
// that notice takes no new lease (forgotten).
//
// The core's rules are in internal/core/agentsession's package doc; this package keeps the
// driver's side of them:
//
//   - It feeds the log's events to Step in seq order, its own included, as it reads them back:
//     after each write it reads the log from the last seq it fed.
//   - On acquire it writes nothing before the executor answered Reconcile, which also tells the
//     executor the new epoch, so a Run of an older holder can start nothing afterwards.
//   - A model call runs beside the session's loop, which meanwhile feeds nothing: the attempts the
//     call records are judged once it returns, so a failed attempt that another model follows is
//     no end of the turn. A cancel request read during the call cancels it.
//   - A failed fenced write, a refused renewal, or Stop without a renewal loses the lease: Step
//     gets LeaseLost and the driver writes and starts nothing more for the session.
package driver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/agentdef"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/executor"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/modelcall"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/sessionlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/tools"
	core "github.com/cybermonklabs/legion/packages/daemon/internal/core/agentsession"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// The lease timing of the spec: a lease lasts 30 s by the database's clock (sessionlog.Config),
// its holder renews it every 5 s and stops after 20 s without a renewal; the other 10 s cover
// clock drift and slow writes.
const (
	DefaultRenew = 5 * time.Second
	DefaultStop  = 20 * time.Second
	// DefaultExecutorCallTimeout bounds one HTTP request to an executor.
	DefaultExecutorCallTimeout = 10 * time.Second
	// DefaultModelTime bounds one model attempt, its one retry included.
	DefaultModelTime = 10 * time.Minute
	// DefaultOutputTokens bounds each reply: agentloop makes no call without a bound, and every
	// provider the harness calls takes this many.
	DefaultOutputTokens = 16384
	// DefaultDepth is the recursion limit of a root session created with none.
	DefaultDepth = 3
	// CompactAtWindow, as Config.CompactAt, compacts at windowShare of the serving model's
	// context window.
	CompactAtWindow = -1
	windowShare     = 0.85
)

// NewExecutorDirectory bounds each request without changing the client's connection pool.
func NewExecutorDirectory(log sessionlog.Log, timeout time.Duration) *executor.Directory {
	if timeout <= 0 {
		timeout = DefaultExecutorCallTimeout
	}
	return executor.NewDirectory(log.ResolveExecutor, &http.Client{Timeout: timeout})
}

// Config is a driver's setting. Log, Executor, Owner and Agents are required.
type Config struct {
	Log             sessionlog.Log
	Activity        func(delta int)
	Executor        func(ctx context.Context, id string) (executor.Commander, error)
	CurrentExecutor func(ctx context.Context, id string) (executor.Commander, error)
	Model           modelcall.Caller
	Tracer          trace.Tracer
	Clock           clock.Clock
	Owner           string
	Agents          func(name string) (body []byte, path string, err error)
	Deployment      agentdef.Deployment
	SkillDirs       []string
	Rules           []string
	ToolEnv         map[string]string
	Depth           int
	Renew, Stop     time.Duration
	ModelTime       time.Duration
	OutputTokens    int
	CompactAt       int
	ShakeMinBytes   int
	CostLimit       float64
	Stepped         func(sid uuid.UUID, from core.State, e core.Event)
	Logger          *slog.Logger
}

// LiveSink takes what a gateway in this process streams to its clients beside the log: each
// reply's text as it streams, the failure of an attempt the next model follows (so a client can
// mark the text it already showed), each event the driver commits, and each wait a model call
// makes on a provider's limit.
type LiveSink interface {
	Delta(session uuid.UUID, turn, step int, thought bool, text string)
	AttemptFailed(session uuid.UUID, turn, step int, reason string)
	Committed(e event.Event)
	Wait(session uuid.UUID, turn int, until time.Time, reason string)
}

// ChildEnd is a child's end on its way to its parent: the input the parent's log took, and the
// child's session_ended.
type ChildEnd struct {
	Parent, Child uuid.UUID
	DeliveryID    string
	Ended         event.SessionEnded
}

// ChildEndPublisher publishes a child's end beyond the parent's log, as Envoy does in a later
// slice. The driver calls it after the parent's log took the end and before it marks the end
// published, again on each acquire until it succeeds, so a receiver drops a repeat by DeliveryID.
type ChildEndPublisher interface {
	PublishChildEnd(ctx context.Context, end ChildEnd) error
}

// Option adds to a driver what its deployment compiles in.
type Option func(*Driver)

// WithLiveSink streams to a gateway in this process.
func WithLiveSink(sink LiveSink) Option { return func(d *Driver) { d.live = sink } }

// WithChildEndPublisher publishes children's ends beyond their parents' logs.
func WithChildEndPublisher(p ChildEndPublisher) Option { return func(d *Driver) { d.publisher = p } }

// WithTools adds compiled-in tools beside the built-in ones; each is driver-placed and runs in the
// driver (tools.NewRegistry says what each must carry).
func WithTools(extra ...tools.Tool) Option {
	return func(d *Driver) { d.extra = append(d.extra, extra...) }
}

type noLive struct{}

func (noLive) Delta(uuid.UUID, int, int, bool, string)   {}
func (noLive) AttemptFailed(uuid.UUID, int, int, string) {}
func (noLive) Committed(event.Event)                     {}
func (noLive) Wait(uuid.UUID, int, time.Time, string)    {}

type noPublisher struct{}

func (noPublisher) PublishChildEnd(context.Context, ChildEnd) error { return nil }

// Driver holds the leases of the sessions that have work and drives each one.
type Driver struct {
	cfg       Config
	live      LiveSink
	publisher ChildEndPublisher
	extra     []tools.Tool
	tools     *tools.Registry

	mu        sync.Mutex
	sessions  map[uuid.UUID]*entry
	forgotten map[uuid.UUID]forgotten
	wg        sync.WaitGroup
}

type entry struct {
	kick             chan struct{}
	leaving          bool
	again            bool
	notified, leftAt int64
	force            bool
}

// forgotten is the last seq the loop of a session read before the driver let the session go, and
// when it let it go. Postgres sends a commit's notice to the Wake connection, which the driver
// reads on its own time, so the notice of the loop's last write can come after the driver forgot
// the session. Such a notice is no new work: without this record it would start a loop that takes
// the next lease, reads the log, reconciles the workspace's executor and leaves. A record lasts
// forgetWindow, and the driver keeps at most forgetLimit records, dropping the oldest. A notice
// checks only its own session's record; each forget and Run every forgetWindow drop the records
// past the window, so a session that never comes back has no record after twice the window, and
// the map never holds more than forgetLimit (Go keeps a map's buckets at their peak, so that is
// the bound on its memory). A stale notice that comes after its record expired or was dropped
// starts a loop, which finds nothing to do and leaves.
type forgotten struct {
	fed int64
	at  time.Time
}

const (
	forgetWindow = time.Minute
	forgetLimit  = 4096
)

// New checks cfg and fills its defaults.
func New(cfg Config, opts ...Option) (*Driver, error) {
	switch {
	case cfg.Log == nil, cfg.Executor == nil, cfg.Owner == "", cfg.Agents == nil:
		return nil, errors.New("driver: the config needs Log, Executor, Owner and Agents")
	}
	if cfg.CurrentExecutor == nil {
		cfg.CurrentExecutor = cfg.Executor
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.Real()
	}
	if cfg.Renew <= 0 {
		cfg.Renew = DefaultRenew
	}
	if cfg.Stop <= 0 {
		cfg.Stop = DefaultStop
	}
	if cfg.Stop <= cfg.Renew {
		return nil, fmt.Errorf("driver: Stop (%s) must be longer than Renew (%s)", cfg.Stop, cfg.Renew)
	}
	if cfg.ModelTime <= 0 {
		cfg.ModelTime = DefaultModelTime
	}
	if cfg.OutputTokens <= 0 {
		cfg.OutputTokens = DefaultOutputTokens
	}
	if cfg.Depth <= 0 {
		cfg.Depth = DefaultDepth
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	d := &Driver{cfg: cfg, live: noLive{}, publisher: noPublisher{}, sessions: map[uuid.UUID]*entry{}, forgotten: map[uuid.UUID]forgotten{}}
	for _, opt := range opts {
		opt(d)
	}
	registry, err := tools.NewRegistry(d.extra...)
	if err != nil {
		return nil, fmt.Errorf("driver: %w", err)
	}
	d.tools = registry
	return d, nil
}

// Run serves every session Wake yields until ctx ends, then waits for each session's loop to
// release its lease. A uuid.Nil, which Wake yields after it dialled again, kicks every session
// this driver holds: a notification sent while Wake was down is lost, and Wake's sweep yields
// only sessions with no live lease.
func (d *Driver) Run(ctx context.Context) error {
	wakes, err := d.cfg.Log.Wake(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("driver: listen for wakes: %w", err)
	}
	defer d.wg.Wait()
	prune := d.cfg.Clock.NewTimer(forgetWindow)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-prune.C():
			d.mu.Lock()
			d.pruneForgotten(d.cfg.Clock.Now())
			d.mu.Unlock()
			prune.Reset(forgetWindow)
		case n, ok := <-wakes:
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				return errors.New("driver: Wake's channel closed")
			}
			d.notice(ctx, n)
		}
	}
}

// Kick has sid served: its loop reads the log again, or a new loop takes its lease.
func (d *Driver) Kick(ctx context.Context, sid uuid.UUID) {
	d.notice(ctx, sessionlog.Notice{Session: sid})
}

func (d *Driver) notice(ctx context.Context, n sessionlog.Notice) {
	if n.Session == uuid.Nil {
		d.kickAll()
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if e := d.sessions[n.Session]; e != nil {
		if e.leaving {
			if n.Seq == 0 || n.Seq > e.leftAt {
				e.again = true
			}
			return
		}
		e.notify(n.Seq)
		return
	}
	if d.stale(n) {
		return
	}
	e := &entry{kick: make(chan struct{}, 1)}
	d.sessions[n.Session] = e
	if d.cfg.Activity != nil {
		d.cfg.Activity(1)
	}
	d.wg.Add(1)
	go d.serve(ctx, n.Session, e)
}

func (d *Driver) kickAll() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, e := range d.sessions {
		if e.leaving {
			e.again = true
			continue
		}
		e.notify(0)
	}
}

func (e *entry) notify(seq int64) {
	e.force = e.force || seq == 0
	e.notified = max(e.notified, seq)
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

func (d *Driver) wants(e *entry, fed int64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return e.takeNotice(fed)
}

func (e *entry) takeNotice(fed int64) bool {
	force, notified := e.force, e.notified
	e.force, e.notified = false, 0
	return force || notified > fed
}

// Wait returns once every session loop has ended: those of Run's, once its ctx ended, and those
// a Kick started, once the ctx given to Kick ended or they left.
func (d *Driver) Wait() { d.wg.Wait() }

// Held is the number of sessions this driver serves now.
func (d *Driver) Held() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.sessions)
}

func (d *Driver) serve(ctx context.Context, sid uuid.UUID, e *entry) {
	defer d.wg.Done()
	for {
		if err := d.runSession(ctx, sid, e); err != nil && ctx.Err() == nil {
			d.cfg.Logger.Error("driver: session stopped; its lease runs out and Wake yields it again", "session", sid, "error", err)
		}
		d.mu.Lock()
		if e.again && ctx.Err() == nil {
			e.again, e.leaving = false, false
			d.mu.Unlock()
			continue
		}
		delete(d.sessions, sid)
		if e.leaving {
			d.forget(sid, e.leftAt)
		}
		if d.cfg.Activity != nil {
			d.cfg.Activity(-1)
		}
		d.mu.Unlock()
		return
	}
}

func (d *Driver) leave(e *entry, fed int64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	select {
	case <-e.kick:
		if e.takeNotice(fed) {
			return false
		}
	default:
	}
	e.leaving, e.leftAt = true, fed
	return true
}

// stale reports whether n names a seq the loop of a session this driver forgot had already read,
// within forgetWindow of when the driver forgot it. Any other notice of that session ends its
// record. The caller holds d.mu.
func (d *Driver) stale(n sessionlog.Notice) bool {
	f, ok := d.forgotten[n.Session]
	if !ok {
		return false
	}
	if n.Seq != 0 && n.Seq <= f.fed && d.cfg.Clock.Now().Sub(f.at) < forgetWindow {
		return true
	}
	delete(d.forgotten, n.Session)
	return false
}

// forget records the seq sid's loop had read when it left. The caller holds d.mu.
func (d *Driver) forget(sid uuid.UUID, fed int64) {
	now := d.cfg.Clock.Now()
	d.pruneForgotten(now)
	if _, ok := d.forgotten[sid]; !ok && len(d.forgotten) >= forgetLimit {
		var oldest uuid.UUID
		var at time.Time
		for id, f := range d.forgotten {
			if at.IsZero() || f.at.Before(at) {
				oldest, at = id, f.at
			}
		}
		delete(d.forgotten, oldest)
	}
	d.forgotten[sid] = forgotten{fed: fed, at: now}
}

func (d *Driver) pruneForgotten(now time.Time) {
	for id, f := range d.forgotten {
		if now.Sub(f.at) >= forgetWindow {
			delete(d.forgotten, id)
		}
	}
}
