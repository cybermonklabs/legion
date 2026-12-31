package main

import (
	"context"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const (
	unwiredRepositoryWarningAge = 10 * time.Minute
	unwiredRepositoryFailureAge = time.Minute
)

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

func (c *repositoryWarningCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.kept)
}
