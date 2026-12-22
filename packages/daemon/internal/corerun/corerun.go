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

// Core adapts one composed step's types and tables to the runner. The composed step needs the
// apply's transaction: it reads and writes project-wide state (the obligation table) that the
// per-subject state does not hold, under the project's lock, which the runner takes before the
// subject's.
type Core[S, E, F any] interface {
	// Name names the core in every row the runner keeps for it.
	Name() string
	// At is e at runner time at, the event the step is given, and the source time e carried, the
	// time its source saw it, which At replaces and the runner stores beside the runner time
	// (core_events.source_at).
	At(e E, at core.Time) (E, core.Time)
	// LockComposition takes, in tx, the lock of the project state subject's step shares, before the
	// runner locks subject, and answers the project's last runner time.
	LockComposition(ctx context.Context, tx pgx.Tx, subject string) (core.Time, error)
	// Load reads, in tx, the state of subject that e needs, from the core's own tables and kept. A
	// subject the core holds is refused with a *HeldSubject, and what Load wrote of the hold stands.
	// A Load of StateIn (Reading) steps no event and writes nothing: it reads a subject the core
	// holds as the record holds it, refuses it for no hold and writes no hold.
	Load(ctx context.Context, tx pgx.Tx, subject string, e E, kept Kept[F]) (S, error)
	// ComposedStep is the composed step: it applies event to before in tx, after the project lock
	// and the subject lock, and answers the next state and the effects the runner carries and keeps.
	ComposedStep(ctx context.Context, tx pgx.Tx, subject string, before S, event E) (S, []F, error)
	// SaveAt writes, in tx, the difference between was and next to the core's own tables, at the
	// apply's runner time at.
	SaveAt(ctx context.Context, tx pgx.Tx, subject string, at core.Time, was, next S) error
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
	// PointEvent turns point p, which the core asked for, into an event for its step, once the
	// runner holds the point's project and issue locks. A point whose obligation has ended answers
	// false: nothing is due.
	PointEvent(ctx context.Context, tx pgx.Tx, p Point) (E, bool, error)
	// OpenFact answers ctx carrying what the rules the daemon holds each whole apply to keep while
	// the apply loads, saves and carries, as the workflow engine holds the end of a step's run to a
	// whole fact (intake.Settler).
	OpenFact(ctx context.Context) context.Context
	// SettleFact decides those rules over what the apply left, in its transaction, after its last
	// carrier.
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

// readingKey marks the context of a Load that StateIn makes (Reading).
type readingKey struct{}

// Reading says whether ctx is that of a Load that StateIn makes: a read for a caller that needs the
// core's answer on the record as it stands, in a transaction that may be read-only (the state
// route's snapshot). Such a Load steps no event and writes nothing, so it reads a subject the core
// holds as the record holds it, with no refusal and no write of the hold; only the Load of an apply
// writes the hold and refuses the subject.
func Reading(ctx context.Context) bool {
	_, reading := ctx.Value(readingKey{}).(struct{})
	return reading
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
	// Held is the words of the hold of a subject the core does not step (HeldSubject), "" for an
	// apply that loaded its state: nothing applied, and the key is left unspent.
	Held string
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
