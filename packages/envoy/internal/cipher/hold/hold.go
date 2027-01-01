package hold

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/metrics"
)

var errHeld = errors.New("hold: Dispatch holds this person's credentials until they sign in again")

var errUncheckable = errors.New("hold: whether Dispatch holds this person cannot be read")

var errDeadlinePassed = errors.New("hold: the answer that the person is not held has passed its deadline")

const askTimeout = 3 * time.Second

const readReserve = 900 * time.Millisecond

const DecisionBudget = askTimeout + readReserve

const AskTimeout = askTimeout

const ReadReserve = readReserve

var errNoTimeToAsk = errors.New("hold: the caller had no time left to ask Dispatch")

var errAdmissionAskBudget = errors.New("hold: the request ran out of time to check the person's hold")

type checkMode uint8

const (
	waitingCheck checkMode = iota
	admissionCheck
	natsCheck
)

const logEvery = time.Minute

const maxRemembered = 4096

// StandingReader supplies the live and saved standing used by the gate.
type StandingReader interface {
	PersonWaitingForAsk(context.Context, string, clock.Clock, time.Duration) (projectaccess.PersonAnswer, error)
	PersonStartingAsk(context.Context, string, clock.Clock, time.Duration) (projectaccess.PersonAnswer, error)
	KeptHold(context.Context, string) (projectaccess.KeptStanding, bool, error)
	NotHeldDeadline(time.Time, time.Time) projectaccess.DeadlineState
}

// LossRecorder takes one batch of access-loss notes, including any hold marks.
type LossRecorder interface {
	EndLost(context.Context, []wire.AccessLoss) error
}

// Source joins a standing reader to the receiver for notes from the same authority.
type Source interface {
	StandingReader
	LossRecorder
}

type dispatchSource struct {
	StandingReader
	LossRecorder
}

// NewDispatchSource lets the shared Dispatch client read and save hold standing
// and takes Dispatch's notes into the broker's store.
func NewDispatchSource(client *projectaccess.Client, receiver LossRecorder) Source {
	client.UseDispatchHoldStanding()
	return dispatchSource{StandingReader: client, LossRecorder: receiver}
}

type Config struct {
	Access      StandingReader
	Log         *slog.Logger
	Metrics     *metrics.Registry
	Now         func() time.Time
	Clock       clock.Clock
	TimingScale clock.DurationScale
	// AskTimeout overrides the default wait for a test that exercises a later deadline.
	AskTimeout time.Duration
}

type Gate struct {
	access      StandingReader
	log         *slog.Logger
	unchecked   *metrics.Counter
	now         func() time.Time
	clock       clock.Clock
	askTimeout  time.Duration
	readReserve time.Duration

	mu               sync.Mutex
	warned           map[string]time.Time
	refusalLogged    time.Time
	noKindTimeLogged time.Time
	noHeldLogged     time.Time
}

func New(cfg Config) *Gate {
	g := &Gate{
		access:      cfg.Access,
		log:         cfg.Log,
		now:         cfg.Now,
		clock:       cfg.Clock,
		askTimeout:  cfg.AskTimeout,
		readReserve: cfg.TimingScale.Duration(readReserve),
		warned:      map[string]time.Time{},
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
		g.askTimeout = cfg.TimingScale.Duration(askTimeout)
	}
	if cfg.Metrics != nil {
		g.unchecked = cfg.Metrics.NewCounter("broker_hold_unchecked_total",
			"Checks of a person the broker served while Dispatch could not be asked whether it holds them, at most one a minute per person, by the last answer Dispatch gave for them: not_held or none.")
	}
	return g
}

func (g *Gate) checkUntil(ctx context.Context, person string, mode checkMode, pendingUntil *time.Time) (time.Time, error) {
	if g == nil {
		return time.Time{}, nil
	}
	person = record.CanonicalLogin(person)
	if person == "" {
		return time.Time{}, errors.New("hold: a person's hold is checked, and none was named")
	}
	var callerCutoff time.Time
	if deadline, ok := ctx.Deadline(); ok {
		callerCutoff = deadline.Add(-g.readReserve)
	}
	var answer projectaccess.PersonAnswer
	var err error
	if !callerCutoff.IsZero() && !callerCutoff.After(g.clock.Now()) {
		if mode == natsCheck {
			answer, err = g.access.PersonStartingAsk(ctx, person, g.clock, g.askTimeout)
		} else {
			answer, err = g.access.PersonWaitingForAsk(projectaccess.CachedOnly(ctx), person, g.clock, g.askTimeout)
		}
		if _, pending := err.(*projectaccess.PendingPersonAsk); !pending && errors.Is(err, projectaccess.ErrNotCached) {
			err = errNoTimeToAsk
		}
	} else if !callerCutoff.IsZero() {
		askCtx, cancel := g.clock.WithDeadline(ctx, callerCutoff)
		answer, err = g.access.PersonWaitingForAsk(askCtx, person, g.clock, g.askTimeout)
		cancel()
	} else {
		answer, err = g.access.PersonWaitingForAsk(ctx, person, g.clock, g.askTimeout)
	}
	switch {
	case err == nil:
		return g.answered(person, answer)
	case errors.Is(err, dispatchread.ErrBrokerRefused):
		g.logRefusal(person, err)
		return time.Time{}, fmt.Errorf("%w: %s: %w", errUncheckable, person, err)
	case errors.Is(err, projectaccess.ErrNoHeldField):
		g.logNoHeld(person, err)
	}
	until, err := g.unasked(ctx, person, err, mode, pendingUntil)
	if err != nil || answer.NotHeldUntil.IsZero() {
		return until, err
	}
	legacy, err := g.notHeld(person, answer.NotHeldUntil, answer.AsOf)
	if err != nil || until.IsZero() || legacy.Before(until) {
		return legacy, err
	}
	return until, nil
}

func (g *Gate) notHeld(person string, until, asOf time.Time) (time.Time, error) {
	if g.access.NotHeldDeadline(until, asOf) == projectaccess.DeadlinePassed {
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

func (g *Gate) unasked(ctx context.Context, person string, cause error, mode checkMode, pendingUntil *time.Time) (time.Time, error) {
	kept, found, readErr := g.access.KeptHold(ctx, person)
	switch {
	case kept.Unkept != nil:
		return time.Time{}, heldUnwritten(person, errors.Join(kept.Unkept, fmt.Errorf("Dispatch could not be asked: %w", cause)))
	case readErr != nil:
		return time.Time{}, fmt.Errorf("%w: %s: Dispatch could not be asked (%w), and its last answer could not be read: %w", errUncheckable, person, cause, readErr)
	case found && kept.Held:
		return time.Time{}, fmt.Errorf("%w: %s, by Dispatch's last answer, as of %s", errHeld, person, kept.AsOf.UTC().Format(time.RFC3339Nano))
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
	pending, asking := cause.(*projectaccess.PendingPersonAsk)
	if mode == admissionCheck && (cause == errNoTimeToAsk || asking) {
		return time.Time{}, errAdmissionAskBudget
	}
	if pendingUntil != nil && asking && pending.Until.After(g.clock.Now()) {
		*pendingUntil = pending.Until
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
	message := "broker: Dispatch answered a person's member kind but could not read whether it holds their credentials; answering each person from the last hold answer kept for them"
	stamp := &g.noHeldLogged
	if errors.Is(err, projectaccess.ErrNoMemberKindTime) {
		message = "broker: Dispatch's person answer carries no member_kind_as_of, as a Dispatch older than this broker sends; answering each person from the last hold answer kept for them"
		stamp = &g.noKindTimeLogged
	}
	g.mu.Lock()
	due := g.due(stamp, now)
	g.mu.Unlock()
	if due {
		g.log.Warn(message, "person", person, "error", err)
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
