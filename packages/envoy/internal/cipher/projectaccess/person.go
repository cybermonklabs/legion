package projectaccess

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

const failureTTL = 2 * time.Second

var errPersonAskCutoff = errors.New("projectaccess: the Dispatch person question reached its cutoff")

func (c *Client) failureTTL() time.Duration {
	if c.FailureTTL > 0 {
		return c.holdTimingScale.Duration(c.FailureTTL)
	}
	return c.holdTimingScale.Duration(failureTTL)
}

func (c *Client) personTTL() time.Duration {
	return c.holdTimingScale.Duration(CacheTTL)
}

type cachedPerson struct {
	kind            string
	kindAsOf        time.Time
	held            *bool
	asOf            time.Time
	until           time.Time
	at              time.Time
	counts          accesscount.Counts
	pendingHoldSave bool
}

// personUse is what one reader takes from a person's answer: how long an answer is young and
// whether it refuses the person what the reader asks for.
type personUse struct {
	keep    func(cachedPerson) time.Duration
	refuses func(cachedPerson) bool
}

type failedRead struct {
	err error
	at  time.Time
}

type personFlight struct {
	done           chan struct{}
	startedAt      time.Time
	answer         cachedPerson
	err            error
	observedAnswer cachedPerson
}

type cachedOnlyKey struct{}

var ErrNotCached = errors.New("projectaccess: no young answer is cached")

func CachedOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, cachedOnlyKey{}, true)
}

func cachedOnly(ctx context.Context) bool {
	marked, _ := ctx.Value(cachedOnlyKey{}).(bool)
	return marked
}

func (c *Client) MemberKind(ctx context.Context, person string) (string, error) {
	person = record.CanonicalLogin(person)
	if person == "" {
		return "", errors.New("projectaccess: a member kind is asked of a person, and none was named")
	}
	answer, err := c.personAnswer(ctx, person, personUse{
		keep: func(cached cachedPerson) time.Duration {
			if !knownKind(cached.kind) {
				return c.failureTTL()
			}
			return c.personTTL()
		},
		refuses: func(answer cachedPerson) bool { return answer.kind == MemberRestricted },
	}, nil)
	if err == nil && !knownKind(answer.kind) {
		err = fmt.Errorf("%w: %q for %s", ErrUnknownMemberKind, answer.kind, person)
	}
	switch {
	case err == nil:
		return answer.kind, nil
	case c.kept != nil:
		return c.keptKind(ctx, person, err)
	}
	return "", err
}

func knownKind(kind string) bool {
	switch kind {
	case MemberFull, MemberRestricted, MemberNone:
		return true
	}
	return false
}

type PersonAnswer struct {
	MemberKind   string
	Held         bool
	AsOf         time.Time
	NotHeldUntil time.Time
	AskedAt      time.Time
	Unkept       error
}

func (c *Client) Person(ctx context.Context, person string) (PersonAnswer, error) {
	return c.person(ctx, person, nil)
}

type personFlightBudget struct {
	clock            clock.Clock
	age              time.Duration
	startOnCacheMiss bool
}

type PendingPersonAsk struct {
	Until time.Time
	cause error
}

func (p *PendingPersonAsk) Error() string { return p.cause.Error() }
func (p *PendingPersonAsk) Unwrap() error { return p.cause }

func (b *personFlightBudget) deadline(age time.Duration) time.Time {
	if b == nil || age >= b.age {
		return time.Time{}
	}
	return b.clock.Now().Add(b.age - age)
}

func pendingPersonAsk(until time.Time, err error) error {
	if until.IsZero() {
		return err
	}
	return &PendingPersonAsk{Until: until, cause: err}
}

func personAskExpired(person string, limit time.Duration) error {
	return fmt.Errorf("%w: dispatch has been asked about %s for over %s with no answer", errStillAsking, person, limit)
}

func (c *Client) PersonWaitingForAsk(ctx context.Context, person string, cclock clock.Clock, maxAge time.Duration) (PersonAnswer, error) {
	return c.person(ctx, person, &personFlightBudget{clock: cclock, age: maxAge})
}

func (c *Client) PersonStartingAsk(ctx context.Context, person string, cclock clock.Clock, maxAge time.Duration) (PersonAnswer, error) {
	return c.person(CachedOnly(ctx), person, &personFlightBudget{clock: cclock, age: maxAge, startOnCacheMiss: true})
}

func (c *Client) person(ctx context.Context, person string, budget *personFlightBudget) (PersonAnswer, error) {
	person = record.CanonicalLogin(person)
	if person == "" {
		return PersonAnswer{}, errors.New("projectaccess: a person's answer is asked of a person, and none was named")
	}
	answer, err := c.personAnswer(ctx, person, personUse{
		keep:    func(cachedPerson) time.Duration { return c.personTTL() },
		refuses: func(answer cachedPerson) bool { return answer.held != nil && *answer.held },
	}, budget)
	switch {
	case err != nil:
		return PersonAnswer{}, err
	case answer.kindAsOf.IsZero():
		var legacy PersonAnswer
		if !answer.until.IsZero() && answer.held != nil && !*answer.held && !answer.asOf.IsZero() {
			legacy.AsOf, legacy.NotHeldUntil = answer.asOf, answer.until
		}
		return legacy, fmt.Errorf("%w: %w: %s", ErrNoHeldField, ErrNoMemberKindTime, person)
	case answer.held == nil:
		return PersonAnswer{}, fmt.Errorf("%w: %s", ErrNoHeldField, person)
	case answer.asOf.IsZero():
		return PersonAnswer{}, fmt.Errorf("projectaccess: dispatch's answer for %s names held and no as_of", person)
	}
	read := PersonAnswer{MemberKind: answer.kind, Held: *answer.held, AsOf: answer.asOf, NotHeldUntil: answer.until, AskedAt: answer.at}
	if answer.pendingHoldSave {
		read.Unkept = errNotKeptYet
	} else if read.Held {
		read.Unkept = c.keepHeldAgain(ctx, person)
	}
	return read, nil
}

func (c *Client) personAnswer(ctx context.Context, person string, use personUse, budget *personFlightBudget) (cachedPerson, error) {
	ctx = Expect(ctx, person)
	basis := c.basisOf(ctx, accesscount.Person(person))
	if isAskedNow(ctx) {
		if budget != nil && cachedOnly(ctx) {
			c.mu.Lock()
			failed, ok := c.failures[person]
			known := ok && c.now().Sub(failed.at) < c.failureTTL()
			c.mu.Unlock()
			if known {
				return cachedPerson{}, failed.err
			}
			return cachedPerson{}, fmt.Errorf("%w: fresh read of %s", ErrNotCached, person)
		}
		until := budget.deadline(0)
		if !until.IsZero() {
			var cancel context.CancelFunc
			ctx, cancel = budget.clock.WithDeadlineCause(ctx, until, errPersonAskCutoff)
			defer cancel()
		}
		answer, err := c.personAnswerNow(ctx, person, use, basis)
		if !until.IsZero() && errors.Is(err, context.DeadlineExceeded) && errors.Is(ctx.Err(), context.DeadlineExceeded) &&
			context.Cause(ctx) != errPersonAskCutoff {
			err = pendingPersonAsk(until, err)
		}
		return answer, err
	}
	c.mu.Lock()
	if cached, ok := c.people[person]; ok && c.now().Sub(cached.at) < use.keep(cached) && basis.takes(cached.counts, use.refuses(cached)) {
		c.mu.Unlock()
		return cached, nil
	}
	cacheOnly := cachedOnly(ctx)
	ttl := c.failureTTL()
	if failed, ok := c.failures[person]; ok && (!cacheOnly || budget != nil) && c.now().Sub(failed.at) < ttl {
		c.mu.Unlock()
		return cachedPerson{}, failed.err
	}
	if cacheOnly && (budget == nil || !budget.startOnCacheMiss || ctx.Err() != nil) {
		var until time.Time
		if flight := c.flights[person]; flight != nil && budget != nil {
			if answer := flight.observedAnswer; answer.held != nil && basis.takes(answer.counts, use.refuses(answer)) {
				c.mu.Unlock()
				return answer, nil
			}
			until = budget.deadline(c.now().Sub(flight.startedAt))
			if until.IsZero() {
				c.mu.Unlock()
				return cachedPerson{}, personAskExpired(person, budget.age)
			}
		}
		c.mu.Unlock()
		return cachedPerson{}, pendingPersonAsk(until, fmt.Errorf("%w: %s", ErrNotCached, person))
	}
	flight, joined := c.flights[person]
	var until time.Time
	if !joined {
		flight = &personFlight{done: make(chan struct{}), startedAt: c.now()}
		c.flights[person] = flight
		until = budget.deadline(0)
		go c.askPerson(context.WithoutCancel(ctx), person, flight)
	} else {
		limit := ttl
		if budget != nil {
			limit = budget.age
		}
		age := c.now().Sub(flight.startedAt)
		if age >= limit {
			if answer := flight.observedAnswer; answer.held != nil && basis.takes(answer.counts, use.refuses(answer)) {
				c.mu.Unlock()
				return answer, nil
			}
			c.mu.Unlock()
			return cachedPerson{}, personAskExpired(person, limit)
		}
		until = budget.deadline(age)
	}
	if cacheOnly {
		if answer := flight.observedAnswer; answer.held != nil && basis.takes(answer.counts, use.refuses(answer)) {
			c.mu.Unlock()
			return answer, nil
		}
		c.mu.Unlock()
		return cachedPerson{}, pendingPersonAsk(until, fmt.Errorf("%w: %s", ErrNotCached, person))
	}
	hook := c.joined
	c.mu.Unlock()
	if joined && hook != nil {
		hook()
	}
	if !until.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = budget.clock.WithDeadlineCause(ctx, until, errPersonAskCutoff)
		defer cancel()
	}
	finish := func() (cachedPerson, error) {
		switch {
		case flight.err != nil, basis.takes(flight.answer.counts, use.refuses(flight.answer)):
		case basis.decision != nil:
			basis.decision.Move()
		case joined:
			return c.personAnswerNow(ctx, person, use, basis)
		}
		return flight.answer, flight.err
	}
	select {
	case <-flight.done:
		return finish()
	case <-ctx.Done():
		select {
		case <-flight.done:
			return finish()
		default:
		}
		c.mu.Lock()
		observed := flight.observedAnswer
		c.mu.Unlock()
		if observed.held != nil && basis.takes(observed.counts, use.refuses(observed)) {
			return observed, nil
		}
		err := fmt.Errorf("projectaccess: ask dispatch about %s: %w", person, ctx.Err())
		if !until.IsZero() && context.Cause(ctx) != errPersonAskCutoff {
			err = pendingPersonAsk(until, err)
		}
		return cachedPerson{}, err
	}
}

func (c *Client) personAnswerNow(ctx context.Context, person string, use personUse, basis basis) (cachedPerson, error) {
	c.mu.Lock()
	if cached, ok := c.people[person]; ok && !fresh(ctx) && c.now().Sub(cached.at) < use.keep(cached) && basis.takes(cached.counts, use.refuses(cached)) {
		c.mu.Unlock()
		return cached, nil
	}
	c.mu.Unlock()
	answer, err := c.readPerson(ctx, person)
	if err != nil && ctx.Err() != nil {
		return cachedPerson{}, err
	}
	if err == nil {
		c.keepPerson(ctx, person, answer)
	}
	c.mu.Lock()
	c.settleLocked(person, answer, err)
	c.mu.Unlock()
	return answer, err
}

func (c *Client) askPerson(ctx context.Context, person string, flight *personFlight) {
	answer, err := c.readPerson(ctx, person)
	if err == nil {
		if answer.held != nil && !answer.asOf.IsZero() && !answer.kindAsOf.IsZero() {
			// Let callers use Dispatch's answer while the keeper writes it.
			c.mu.Lock()
			flight.observedAnswer = answer
			flight.observedAnswer.pendingHoldSave = *answer.held
			c.mu.Unlock()
		}
		c.keepPerson(ctx, person, answer)
	}
	c.mu.Lock()
	delete(c.flights, person)
	c.settleLocked(person, answer, err)
	c.mu.Unlock()
	flight.answer, flight.err = answer, err
	close(flight.done)
}

func (c *Client) settleLocked(person string, answer cachedPerson, err error) {
	if len(c.people) >= maxCached || len(c.failures) >= maxCached {
		c.sweepLocked()
	}
	if err != nil {
		if len(c.failures) < maxCached {
			c.failures[person] = failedRead{err: err, at: c.now()}
		}
		return
	}
	delete(c.failures, person)
	if kept, ok := c.people[person]; (!ok || kept.at.Before(answer.at)) && len(c.people) < maxCached {
		c.people[person] = answer
	}
}

func (c *Client) readPerson(ctx context.Context, person string) (cachedPerson, error) {
	counts := c.counts(ctx, accesscount.Person(person))
	asked := c.now()
	type memberKindAnswer struct {
		MemberKind string    `json:"member_kind"`
		KindAsOf   time.Time `json:"member_kind_as_of"`
	}
	var answer struct {
		memberKindAnswer
		Held         *bool     `json:"held"`
		AsOf         time.Time `json:"as_of"`
		NotHeldUntil time.Time `json:"not_held_until"`
	}
	var payload any = &answer
	if c.projectOnly {
		payload = &answer.memberKindAnswer
	}
	status, err := c.get(ctx, personPath, url.Values{"person": {person}}, payload)
	if err != nil {
		return cachedPerson{}, err
	}
	if status == http.StatusNotFound {
		return cachedPerson{}, fmt.Errorf("projectaccess: dispatch answered %d with no answer for %s", status, person)
	}
	return cachedPerson{kind: answer.MemberKind, kindAsOf: answer.KindAsOf, held: answer.Held, asOf: answer.AsOf, until: answer.NotHeldUntil, at: asked, counts: counts}, nil
}
