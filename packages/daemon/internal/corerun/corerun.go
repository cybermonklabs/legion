package corerun

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Step is the composed step, the one pure function a Runner calls.
type Step[S, E, F any] func(S, E) (S, []F)

// Effect is what the runner reads of one effect the step emitted.
type Effect struct {
	ID   core.EffectID
	Kind string
	// Auxiliary identifies an effect minted by another part of a composed
	// step, whose sequence is persisted in that part's project state.
	Auxiliary bool
	// Carry: Core.Carry hands the effect to its durable queue in the apply's transaction.
	Carry bool
	// Keep: the runner stores the effect until an event naming its id is applied.
	Keep bool
	// Ends is the kept effect this effect settles, whose row the apply deletes; 0 for none.
	Ends core.EffectID
}

// Kept is what the runner keeps of one subject beside the core's own tables.
type Kept[F any] struct {
	// Now is the runner time of the subject's last apply; 0 before its first.
	Now core.Time
	// Minted is the last effect id the subject's state minted; 0 before its first.
	Minted core.EffectID
	// Effects are the effects kept for an event that names them, by id.
	Effects []F
}

// Core adapts one composed step's types and tables to the runner.
type Core[S, E, F any] interface {
	// Name names the core in every row the runner keeps for it.
	Name() string
	// At is e at runner time at, the event the step is given, and the source time e carried, the
	// time its source saw it, which At replaces and the runner stores beside the runner time
	// (core_events.source_at).
	At(e E, at core.Time) (E, core.Time)
	// Load reads, in tx, the state of subject that e needs, from the core's own tables and kept.
	Load(ctx context.Context, tx pgx.Tx, subject string, e E, kept Kept[F]) (S, error)
	// Save writes, in tx, the difference between was and next to the core's own tables.
	Save(ctx context.Context, tx pgx.Tx, subject string, was, next S) error
	// Minted is the last effect id s minted.
	Minted(s S) core.EffectID
	// Spent says whether e, applied to was giving next, spends its key; an unspent key applies again.
	Spent(e E, was, next S) bool
	// Effect is what the runner reads of f.
	Effect(f F) Effect
	// Names is the id of the kept effect e reports on (a result), or 0.
	Names(e E) core.EffectID
	// Carry hands f to its durable queue in tx, the apply's own transaction, at the apply's time.
	Carry(ctx context.Context, tx pgx.Tx, subject string, at core.Time, f F) error
}

// ProjectLocker serializes shared project state before an individual subject
// is locked, returning the project's last runner time.
type ProjectLocker interface {
	LockComposition(context.Context, pgx.Tx, string) (core.Time, error)
}

// TimedSaver stores project state with the exact monotone time of this apply.
type TimedSaver[S any] interface {
	SaveAt(context.Context, pgx.Tx, string, core.Time, S, S) error
}

// PointSource turns a point a composed core asked for into an event for its composed step, once the
// runner holds the point's project and issue locks. A point whose obligation has ended answers
// false: nothing is due.
type PointSource[E any] interface {
	PointEvent(ctx context.Context, tx pgx.Tx, p Point) (E, bool, error)
}

// Point is one point of an obligation a composed core that is a PointSource asked for, as the
// outbox row that carries it holds it whole (record.CorePoint, which the outbox's core-point lane
// runs at the point's time): the Dispatch project whose obligation table holds the obligation, the
// issue the point is of, the id of the effect that asked it, the point's identity in its project,
// its runner time, the obligation (Kind, Subject, Episode), and which of its points it is.
type Point struct {
	Project string
	Issue   string
	ID      core.EffectID
	Due     core.Time
	Kind    string
	Subject string
	Episode int64
	Point   string
}

// ErrPointNotYetDue is DeliverPoint's refusal of a point whose runner time the runner's time has
// not reached: the outbox runs it again on its backoff, and it is never finished undelivered.
var ErrPointNotYetDue = errors.New("the point is not yet due at the runner's time")

// ComposedStepper is a Core whose step needs the apply's transaction: it reads and writes
// project-wide state (the obligation table) the per-subject state does not hold. The runner calls
// it instead of the pure Step, after the project lock and the subject lock, and carries the
// per-subject effects it returns through Carry as usual.
type ComposedStepper[S, E, F any] interface {
	ComposedStep(ctx context.Context, tx pgx.Tx, subject string, before S, event E) (S, []F, error)
}

// Settler is a Core that other rules of the daemon hold to each whole apply, as the workflow engine
// holds the end of a step's run to a whole fact (intake.Settler): OpenFact answers ctx carrying what
// those rules keep while the apply loads, saves and carries, and SettleFact decides them over what
// the apply left, in its transaction, after its last carrier.
type Settler interface {
	OpenFact(ctx context.Context) context.Context
	SettleFact(ctx context.Context, tx pgx.Tx) error
}

// Result is what one apply answers.
type Result[F any] struct {
	// At is the runner time the event applied at.
	At core.Time
	// Effects are the effects the apply emitted, in order.
	Effects []F
	// Repeat: the key was spent by an earlier apply, which At and Effects are of; nothing applied.
	Repeat bool
	// Spent: the apply spent its key (Core.Spent), so the same event is answered Repeat from now on.
	Spent bool
}

// Clock is the narrowing of clock.Clock the runner reads.
type Clock interface {
	Now() time.Time
}

// Runner applies the events of one composed step.
type Runner[S, E, F any] struct {
	pool     store.TxPool
	step     Step[S, E, F]
	core     Core[S, E, F]
	composed ComposedStepper[S, E, F]
	clock    Clock
	// owns is the subjects the runner holds (Owning); nil holds every subject.
	owns func(subject string) bool
	// applied is called after each apply of the runner commits (OnApplied); nil calls nothing.
	applied func()
}

// New is a runner of step through c on pool, reading time from clock.Real.
func New[S, E, F any](pool store.TxPool, step Step[S, E, F], c Core[S, E, F]) *Runner[S, E, F] {
	return &Runner[S, E, F]{pool: pool, step: step, core: c, clock: clock.Real()}
}

// NewComposed is a runner whose core drives a transaction-aware composed step (ComposedStepper);
// its pure-step field stays nil, so the core passed must be a ComposedStepper.
func NewComposed[S, E, F any](pool store.TxPool, c Core[S, E, F], step ComposedStepper[S, E, F]) *Runner[S, E, F] {
	return &Runner[S, E, F]{core: c, pool: pool, composed: step, clock: clock.Real()}
}

// WithClock is r reading time from c.
func (r *Runner[S, E, F]) WithClock(c Clock) *Runner[S, E, F] {
	r.clock = c
	return r
}

// Owning is r holding only the subjects owns holds: Subjects answers only those, and Sweep delivers
// only what is due of them. Every project's daemon on a database shares the runner's tables, and
// each restarts and sweeps only its own project's subjects. Apply names its subject, and is not
// held to owns.
func (r *Runner[S, E, F]) Owning(owns func(subject string) bool) *Runner[S, E, F] {
	r.owns = owns
	return r
}

// owned says whether r holds subject (Owning).
func (r *Runner[S, E, F]) owned(subject string) bool {
	return r.owns == nil || r.owns(subject)
}

// OnApplied is r calling applied after each of its applies commits, the delivery of a deadline or
// of a point included, since an apply can keep a deadline or schedule a point earlier than any
// before it: the daemon re-arms its timer at the next due time then (NextDue, internal/daemon's
// workflowRuntime.wakeAtCorePoints). applied runs once the transaction has committed, so what it
// reads includes the apply, and it must not block.
func (r *Runner[S, E, F]) OnApplied(applied func()) *Runner[S, E, F] {
	r.applied = applied
	return r
}
