package projectaccess

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

const failureTTL = 2 * time.Second

func (c *Client) failureTTL() time.Duration {
	if c.FailureTTL > 0 {
		return c.FailureTTL
	}
	return failureTTL
}

type cachedPerson struct {
	kind   string
	held   *bool
	asOf   time.Time
	until  time.Time
	at     time.Time
	counts accesscount.Counts
}

// personUse is what one reader takes from a person's answer: how long an answer is young, whether it
// refuses the person what the reader asks for, and whether one from before a loss of access does no harm
// there, since the loss does not concern it.
type personUse struct {
	keep      func(cachedPerson) time.Duration
	refuses   func(cachedPerson) bool
	lossproof bool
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

func (c *Client) MemberKind(ctx context.Context, person string) (kind string, err error) {
	person = record.CanonicalLogin(person)
	if person == "" {
		return "", errors.New("projectaccess: a member kind is asked of a person, and none was named")
	}
	defer func() { NoteMemberKind(ctx, person, kind, err) }()
	answer, err := c.personAnswer(ctx, person, personUse{
		keep: func(cached cachedPerson) time.Duration {
			if !knownKind(cached.kind) {
				return c.failureTTL()
			}
			return CacheTTL
		},
		refuses: func(answer cachedPerson) bool { return answer.kind == MemberRestricted },
	})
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

// NoteMemberKind records the answer used by an authorization check for its verified person.
func NoteMemberKind(ctx context.Context, person, kind string, err error) {
	switch {
	case errors.Is(err, ErrKeptLimited):
		kind = MemberRestricted
	case err != nil:
		kind = ""
	}
	answer.AttributionOf(ctx).NoteMemberKind(record.CanonicalLogin(person), kind)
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
	person = record.CanonicalLogin(person)
	if person == "" {
		return PersonAnswer{}, errors.New("projectaccess: a person's answer is asked of a person, and none was named")
	}
	answer, err := c.personAnswer(ctx, person, personUse{
		keep:      func(cachedPerson) time.Duration { return CacheTTL },
		refuses:   func(answer cachedPerson) bool { return answer.held != nil && *answer.held },
		lossproof: true,
	})
	switch {
	case err != nil:
		return PersonAnswer{}, err
	case answer.held == nil:
		return PersonAnswer{}, fmt.Errorf("%w: %s", ErrNoHeldField, person)
	case answer.asOf.IsZero():
		return PersonAnswer{}, fmt.Errorf("projectaccess: dispatch's answer for %s names held and no as_of", person)
	}
	read := PersonAnswer{MemberKind: answer.kind, Held: *answer.held, AsOf: answer.asOf, NotHeldUntil: answer.until, AskedAt: answer.at}
	NoteMemberKind(ctx, person, read.MemberKind, nil)
	if read.Held {
		read.Unkept = c.keepHeldAgain(ctx, person)
	}
	return read, nil
}

func (c *Client) personAnswer(ctx context.Context, person string, use personUse) (cachedPerson, error) {
	var basis basis
	if !use.lossproof || accesscount.From(ctx) != nil {
		ctx = Expect(ctx, person)
		basis = c.basisOf(ctx, accesscount.Person(person))
	}
	if isAskedNow(ctx) {
		return c.personAnswerNow(ctx, person, use, basis)
	}
	c.mu.Lock()
	if cached, ok := c.people[person]; ok && c.now().Sub(cached.at) < use.keep(cached) && basis.takes(cached.counts, use.refuses(cached)) {
		c.mu.Unlock()
		return cached, nil
	}
	if cachedOnly(ctx) {
		c.mu.Unlock()
		return cachedPerson{}, fmt.Errorf("%w: %s", ErrNotCached, person)
	}
	ttl := c.failureTTL()
	if failed, ok := c.failures[person]; ok && c.now().Sub(failed.at) < ttl {
		c.mu.Unlock()
		return cachedPerson{}, failed.err
	}
	flight, joined := c.flights[person]
	switch {
	case !joined:
		flight = &personFlight{done: make(chan struct{}), startedAt: c.now()}
		c.flights[person] = flight
		go c.askPerson(context.WithoutCancel(ctx), person, flight)
	case c.now().Sub(flight.startedAt) >= ttl:
		c.mu.Unlock()
		return cachedPerson{}, fmt.Errorf("%w: dispatch has been asked about %s for over %s with no answer", errStillAsking, person, ttl)
	}
	hook := c.joined
	c.mu.Unlock()
	if joined && hook != nil {
		hook()
	}
	select {
	case <-flight.done:
		switch {
		case flight.err != nil, basis.takes(flight.answer.counts, use.refuses(flight.answer)):
		case basis.decision != nil:
			basis.decision.Move()
		case joined:
			return c.personAnswerNow(ctx, person, use, basis)
		}
		return flight.answer, flight.err
	case <-ctx.Done():
		return cachedPerson{}, fmt.Errorf("projectaccess: ask dispatch about %s: %w", person, ctx.Err())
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
	var answer struct {
		MemberKind   string    `json:"member_kind"`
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
	return cachedPerson{kind: answer.MemberKind, held: answer.Held, asOf: answer.AsOf, until: answer.NotHeldUntil, at: asked, counts: counts}, nil
}
