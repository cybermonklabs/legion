package projectaccess

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/clock"
)

const failureTTL = 2 * time.Second

func (c *Client) failureTTL() time.Duration {
	if c.FailureTTL > 0 {
		return c.FailureTTL
	}
	return failureTTL
}

type cachedPerson struct {
	kind     string
	kindAsOf time.Time
	held     *bool
	asOf     time.Time
	until    time.Time
	at       time.Time
	// Only set on an answer handed back while its save is still in flight.
	pendingHoldSave bool
}

type failedRead struct {
	err error
	at  time.Time
}

type personFlight struct {
	done      chan struct{}
	startedAt time.Time
	answer    cachedPerson
	err       error
	// A valid held answer, published before its save starts. Protected by Client.mu.
	observedHold cachedPerson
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
	answer, err := c.personAnswer(ctx, person, func(cached cachedPerson) time.Duration {
		if !knownKind(cached.kind) {
			return c.failureTTL()
		}
		return CacheTTL
	}, nil)
	if err != nil {
		if c.kept != nil && Unanswered(err) {
			return c.keptKind(ctx, person, err)
		}
		return "", err
	}
	if !knownKind(answer.kind) {
		return "", fmt.Errorf("%w: %q for %s", ErrUnknownMemberKind, answer.kind, person)
	}
	return answer.kind, nil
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

// PendingPersonAsk says the reader's wait ended before the question's full
// budget. A shared question can still supply a timely held answer.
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

// PersonWaitingForAsk can join the person's current question until it reaches
// maxAge or ctx ends, whichever is earlier. It starts no second question and
// leaves the ordinary failure window in place for other readers.
func (c *Client) PersonWaitingForAsk(ctx context.Context, person string, cclock clock.Clock, maxAge time.Duration) (PersonAnswer, error) {
	return c.person(ctx, person, &personFlightBudget{clock: cclock, age: maxAge})
}

// PersonStartingAsk uses an available answer without waiting. On a miss it
// starts a question if necessary and reports the original deadline as pending.
func (c *Client) PersonStartingAsk(ctx context.Context, person string, cclock clock.Clock, maxAge time.Duration) (PersonAnswer, error) {
	return c.person(CachedOnly(ctx), person, &personFlightBudget{clock: cclock, age: maxAge, startOnCacheMiss: true})
}

func (c *Client) person(ctx context.Context, person string, budget *personFlightBudget) (PersonAnswer, error) {
	person = record.CanonicalLogin(person)
	if person == "" {
		return PersonAnswer{}, errors.New("projectaccess: a person's answer is asked of a person, and none was named")
	}
	answer, err := c.personAnswer(ctx, person, func(cachedPerson) time.Duration { return CacheTTL }, budget)
	switch {
	case err != nil:
		return PersonAnswer{}, err
	case answer.kindAsOf.IsZero():
		return PersonAnswer{}, fmt.Errorf("%w: %w: %s", ErrNoHeldField, ErrNoMemberKindTime, person)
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

// personAnswer is the cached answer for person, a canonical login, while it is younger than keep
// says for it, and else the one a call of the person route answers. Under Fresh or AskedNow it is
// personAnswerNow. CachedOnly allows no wait on a cache miss. Only PersonStartingAsk
// can start a question on that path. A failure kept within failureTTL is the answer, with no
// call. Otherwise the read joins the person's call in flight, or starts one, which runs on none of
// its readers' contexts (askPerson): a reader whose own context ends stops waiting, and the call
// goes on for every reader still waiting and for the cache. A reader that joins a call already
// older than failureTTL does not wait: a Dispatch that hangs holds its call open requestTimeout, so
// without this every member-kind check would wait its own bound. Such a check answers
// errStillAsking at once past failureTTL, as a kept failure would, until the call settles.
// PersonWaitingForAsk can instead wait out the original question's budget.
func (c *Client) personAnswer(ctx context.Context, person string, keep func(cachedPerson) time.Duration, budget *personFlightBudget) (cachedPerson, error) {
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
		answer, err := c.personAnswerNow(ctx, person, keep)
		if !until.IsZero() && errors.Is(err, context.DeadlineExceeded) && errors.Is(ctx.Err(), context.DeadlineExceeded) && until.After(budget.clock.Now()) {
			err = pendingPersonAsk(until, err)
		}
		return answer, err
	}
	c.mu.Lock()
	if cached, ok := c.people[person]; ok && c.now().Sub(cached.at) < keep(cached) {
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
			until = budget.deadline(c.now().Sub(flight.startedAt))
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
			if answer := flight.observedHold; answer.pendingHoldSave {
				c.mu.Unlock()
				return answer, nil
			}
			c.mu.Unlock()
			return cachedPerson{}, fmt.Errorf("%w: dispatch has been asked about %s for over %s with no answer", errStillAsking, person, limit)
		}
		until = budget.deadline(age)
	}
	if cacheOnly {
		if answer := flight.observedHold; answer.pendingHoldSave {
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
	if joined && !until.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = budget.clock.WithDeadline(ctx, until)
		defer cancel()
	}
	select {
	case <-flight.done:
		return flight.answer, flight.err
	case <-ctx.Done():
		select {
		case <-flight.done:
			return flight.answer, flight.err
		default:
		}
		c.mu.Lock()
		observed := flight.observedHold
		c.mu.Unlock()
		if observed.pendingHoldSave {
			return observed, nil
		}
		err := fmt.Errorf("projectaccess: ask dispatch about %s: %w", person, ctx.Err())
		if !until.IsZero() && until.After(budget.clock.Now()) {
			err = pendingPersonAsk(until, err)
		}
		return cachedPerson{}, err
	}
}

func (c *Client) personAnswerNow(ctx context.Context, person string, keep func(cachedPerson) time.Duration) (cachedPerson, error) {
	c.mu.Lock()
	if cached, ok := c.people[person]; ok && !fresh(ctx) && c.now().Sub(cached.at) < keep(cached) {
		c.mu.Unlock()
		return cached, nil
	}
	c.mu.Unlock()
	answer, err := c.readPerson(ctx, person, c.now())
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
	answer, err := c.readPerson(ctx, person, c.now())
	if err == nil {
		if answer.held != nil && *answer.held && !answer.asOf.IsZero() && !answer.kindAsOf.IsZero() {
			c.mu.Lock()
			flight.observedHold = answer
			flight.observedHold.pendingHoldSave = true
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

func (c *Client) readPerson(ctx context.Context, person string, asked time.Time) (cachedPerson, error) {
	var answer struct {
		MemberKind   string    `json:"member_kind"`
		KindAsOf     time.Time `json:"member_kind_as_of"`
		Held         *bool     `json:"held"`
		AsOf         time.Time `json:"as_of"`
		NotHeldUntil time.Time `json:"not_held_until"`
	}
	status, err := c.get(ctx, personPath, url.Values{"person": {person}}, &answer)
	if err != nil {
		return cachedPerson{}, err
	}
	if status == http.StatusNotFound {
		return cachedPerson{}, fmt.Errorf("projectaccess: dispatch answered %d with no answer for %s", status, person)
	}
	return cachedPerson{kind: answer.MemberKind, kindAsOf: answer.KindAsOf, held: answer.Held, asOf: answer.AsOf, until: answer.NotHeldUntil, at: asked}, nil
}
