package projectaccess

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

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
	kind  string
	held  *bool
	asOf  time.Time
	until time.Time
	at    time.Time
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

func (c *Client) MemberKind(ctx context.Context, person string) (string, error) {
	return c.memberKind(ctx, person, c.keptKind)
}

// MemberKindOrKept is MemberKind for a sign-in at the NATS hub. While Dispatch cannot be asked it
// answers whichever kind Dispatch last answered within KeptAnswerTTL, where MemberKind answers a kept
// MemberFull alone. An error says that the kind is not known, never that the person is limited.
// It answers within ctx: the question to Dispatch ends keptReadShare before ctx's deadline, and the kept
// kind is read in what is left.
func (c *Client) MemberKindOrKept(ctx context.Context, person string) (string, error) {
	asked, cancel := ReadContext(ctx, 0, keptReadShare)
	defer cancel()
	return c.memberKind(asked, person, func(_ context.Context, person string, cause error) (string, error) {
		return c.keptOfEachKind(ctx, person, cause)
	})
}

func (c *Client) memberKind(ctx context.Context, person string, kept func(ctx context.Context, person string, cause error) (string, error)) (string, error) {
	person = record.CanonicalLogin(person)
	if person == "" {
		return "", errors.New("projectaccess: a member kind is asked of a person, and none was named")
	}
	answer, err := c.personAnswer(ctx, person, func(cached cachedPerson) time.Duration {
		if !knownKind(cached.kind) {
			return c.failureTTL()
		}
		return CacheTTL
	})
	if err != nil {
		if c.kept != nil && Unanswered(err) {
			return kept(ctx, person, err)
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
	person = record.CanonicalLogin(person)
	if person == "" {
		return PersonAnswer{}, errors.New("projectaccess: a person's answer is asked of a person, and none was named")
	}
	answer, err := c.personAnswer(ctx, person, func(cachedPerson) time.Duration { return CacheTTL })
	switch {
	case err != nil:
		return PersonAnswer{}, err
	case answer.held == nil:
		return PersonAnswer{}, fmt.Errorf("%w: %s", ErrNoHeldField, person)
	case answer.asOf.IsZero():
		return PersonAnswer{}, fmt.Errorf("projectaccess: dispatch's answer for %s names held and no as_of", person)
	}
	read := PersonAnswer{MemberKind: answer.kind, Held: *answer.held, AsOf: answer.asOf, NotHeldUntil: answer.until, AskedAt: answer.at}
	if read.Held {
		read.Unkept = c.keepHeldAgain(ctx, person)
	}
	return read, nil
}

func (c *Client) personAnswer(ctx context.Context, person string, keep func(cachedPerson) time.Duration) (cachedPerson, error) {
	if isAskedNow(ctx) {
		return c.personAnswerNow(ctx, person, keep)
	}
	c.mu.Lock()
	if cached, ok := c.people[person]; ok && c.now().Sub(cached.at) < keep(cached) {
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
		return flight.answer, flight.err
	case <-ctx.Done():
		return cachedPerson{}, fmt.Errorf("projectaccess: ask dispatch about %s: %w", person, ctx.Err())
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
	return cachedPerson{kind: answer.MemberKind, held: answer.Held, asOf: answer.AsOf, until: answer.NotHeldUntil, at: asked}, nil
}
