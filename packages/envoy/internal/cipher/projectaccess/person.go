package projectaccess

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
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
	asOf   time.Time
	at     time.Time
	counts accesscount.Counts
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

func (c *Client) MemberKind(ctx context.Context, person string) (string, error) {
	person = record.CanonicalLogin(person)
	if person == "" {
		return "", errors.New("projectaccess: a member kind is asked of a person, and none was named")
	}
	answer, err := c.personAnswer(ctx, person)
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

func (c *Client) cachedKindIsYoung(answer cachedPerson) bool {
	ttl := CacheTTL
	if !knownKind(answer.kind) {
		ttl = c.failureTTL()
	}
	return c.now().Sub(answer.at) < ttl
}

func (c *Client) personAnswer(ctx context.Context, person string) (cachedPerson, error) {
	ctx = Expect(ctx, person)
	basis := c.basisOf(ctx, accesscount.Person(person))
	if isAskedNow(ctx) {
		return c.personAnswerNow(ctx, person, basis)
	}
	c.mu.Lock()
	if cached, ok := c.people[person]; ok && c.cachedKindIsYoung(cached) && basis.takes(cached.counts, cached.kind == MemberRestricted) {
		c.mu.Unlock()
		return cached, nil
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
		case flight.err != nil, basis.takes(flight.answer.counts, flight.answer.kind == MemberRestricted):
		case basis.decision != nil:
			basis.decision.Move()
		case joined:
			return c.personAnswerNow(ctx, person, basis)
		}
		return flight.answer, flight.err
	case <-ctx.Done():
		return cachedPerson{}, fmt.Errorf("projectaccess: ask dispatch about %s: %w", person, ctx.Err())
	}
}

func (c *Client) personAnswerNow(ctx context.Context, person string, basis basis) (cachedPerson, error) {
	c.mu.Lock()
	if cached, ok := c.people[person]; ok && !fresh(ctx) && c.cachedKindIsYoung(cached) && basis.takes(cached.counts, cached.kind == MemberRestricted) {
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
		MemberKind string    `json:"member_kind"`
		AsOf       time.Time `json:"as_of"`
	}
	status, err := c.get(ctx, personPath, url.Values{"person": {person}}, &answer)
	if err != nil {
		return cachedPerson{}, err
	}
	if status == http.StatusNotFound {
		return cachedPerson{}, fmt.Errorf("projectaccess: dispatch answered %d with no answer for %s", status, person)
	}
	return cachedPerson{kind: answer.MemberKind, asOf: answer.AsOf, at: asked, counts: counts}, nil
}
