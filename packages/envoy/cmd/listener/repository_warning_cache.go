package main

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

const (
	// unwiredRepositoryWarningAge is how long the cache keeps a wired or unwired answer, so the
	// registrations of a repository's sessions, each of which asks about every repository its
	// topics name, make one stream-info lookup of it in that time.
	unwiredRepositoryWarningAge = 10 * time.Minute
	// unwiredRepositoryFailureAge is how long the cache keeps a failed lookup, one that its own
	// bound ended among them: a stream that answers again is asked again within a minute, and one
	// that does not is asked at most once a minute for each repository.
	unwiredRepositoryFailureAge = time.Minute
)

// repositoryWarningCache keeps the answer of each repository's unwired-repository lookup
// (unwiredRepositoryWarning), keyed by the repository's owner and name joined with a NUL, as the
// subscribe route keys them. Registrations of one repository at the same time share one lookup:
// a registration that finds no answer kept starts it, or joins the one in flight, never the one
// after it. The lookup runs on a context of its own, detached from the registration that started
// it and bounded by unwiredRepositoryWarningTimeout on the route's clock, so a registration that
// ends first leaves it running for the others. Its answer is kept from the moment it ends, and
// each answer stored drops every kept answer past its age. An expired answer is never returned.
// A nil cache keeps nothing: each registration looks up on its own context.
//
// listenerDeps holds it by pointer, and main builds one for the listener: tests copy listenerDeps
// by value, and the mutex here must not be copied.
type repositoryWarningCache struct {
	mu sync.Mutex
	// kept holds each repository's last answer, until an answer stored after it has expired drops it.
	kept map[string]*repositoryWarningLookup
	// running holds each repository's lookup in flight.
	running map[string]*repositoryWarningLookup
}

// repositoryWarningLookup is one lookup of a repository: in flight until done is closed, and
// from then its answer, the warning it gives or the error that kept it from one, kept until
// expires. keep sets the answer before it closes done.
type repositoryWarningLookup struct {
	done    chan struct{}
	warning string
	err     error
	expires time.Time
}

// warning answers the repository key names: its kept answer while that is younger than its age,
// with no lookup; else the answer of its lookup in flight, which it starts when none is. lookup
// makes the one stream-info call on the context it is handed and answers the warning, or the
// error that kept it from one. A caller whose own ctx ends before the lookup does answers ctx's
// error and keeps nothing; the lookup goes on, and its answer is kept for the registrations after
// it. clk is the route's clock, which times the lookup's bound and the answers' ages. A nil cache
// calls lookup on ctx.
func (c *repositoryWarningCache) warning(ctx context.Context, clk clock.Clock, key string, lookup func(context.Context) (string, error)) (string, error) {
	if c == nil {
		return lookup(ctx)
	}
	now := clk.Now()
	c.mu.Lock()
	if kept, ok := c.kept[key]; ok && now.Before(kept.expires) {
		c.mu.Unlock()
		return kept.warning, kept.err
	}
	running, joined := c.running[key]
	if !joined {
		if c.running == nil {
			c.running = make(map[string]*repositoryWarningLookup)
		}
		running = &repositoryWarningLookup{done: make(chan struct{})}
		c.running[key] = running
	}
	c.mu.Unlock()
	if !joined {
		lookupCtx, cancel := clock.WithShownTimeout(clk, context.WithoutCancel(ctx), sendRequestBound(unwiredRepositoryWarningTimeout))
		go func() {
			defer cancel()
			warning, err := lookup(lookupCtx)
			c.keep(clk.Now(), key, running, warning, err)
		}()
	}
	select {
	case <-running.done:
		return running.warning, running.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// keep stores the answer of key's lookup, which ended at now: a failure for
// unwiredRepositoryFailureAge, any other answer for unwiredRepositoryWarningAge. It drops every
// kept answer past its age, and hands the answer to the registrations waiting on the lookup.
func (c *repositoryWarningCache) keep(now time.Time, key string, ended *repositoryWarningLookup, warning string, err error) {
	age := unwiredRepositoryWarningAge
	if err != nil {
		age = unwiredRepositoryFailureAge
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for repository, kept := range c.kept {
		if !now.Before(kept.expires) {
			delete(c.kept, repository)
		}
	}
	if c.kept == nil {
		c.kept = make(map[string]*repositoryWarningLookup)
	}
	ended.warning, ended.err, ended.expires = warning, err, now.Add(age)
	c.kept[key] = ended
	delete(c.running, key)
	close(ended.done)
}

// len answers how many answers the cache keeps, counting an expired answer that no answer stored
// since has dropped yet.
func (c *repositoryWarningCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.kept)
}
