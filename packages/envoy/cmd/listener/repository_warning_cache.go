package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	unwiredRepositoryWarningAge = 10 * time.Minute
	unwiredRepositoryFailureAge = time.Minute
	maxRepositoryWarningLookups = 8
)

var errRepositoryWarningBusy = errors.New("all GitHub repository wiring checks are busy")

type repositoryWarningCache struct {
	mu      sync.Mutex
	kept    map[string]*repositoryWarningLookup
	running map[string]*repositoryWarningLookup
}

type repositoryWarningLookup struct {
	done    chan struct{}
	warning string
	err     error
	expires time.Time
}

func (c *repositoryWarningCache) warning(ctx context.Context, clk clock.Clock, key string, lookup func(context.Context) (string, error)) (string, error) {
	if c == nil {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		answer := make(chan repositoryWarningLookup, 1)
		go func() {
			warning, err := lookup(ctx)
			answer <- repositoryWarningLookup{warning: warning, err: err}
		}()
		select {
		case got := <-answer:
			return got.warning, got.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	now := clk.Now()
	c.mu.Lock()
	if kept, ok := c.kept[key]; ok && now.Before(kept.expires) {
		c.mu.Unlock()
		return kept.warning, kept.err
	}
	running, joined := c.running[key]
	if !joined {
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return "", err
		}
		if len(c.running) >= maxRepositoryWarningLookups {
			c.mu.Unlock()
			return "", errRepositoryWarningBusy
		}
		if c.running == nil {
			c.running = make(map[string]*repositoryWarningLookup)
		}
		running = &repositoryWarningLookup{done: make(chan struct{})}
		c.running[key] = running
	}
	c.mu.Unlock()
	if !joined {
		lookupCtx, cancel := clock.WithShownTimeout(clk, context.WithoutCancel(ctx), sendRequestBound(unwiredRepositoryWarningTimeout))
		stopDeadline := context.AfterFunc(lookupCtx, func() {
			c.keep(clk.Now(), key, running, "", lookupCtx.Err(), false)
		})
		go func() {
			defer cancel()
			warning, err := lookup(lookupCtx)
			stopDeadline()
			if deadlineErr := lookupCtx.Err(); deadlineErr != nil {
				warning, err = "", deadlineErr
			}
			c.keep(clk.Now(), key, running, warning, err, true)
		}()
	}
	select {
	case <-running.done:
		return running.warning, running.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (c *repositoryWarningCache) keep(now time.Time, key string, ended *repositoryWarningLookup, warning string, err error, returned bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// The deadline settles the warning. Only a returning lookup frees its slot.
	if returned {
		delete(c.running, key)
	}
	select {
	case <-ended.done:
		return
	default:
	}
	age := unwiredRepositoryWarningAge
	if err != nil {
		age = unwiredRepositoryFailureAge
	}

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
	close(ended.done)
}

func (c *repositoryWarningCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.kept)
}
