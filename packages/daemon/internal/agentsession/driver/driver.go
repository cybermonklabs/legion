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

	"github.com/sjawhar/envoy/clock"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

const (
	DefaultRenew               = 5 * time.Second
	DefaultStop                = 20 * time.Second
	DefaultExecutorCallTimeout = 10 * time.Second
	DefaultModelTime           = 10 * time.Minute
	DefaultOutputTokens        = 16384
	DefaultMaxModelSteps       = 5_000
	DefaultDepth               = 3
	CompactAtWindow            = -1
	windowShare                = 0.85
	DefaultShakeProtectTokens  = 16000
	DefaultShakeMinSavings     = 4000
	DefaultKeepRecentTokens    = 20000
	DefaultMemoryBudget        = 512 << 20
	TogetherMemory             = 51 << 20
	DefaultGCPercent           = 90
)

func NewExecutorDirectory(log sessionlog.Log, timeout time.Duration) *command.Directory {
	if timeout <= 0 {
		timeout = DefaultExecutorCallTimeout
	}
	return command.NewDirectory(log.ResolveExecutor, &http.Client{Timeout: timeout})
}

type Config struct {
	Log                                                   sessionlog.Log
	Activity                                              func(delta int)
	Executor                                              func(ctx context.Context, id string) (command.Commander, error)
	CurrentExecutor                                       func(ctx context.Context, id string) (command.Commander, error)
	Model                                                 modelcall.Caller
	Tracer                                                trace.Tracer
	Clock                                                 clock.Clock
	Owner                                                 string
	Agents                                                func(name string) (body []byte, path string, err error)
	Deployment                                            agentdef.Deployment
	SkillDirs                                             []string
	Rules                                                 []string
	ToolEnv                                               map[string]string
	ToolSecrets                                           map[string]string
	Depth                                                 int
	Renew, Stop                                           time.Duration
	ModelTime                                             time.Duration
	OutputTokens                                          int
	MaxModelSteps                                         int
	CompactAt                                             int
	ShakeProtectTokens, ShakeMinSavings, KeepRecentTokens int
	CostLimit                                             float64
	MemoryBudget                                          int64
	MemoryBeside                                          int64
	MemoryLimit                                           func(int64) int64
	GCPercent                                             int
	SetGCPercent                                          func(int) int
	Stepped                                               func(sid uuid.UUID, from core.State, e core.Event)
	Logger                                                *slog.Logger
}

type LiveSink interface {
	Delta(session uuid.UUID, turn, step int, thought bool, text string)
	AttemptFailed(session uuid.UUID, turn, step int, reason string)
	Committed(e event.Event)
	Wait(session uuid.UUID, turn int, until time.Time, reason string)
}

type ChildResult struct {
	Parent, Child      uuid.UUID
	DeliveryID, CallID string
	Items              []event.Item
	Summary            event.Summary
}

type ChildResultPublisher interface {
	PublishChildResult(ctx context.Context, result ChildResult) error
}

type Option func(*Driver)

func WithLiveSink(sink LiveSink) Option { return func(d *Driver) { d.live = sink } }

func WithChildResultPublisher(p ChildResultPublisher) Option {
	return func(d *Driver) { d.publisher = p }
}

func WithTools(extra ...tools.Tool) Option {
	return func(d *Driver) { d.extra = append(d.extra, extra...) }
}

type noLive struct{}

func (noLive) Delta(uuid.UUID, int, int, bool, string)   {}
func (noLive) AttemptFailed(uuid.UUID, int, int, string) {}
func (noLive) Committed(event.Event)                     {}
func (noLive) Wait(uuid.UUID, int, time.Time, string)    {}

type noPublisher struct{}

func (noPublisher) PublishChildResult(context.Context, ChildResult) error { return nil }

type Driver struct {
	cfg       Config
	live      LiveSink
	publisher ChildResultPublisher
	extra     []tools.Tool
	tools     *tools.Registry

	mu        sync.Mutex
	sessions  map[uuid.UUID]*entry
	memory    memoryAdmission
	window    int
	forgotten map[uuid.UUID]forgotten
	wg        sync.WaitGroup
	renewer   renewer
	admit     admission
}

type entry struct {
	kick             chan struct{}
	leaving          bool
	again            bool
	notified, leftAt int64
	force            bool
	reserved         int64
}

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
	if lease := cfg.Log.Lease(); cfg.Stop >= lease {
		return nil, fmt.Errorf("driver: Stop (%s) must be shorter than the log's lease (%s)", cfg.Stop, lease)
	}
	if cfg.ModelTime <= 0 {
		cfg.ModelTime = DefaultModelTime
	}
	if cfg.OutputTokens <= 0 {
		cfg.OutputTokens = DefaultOutputTokens
	}
	if cfg.MaxModelSteps < 0 {
		return nil, errors.New("driver: MaxModelSteps must be positive")
	}
	if cfg.MaxModelSteps == 0 {
		cfg.MaxModelSteps = DefaultMaxModelSteps
	}
	if cfg.Depth <= 0 {
		cfg.Depth = DefaultDepth
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.MemoryBudget < 0 || cfg.MemoryBeside < 0 {
		return nil, errors.New("driver: MemoryBudget and MemoryBeside must not be negative")
	}
	if cfg.SetGCPercent != nil && cfg.GCPercent < 1 {
		return nil, errors.New("driver: GCPercent must be at least 1")
	}
	d := &Driver{cfg: cfg, live: noLive{}, publisher: noPublisher{}, sessions: map[uuid.UUID]*entry{}, forgotten: map[uuid.UUID]forgotten{},
		window: deploymentWindow(cfg.Deployment)}
	if idle, turn := idleMemory+cfg.MemoryBeside, turnMemory(d.window); cfg.MemoryBudget > 0 {
		if idle+turn > cfg.MemoryBudget {
			return nil, fmt.Errorf("driver: MemoryBudget %d MiB holds no turn of the deployment's largest window (%d tokens, %d MiB beside %d MiB idle)",
				cfg.MemoryBudget>>20, d.window, turn>>20, idle>>20)
		}
		cfg.Logger.Info("driver: memory budget", "budget_mib", cfg.MemoryBudget>>20, "idle_mib", idle>>20, "largest_window", d.window,
			"turn_bytes", turn, "turns_at_largest_window", (cfg.MemoryBudget-idle)/turn)
	}
	for _, opt := range opts {
		opt(d)
	}
	registry, err := tools.NewRegistry(d.extra...)
	if err != nil {
		return nil, fmt.Errorf("driver: %w", err)
	}
	d.tools = registry
	d.memory = newMemoryAdmission(cfg, cfg.Logger)
	setGCPercent(cfg, cfg.Logger)
	return d, nil
}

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
	if n.Owner != "" && n.Owner != d.cfg.Owner {
		d.memory.forget(n.Session)
		return
	}
	size := turnMemory(d.window)
	admitted, queued := d.memory.admit(n.Session, size)
	if !admitted {
		if queued {
			d.cfg.Logger.Info("driver: the memory budget holds no more turns; the session waits in the log", "session", n.Session,
				"reserved_mib", d.memory.reserved>>20, "budget_mib", d.memory.budget>>20, "waiting", len(d.memory.waiting))
		}
		return
	}
	d.startLocked(ctx, n.Session, size)
}

func (d *Driver) startLocked(ctx context.Context, sid uuid.UUID, size int64) {
	e := &entry{kick: make(chan struct{}, 1), reserved: size}
	d.sessions[sid] = e
	if d.cfg.Activity != nil {
		d.cfg.Activity(1)
	}
	d.wg.Add(1)
	go d.serve(ctx, sid, e)
}

func (d *Driver) reserveLocked(ctx context.Context, e *entry, size int64) {
	d.memory.resize(e.reserved, size)
	e.reserved = size
	if ctx.Err() != nil {
		return
	}
	next := turnMemory(d.window)
	for _, sid := range d.memory.take(next) {
		d.startLocked(ctx, sid, next)
	}
}

func (d *Driver) Admission() (reserved, budget int64, waiting int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.memory.reserved, d.memory.budget, len(d.memory.waiting)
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

func (d *Driver) Wait() { d.wg.Wait() }

func (d *Driver) Held() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.sessions)
}

func (d *Driver) serve(ctx context.Context, sid uuid.UUID, e *entry) {
	defer d.wg.Done()
	for {
		if err := d.runSession(ctx, sid, e); err != nil && ctx.Err() == nil {
			d.cfg.Logger.Error("driver: session stopped; its lease is released, and a notice or Wake's next sweep yields it again", "session", sid, "error", err)
		}
		d.mu.Lock()
		if e.again && ctx.Err() == nil {
			e.again, e.leaving = false, false
			d.mu.Unlock()
			continue
		}
		delete(d.sessions, sid)
		if e.leaving {
			d.rememberRead(sid, e.leftAt)
		}
		if d.cfg.Activity != nil {
			d.cfg.Activity(-1)
		}
		d.reserveLocked(ctx, e, 0)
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

// rememberRead records the seq sid's loop had read when it left. The caller holds d.mu.
func (d *Driver) rememberRead(sid uuid.UUID, fed int64) {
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
