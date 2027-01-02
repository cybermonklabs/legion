package hold

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/metrics"
)

var errHeld = errors.New("hold: Dispatch holds this person's credentials until they sign in again")

var errUncheckable = errors.New("hold: whether Dispatch holds this person cannot be read")

var errDeadlinePassed = errors.New("hold: the answer that the person is not held has passed its deadline")

var (
	errNoDeadline = errors.New("hold: the answer that the person is not held names no deadline, which this broker requires")
	errNoAnswer   = errors.New("hold: no answer is kept for the person, which this broker requires while Dispatch cannot be asked")
)

const askTimeout = 3 * time.Second

const readReserve = 900 * time.Millisecond

var errNoTimeToAsk = errors.New("hold: the caller had no time left to ask Dispatch")

const logEvery = time.Minute

const maxRemembered = 4096

// Access is what a gate asks: Dispatch's answer of a person, and the hold kept from an earlier one.
type Access interface {
	Person(ctx context.Context, person string) (projectaccess.PersonAnswer, error)
	KeptHold(ctx context.Context, person string) (standing projectaccess.KeptStanding, found bool, err error)
}

type Config struct {
	Access          Access
	Log             *slog.Logger
	Metrics         *metrics.Registry
	Now             func() time.Time
	Clock           clock.Clock
	RequireDeadline bool
	// AskTimeout replaces askTimeout when positive, for a test of a bound behind the ask that must
	// not wait the ask out; no deployment sets it.
	AskTimeout time.Duration
}

type gateAccess struct {
	Access
	RequireDeadline bool
}

type Gate struct {
	access     gateAccess
	log        *slog.Logger
	unchecked  *metrics.Counter
	now        func() time.Time
	clock      clock.Clock
	askTimeout time.Duration

	mu            sync.Mutex
	warned        map[string]time.Time
	refusalLogged time.Time
	noHeldLogged  time.Time
}

func New(cfg Config) *Gate {
	requireDeadline := cfg.RequireDeadline
	if client, ok := cfg.Access.(*projectaccess.Client); ok && client != nil {
		requireDeadline = requireDeadline || client.RequireDeadline
	}
	g := &Gate{
		access: gateAccess{Access: cfg.Access, RequireDeadline: requireDeadline},
		log:    cfg.Log, now: cfg.Now, clock: cfg.Clock, askTimeout: cfg.AskTimeout,
		warned: map[string]time.Time{},
	}
	if g.log == nil {
		g.log = slog.Default()
	}
	if g.now == nil {
		g.now = time.Now
	}
	if g.clock == nil {
		g.clock = clock.Real()
	}
	if g.askTimeout <= 0 {
		g.askTimeout = askTimeout
	}
	if cfg.Metrics != nil {
		g.unchecked = cfg.Metrics.NewCounter("broker_hold_unchecked_total",
			"Checks of a person the broker served while Dispatch could not be asked whether it holds them, at most one a minute per person, by the last answer Dispatch gave for them: not_held or none.")
	}
	return g
}

func (g *Gate) checkUntil(ctx context.Context, person string) (time.Time, error) {
	if g == nil {
		return time.Time{}, nil
	}
	person = record.CanonicalLogin(person)
	if person == "" {
		return time.Time{}, errors.New("hold: a person's hold is checked, and none was named")
	}
	bound := g.askTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if left := deadline.Sub(g.clock.Now()) - readReserve; left < bound {
			bound = left
		}
	}
	if bound <= 0 {
		answer, err := g.access.Person(projectaccess.CachedOnly(ctx), person)
		switch {
		case err == nil:
			return g.answered(person, answer)
		case errors.Is(err, accesscount.ErrUnread):
			return time.Time{}, fmt.Errorf("%w: %s: %w", errUncheckable, person, err)
		case errors.Is(err, projectaccess.ErrNoHeldField):
			g.logNoHeld(person, err)
			return g.unasked(ctx, person, err)
		}
		return g.unasked(ctx, person, errNoTimeToAsk)
	}
	askCtx, cancel := g.clock.WithTimeout(ctx, bound)
	answer, err := g.access.Person(askCtx, person)
	cancel()
	switch {
	case err == nil:
		return g.answered(person, answer)
	case errors.Is(err, accesscount.ErrUnread):
		return time.Time{}, fmt.Errorf("%w: %s: %w", errUncheckable, person, err)
	case errors.Is(err, dispatchread.ErrBrokerRefused):
		g.logRefusal(person, err)
		return time.Time{}, fmt.Errorf("%w: %s: %w", errUncheckable, person, err)
	case errors.Is(err, projectaccess.ErrNoHeldField):
		g.logNoHeld(person, err)
	}
	return g.unasked(ctx, person, err)
}

func (g *Gate) notHeld(person string, until, asOf time.Time) (time.Time, error) {
	switch {
	case until.IsZero() && g.access.RequireDeadline:
		return time.Time{}, fmt.Errorf("%w: %s: %w", errUncheckable, person, errNoDeadline)
	case !until.IsZero() && (until.Equal(asOf) || !until.After(g.now())):
		return time.Time{}, fmt.Errorf("%w: %s: %w, %s", errUncheckable, person, errDeadlinePassed, until.UTC().Format(time.RFC3339Nano))
	}
	return until, nil
}

func (g *Gate) answered(person string, answer projectaccess.PersonAnswer) (time.Time, error) {
	if !answer.Held {
		return g.notHeld(person, answer.NotHeldUntil, answer.AsOf)
	}
	if answer.Unkept != nil {
		return time.Time{}, heldUnwritten(person, answer.Unkept)
	}
	return time.Time{}, fmt.Errorf("%w: %s", errHeld, person)
}

func (g *Gate) unasked(ctx context.Context, person string, cause error) (time.Time, error) {
	kept, found, readErr := g.access.KeptHold(ctx, person)
	switch {
	case kept.Unkept != nil:
		return time.Time{}, heldUnwritten(person, errors.Join(kept.Unkept, fmt.Errorf("Dispatch could not be asked: %w", cause)))
	case readErr != nil:
		return time.Time{}, fmt.Errorf("%w: %s: Dispatch could not be asked (%w), and its last answer could not be read: %w", errUncheckable, person, cause, readErr)
	case found && kept.Held:
		return time.Time{}, fmt.Errorf("%w: %s, by Dispatch's last answer, as of %s", errHeld, person, kept.AsOf.UTC().Format(time.RFC3339Nano))
	case !found && g.access.RequireDeadline:
		return time.Time{}, fmt.Errorf("%w: %s: Dispatch could not be asked (%w): %w", errUncheckable, person, cause, errNoAnswer)
	}
	var until time.Time
	if found && kept.NotHeldUntil != nil {
		until = *kept.NotHeldUntil
	}
	if found {
		var err error
		if until, err = g.notHeld(person, until, kept.AsOf); err != nil {
			return time.Time{}, fmt.Errorf("%w, by Dispatch's last answer while it could not be asked (%w)", err, cause)
		}
	}
	if errors.Is(cause, projectaccess.ErrNoHeldField) {
		return until, nil
	}
	lastAnswer := "none"
	if found {
		lastAnswer = "not_held"
	}
	now := g.now()
	g.mu.Lock()
	last := g.warned[person]
	due := g.due(&last, now)
	if due {
		g.sweepLocked(now)
		g.warned[person] = last
	}
	g.mu.Unlock()
	if due {
		g.log.Warn("broker: Dispatch could not be asked whether a person is held; serving on its last answer",
			"person", person, "last_answer", lastAnswer, "error", cause)
		g.unchecked.Inc([2]string{"last_answer", lastAnswer})
	}
	return until, nil
}

func (g *Gate) logRefusal(person string, err error) {
	now := g.now()
	g.mu.Lock()
	due := g.due(&g.refusalLogged, now)
	g.mu.Unlock()
	if due {
		g.log.Error("broker: Dispatch refused the broker's own account, so whether a person is held cannot be read",
			"person", person, "error", err)
	}
}

func (g *Gate) logNoHeld(person string, err error) {
	now := g.now()
	g.mu.Lock()
	due := g.due(&g.noHeldLogged, now)
	g.mu.Unlock()
	if due {
		g.log.Warn("broker: Dispatch answers no held, as a Dispatch older than the hold does; serving each person on the last answer Dispatch gave for them",
			"person", person, "error", err)
	}
}

func (g *Gate) due(last *time.Time, now time.Time) bool {
	if !last.IsZero() && now.Sub(*last) < logEvery {
		return false
	}
	*last = now
	return true
}

func heldUnwritten(person string, cause error) error {
	return errors.Join(
		fmt.Errorf("%w: %s: Dispatch's answer that holds them could not be kept: %w", errUncheckable, person, cause),
		fmt.Errorf("%w: %s", errHeld, person))
}

func (g *Gate) sweepLocked(now time.Time) {
	if len(g.warned) < maxRemembered {
		return
	}
	for person, at := range g.warned {
		if now.Sub(at) >= logEvery {
			delete(g.warned, person)
		}
	}
}
