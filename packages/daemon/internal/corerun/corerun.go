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

// Pool is the database a Runner applies on: its transactions, and the gate of its facts
// (store.Pool.FactGate), which an apply outside a fact waits in, exclusive, before its transaction
// (store.TransactScoped). Nothing in this package calls FactGate: the method is here so that a pool
// with no fact gate cannot be handed to a runner (NewComposed, and workflowcore.Runner, take a
// Pool). store.TransactScoped finds the gate only at run time, and runs a pool without one
// ungated, so a runner on such a pool would hold a connection while it waits on the barrier,
// outside the gate's arrival order.
type Pool interface {
	store.TxPool
	FactGate(ctx context.Context, exclusive bool) (release func(), err error)
}

// Effect is what the runner reads of one effect the step emitted.
type Effect struct {
	ID        core.EffectID
	Kind      string
	Auxiliary bool
	Carry     bool
	Keep      bool
	Ends      core.EffectID
}

// Kept is what the runner keeps of one subject beside the core's own tables.
type Kept[F any] struct {
	Now     core.Time
	Minted  core.EffectID
	Effects []F
}

// Core adapts one composed step's types and tables to the runner. The composed step needs the
// apply's transaction: it reads and writes project-wide state (the obligation table) that the
// per-subject state does not hold, under the project's lock, which the runner takes before the
// subject's.
type Core[S, E, F any] interface {
	Name() string
	At(e E, at core.Time) (E, core.Time)
	LockComposition(ctx context.Context, tx pgx.Tx, subject string) (core.Time, error)
	Load(ctx context.Context, tx pgx.Tx, subject string, e E, kept Kept[F]) (S, error)
	ComposedStep(ctx context.Context, tx pgx.Tx, subject string, before S, event E) (S, []F, error)
	SaveAt(ctx context.Context, tx pgx.Tx, subject string, at core.Time, was, next S) error
	Minted(s S) core.EffectID
	Spent(e E, was, next S) bool
	Effect(f F) Effect
	Names(e E) core.EffectID
	Carry(ctx context.Context, tx pgx.Tx, subject string, at core.Time, f F) error
	PointEvent(ctx context.Context, tx pgx.Tx, p Point) (E, bool, error)
	OpenFact(ctx context.Context) context.Context
	SettleFact(ctx context.Context, tx pgx.Tx) error
}

// Point is one point of an obligation the core asked for, as the outbox row that carries it holds
// it whole (record.CorePoint, which the outbox's core-point lane runs at the point's time): the
// Dispatch project whose obligation table holds the obligation, the issue the point is of, the id
// of the effect that asked it, the point's identity in its project, its runner time, the obligation
// (Kind, Subject, Episode), and which of its points it is.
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

// ErrPointHeld is DeliverPoint's refusal of a point of a subject the core holds (HeldSubject): the
// outbox runs it again on its backoff, and it is applied once the hold has ended.
var ErrPointHeld = errors.New("the point's subject is held, and the core steps none of its events")

// ErrSubjectHeld is the error of an apply whose load the core refused because it holds the subject
// (HeldSubject): nothing applied, the key is unspent, and Result.Held carries the hold's words. A
// caller of ApplyIn answers it rather than reading Result.Held as a success, so no work is finished
// on an apply that did nothing (workflowcore's Events); a caller that may go on reads it with
// errors.Is and says, where it does, why nothing of its event is lost.
var ErrSubjectHeld = errors.New("the core holds the subject of the event and applied nothing")

// HeldSubject is a Load's refusal of a subject the core holds and steps no event of (Core.Load):
// what the load wrote stands, and Words say why it is held and what ends the hold. The apply
// answers Result.Held with them.
type HeldSubject struct {
	Words string
}

func (h *HeldSubject) Error() string {
	return "the core holds its subject and steps none of its events: " + h.Words
}

// Result is what one apply answers.
type Result[F any] struct {
	At      core.Time
	Effects []F
	Repeat  bool
	Spent   bool
	Held    string
}

// Clock is the narrowing of clock.Clock the runner reads.
type Clock interface {
	Now() time.Time
}

// Runner applies the events of one composed step.
type Runner[S, E, F any] struct {
	pool  Pool
	core  Core[S, E, F]
	clock Clock
}

// NewComposed is a runner of c's composed step on pool, reading time from clock.Real.
func NewComposed[S, E, F any](pool Pool, c Core[S, E, F]) *Runner[S, E, F] {
	return &Runner[S, E, F]{pool: pool, core: c, clock: clock.Real()}
}

// WithClock is r reading time from c.
func (r *Runner[S, E, F]) WithClock(c Clock) *Runner[S, E, F] {
	r.clock = c
	return r
}
