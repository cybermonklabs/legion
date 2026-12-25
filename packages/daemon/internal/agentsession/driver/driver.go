// Package driver is the lease holder of harness sessions. It hears each session's log through
// sessionlog's Wake, takes the session's lease, rebuilds the pure core's State from the newest
// checkpoint and the events after it, and carries out the core's effects: fenced writes to the
// log, model calls, the executor's Run, Kill and Reconcile, and the driver-side tools. A session
// stays in a driver's memory only while it has work; once its turn ended and nothing waits, the
// driver releases its lease and forgets it.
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
//     no end of the turn. A cancel request read during the call cancels it. A compaction runs
//     beside the loop the same way, bounded as one model attempt is, and writes its checkpoint
//     or compaction_failed once it returns.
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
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
	// DefaultOutputTokens is the answer allowance for a route whose catalog does not set it.
	DefaultOutputTokens = 16384
	// DefaultMaxModelSteps leaves headroom for the single-turn, 1,000-step workload.
	DefaultMaxModelSteps = 5_000
	// DefaultDepth is the recursion limit of a root session created with none.
	DefaultDepth = 3
	// CompactAtWindow, as Config.CompactAt, compacts at windowShare of the serving model's
	// context window.
	CompactAtWindow = -1
	windowShare     = 0.85
	// DefaultShakeProtectTokens, DefaultShakeMinSavings and DefaultKeepRecentTokens are what the
	// legion-harness binary sets Config.ShakeProtectTokens, Config.ShakeMinSavings and
	// Config.KeepRecentTokens to: Oh My Pi's automatic shake (DEFAULT_SHAKE_CONFIG in
	// packages/agent/src/compaction/shake.ts) keeps the newest 16,000 tokens intact and clears
	// nothing unless it frees 4,000 tokens, and its soft compaction keeps the newest 20,000 tokens
	// word for word (keepRecentTokens in DEFAULT_COMPACTION_SETTINGS, compaction.ts).
	DefaultShakeProtectTokens = 16000
	DefaultShakeMinSavings    = 4000
	DefaultKeepRecentTokens   = 20000
	// DefaultMemoryBudget is what the legion-harness binary sets Config.MemoryBudget to: the
	// 512 MiB peak a role process may hold (INFRA-3862).
	DefaultMemoryBudget = 512 << 20
	// TogetherMemory is what the gateway and the executor may hold beside the driver where one
	// process serves all three (legion-harness run), which admission and the soft memory limit
	// count beside the driver's own idle allowance (Config.MemoryBeside). Measured with the A40
	// load (200,000 tokens, two rounds alternating the modes on one machine): a together process's
	// peak resident memory was 1.24 and 10.76 MiB above the split driver's at 32 turns, and 18.38
	// and 48.18 MiB at 112; the largest with 5% added is 50.6 MiB. At 112 turns that is more than a
	// together process admits at the default budget, 96 turns of 200,000 tokens.
	TogetherMemory = 51 << 20
	// DefaultGCPercent is the Go collector's percent (GOGC) the legion-harness binary's driver sets
	// when it starts (Config.GCPercent): the heap grows to this percent above the live heap before
	// the next collection. 90 is the largest percent at which the split driver's anonymous growth
	// stayed under 4 MiB a busy turn in every repeat at 32, 64 and 112 turns of 200,000 tokens, in
	// A48's build-machine Job at 6b9eceb49255 (reports/A-A48-gc-job.log, five repeats each): its
	// largest repeats were 3.96, 3.77 and 3.58, where 100 reached 4.09 at 32 turns. CPU per turn at
	// 32 turns was 56.73 ms against 55.37 at 100.
	DefaultGCPercent = 90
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
	Log sessionlog.Log
	// Activity receives +1 on admitting and -1 on retiring a local session loop.
	// It must not call back into the driver.
	Activity func(delta int)
	// Executor answers the executor protocol of the executor a workspace names by id: the one in
	// this process, or a client of one apart. sessionlog.ErrNoExecutor says the id is unknown.
	Executor func(ctx context.Context, id string) (executor.Commander, error)
	// CurrentExecutor resolves the registry row for Reconcile and a Kill retry. Nil uses Executor.
	CurrentExecutor func(ctx context.Context, id string) (executor.Commander, error)
	// Model makes one model call; nil is agentloop.Call. Tracer takes each call's span; nil is
	// the global tracer provider's.
	Model  modelcall.Caller
	Tracer trace.Tracer
	// Clock times renewals and the stop; nil is clock.Real().
	Clock clock.Clock
	// Owner names this driver on each lease it takes.
	Owner string
	// Agents reads the definition file held under name and returns its bytes and path.
	Agents func(name string) (body []byte, path string, err error)
	// Deployment resolves a definition's models; SkillDirs hold the skills a definition names;
	// Rules are the rules every request carries after the role prompt.
	Deployment agentdef.Deployment
	SkillDirs  []string
	Rules      []string
	// ToolEnv is the environment of every tool process, under the session's own Env. The
	// driver's own environment never reaches a tool.
	ToolEnv map[string]string
	// ToolSecrets are injected only into workspace calls, outside durable session configuration.
	ToolSecrets map[string]string
	// Depth is the recursion limit of a root session whose row holds none; DefaultDepth when 0.
	Depth int
	// Renew is how often a held lease is renewed, and Stop how long without a renewal the driver
	// keeps a session before it gives the lease up as lost.
	Renew, Stop time.Duration
	// ModelTime bounds each model attempt and OutputTokens each reply; DefaultModelTime and
	// DefaultOutputTokens when 0.
	ModelTime    time.Duration
	OutputTokens int
	// MaxModelSteps bounds a turn. A zero-valued Go Config uses DefaultMaxModelSteps;
	// a deployment that sets the limit must give a positive integer.
	MaxModelSteps int
	// CompactAt is the size of a request, in estimated tokens, above which the driver compacts
	// before the model call. CompactAtWindow is 85% of the serving model's context window, and no
	// automatic compaction where the deployment does not give it, as Oh My Pi's shouldCompact; 0
	// compacts only on a client's request, or when a reply is cut by the context window.
	CompactAt int
	// ShakeProtectTokens keeps intact the tool outputs within the newest this many tokens of the
	// window, and ShakeMinSavings is the fewest tokens a shake frees, else it falls through; 0
	// protects none and takes any saving. KeepRecentTokens is how much of the newest part a soft
	// compaction keeps word for word, less where the compaction size leaves no room, as Oh My Pi's
	// prepareCompaction caps it; 0 keeps none of what it covers.
	ShakeProtectTokens, ShakeMinSavings, KeepRecentTokens int
	// CostLimit is the most a turn's model calls may cost, in US dollars, before the driver ends
	// it with cost_limit; 0 sets none.
	CostLimit float64
	// MemoryBudget is the resident memory, in bytes, the driver's running turns may take with its
	// idle process (memory.go): it takes a session's lease only when the session's reservation
	// fits, and a session that does not wait in the log; 0 takes every session.
	MemoryBudget int64
	// MemoryBeside is the resident memory the rest of the process may hold beside the driver's own
	// idle allowance, which admission and the soft memory limit count with it: TogetherMemory where
	// one process also serves the gateway and the executor (legion-harness run), 0 for a driver
	// process of its own.
	MemoryBeside int64
	// MemoryLimit sets the process's soft memory limit, as runtime/debug.SetMemoryLimit does; the
	// legion-harness binary passes that, and nil sets none. With a MemoryBudget the driver keeps the
	// limit at the idle allowance and the turns it has reserved; with none it lifts the limit
	// (math.MaxInt64). A GOMEMLIMIT in the environment wins: the driver sets no limit.
	MemoryLimit func(int64) int64
	// GCPercent is the Go collector's percent the driver sets when it starts, with SetGCPercent, as
	// runtime/debug.SetGCPercent takes it: at least 1. The legion-harness binary passes
	// DefaultGCPercent and debug.SetGCPercent; a nil SetGCPercent sets none. A GOGC in the
	// environment wins: the driver sets none and says so, once.
	GCPercent    int
	SetGCPercent func(int) int
	// Stepped, when set, is called just before each Step the driver makes for a session, with the
	// state Step is given and the event, in order: the simulation records what its drivers fed.
	Stepped func(sid uuid.UUID, from core.State, e core.Event)
	Logger  *slog.Logger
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

	mu       sync.Mutex
	sessions map[uuid.UUID]*entry
	// memory reserves memory for each session in sessions; window is the largest context
	// window the deployment names, which a session is reserved for until its routes are known.
	memory memoryAdmission
	window int
	// left is each session this driver let go before the notices of all the commits its loop fed
	// came, with the seq it fed. Postgres sends each commit's notice once, in commit order, so a
	// notice at or below that seq names nothing new; the first at or past it, after which no
	// earlier one can come, or a redial, forgets the session. A loop that heard such a notice
	// before it left adds nothing, so left holds only notices still on their way.
	left    map[uuid.UUID]int64
	wg      sync.WaitGroup
	renewer renewer
	admit   admission
}

// entry's wake fields are protected by Driver.mu. The loop compares them with the events it
// actually fed, not the ones it or a model attempt just committed.
type entry struct {
	kick             chan struct{}
	leaving          bool
	again            bool
	notified, leftAt int64
	// heard is the newest seq a notice named for the session while this entry served it.
	heard int64
	force bool
	// reserved is the session's memory reservation (memory.go).
	reserved int64
}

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
	// A driver that stops after its lease ran out would act under a lease another driver can take.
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
	d := &Driver{cfg: cfg, live: noLive{}, publisher: noPublisher{}, sessions: map[uuid.UUID]*entry{}, left: map[uuid.UUID]int64{},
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
	// Last, so a driver that could not be made sets no limit and no GC percent.
	d.memory = newMemoryAdmission(cfg, cfg.Logger)
	setGCPercent(cfg, cfg.Logger)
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
	for {
		select {
		case <-ctx.Done():
			return nil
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

// notice serves the session a commit names. A session this driver does not serve, whose lease was
// live under another owner at the commit, is that owner's to serve: it hears the same notice, and
// Wake's sweep yields the session once its lease runs out, so this driver starts no loop for it.
// Nor does a notice of a commit this driver fed before it let the session go: its loop can read
// its own writes back and leave before their notices arrive.
func (d *Driver) notice(ctx context.Context, n sessionlog.Notice) {
	if n.Session == uuid.Nil {
		d.kickAll()
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if e := d.sessions[n.Session]; e != nil {
		e.heard = max(e.heard, n.Seq)
		if e.leaving {
			if n.Seq == 0 || n.Seq > e.leftAt {
				e.again = true
			}
			return
		}
		e.notify(n.Seq)
		return
	}
	if fed, ok := d.left[n.Session]; ok && n.Seq != 0 {
		if n.Seq >= fed {
			delete(d.left, n.Session)
		}
		if n.Seq <= fed {
			return
		}
	}
	if n.Owner != "" && n.Owner != d.cfg.Owner {
		// That owner serves the session; a waiting entry here would only resume it again later.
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

// startLocked starts sid's loop under a reservation of size. d.mu is held.
func (d *Driver) startLocked(ctx context.Context, sid uuid.UUID, size int64) {
	e := &entry{kick: make(chan struct{}, 1), reserved: size}
	d.sessions[sid] = e
	if d.cfg.Activity != nil {
		d.cfg.Activity(1)
	}
	d.wg.Add(1)
	go d.serve(ctx, sid, e)
}

// reserveLocked sets e's reservation to size, and starts the sessions waiting for room that then
// fit, unless ctx has ended. d.mu is held.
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

// Admission is how much of its MemoryBudget the driver has reserved, and how many sessions wait
// in the log for room.
func (d *Driver) Admission() (reserved, budget int64, waiting int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.memory.reserved, d.memory.budget, len(d.memory.waiting)
}

func (d *Driver) kickAll() {
	d.mu.Lock()
	defer d.mu.Unlock()
	// A redial lost the notices sent while Wake was down, those of the sessions in left included.
	clear(d.left)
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
			d.cfg.Logger.Error("driver: session stopped; its lease is released, and a notice or Wake's next sweep yields it again", "session", sid, "error", err)
		}
		d.mu.Lock()
		if e.again && ctx.Err() == nil {
			e.again, e.leaving = false, false
			d.mu.Unlock()
			continue
		}
		delete(d.sessions, sid)
		if e.leaving && e.heard < e.leftAt {
			d.left[sid] = e.leftAt
		}
		if d.cfg.Activity != nil {
			d.cfg.Activity(-1)
		}
		d.reserveLocked(ctx, e, 0)
		d.mu.Unlock()
		return
	}
}

// leave and notice share the lock so a new wake goes either to this loop or to its successor.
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
