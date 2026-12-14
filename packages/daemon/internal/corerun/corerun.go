package corerun

import (
	"context"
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
	// Carry: Core.Carry hands the effect to its durable queue in the apply's transaction.
	Carry bool
	// Keep: the runner stores the effect until an event naming its id is applied.
	Keep bool
	// Due is the runner time a kept deadline is delivered at; 0 for an effect that is no deadline.
	Due core.Time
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
	// At is e at runner time at.
	At(e E, at core.Time) E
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
	// Names is the id of the kept effect e reports on (a result, a deadline's delivery), or 0.
	Names(e E) core.EffectID
	// Deliver is the event that delivers kept deadline f, carrying its due time.
	Deliver(f F) E
	// Carry hands f to its durable queue in tx, the apply's own transaction, at the apply's time.
	Carry(ctx context.Context, tx pgx.Tx, subject string, at core.Time, f F) error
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
	pool  store.TxPool
	step  Step[S, E, F]
	core  Core[S, E, F]
	clock Clock
}

// New is a runner of step through c on pool, reading time from clock.Real.
func New[S, E, F any](pool store.TxPool, step Step[S, E, F], c Core[S, E, F]) *Runner[S, E, F] {
	return &Runner[S, E, F]{pool: pool, step: step, core: c, clock: clock.Real()}
}

// WithClock is r reading time from c.
func (r *Runner[S, E, F]) WithClock(c Clock) *Runner[S, E, F] {
	r.clock = c
	return r
}
