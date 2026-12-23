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

type Pool interface {
	store.TxPool
	FactGate(ctx context.Context, exclusive bool) (release func(), err error)
}

type Effect struct {
	ID        core.EffectID
	Kind      string
	Auxiliary bool
	Carry     bool
	Keep      bool
	Ends      core.EffectID
}

type Kept[F any] struct {
	Now     core.Time
	Minted  core.EffectID
	Effects []F
}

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

var ErrPointNotYetDue = errors.New("the point is not yet due at the runner's time")

var ErrPointHeld = errors.New("the point's subject is held, and the core steps none of its events")

var ErrSubjectHeld = errors.New("the core holds the subject of the event and applied nothing")

type HeldSubject struct {
	Words string
}

func (h *HeldSubject) Error() string {
	return "the core holds its subject and steps none of its events: " + h.Words
}

type Result[F any] struct {
	At      core.Time
	Effects []F
	Repeat  bool
	Spent   bool
	Held    string
	Judged  bool
}

type Clock interface {
	Now() time.Time
}

type Runner[S, E, F any] struct {
	pool  Pool
	core  Core[S, E, F]
	clock Clock
}

func NewComposed[S, E, F any](pool Pool, c Core[S, E, F]) *Runner[S, E, F] {
	return &Runner[S, E, F]{pool: pool, core: c, clock: clock.Real()}
}

func (r *Runner[S, E, F]) WithClock(c Clock) *Runner[S, E, F] {
	r.clock = c
	return r
}
