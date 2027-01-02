package accesslog

import (
	"log/slog"
	"sync"
	"time"
)

// RefusedWait is the wait that an overload refusal ended.
type RefusedWait string

const (
	// FirstWait is a wait for a pooled connection of a request that had had none of its own.
	FirstWait RefusedWait = "first"
	// LaterWait is a wait for a pooled connection of a request that had had one of its own.
	LaterWait RefusedWait = "later"
	// TurnWait is a wait for the turn of a write.
	TurnWait RefusedWait = "turn"
	// BodyWait is a wait for room for the large body of a write, or for the rest of that body.
	BodyWait RefusedWait = "body"
)

type overloadRefusal struct {
	code string
	wait RefusedWait
}

const refusedWaitsEvery = time.Minute

type refusedWaits struct {
	mu           sync.Mutex
	first, later int
}

func (c *refusedWaits) note(wait RefusedWait) {
	c.mu.Lock()
	defer c.mu.Unlock()
	starts := c.first+c.later == 0
	switch wait {
	case FirstWait:
		c.first++
	case LaterWait:
		c.later++
	default:
		return
	}
	if starts {
		time.AfterFunc(refusedWaitsEvery, c.log)
	}
}

func (c *refusedWaits) log() {
	c.mu.Lock()
	first, later := c.first, c.later
	c.first, c.later = 0, 0
	c.mu.Unlock()
	slog.Warn("dispatch: refused requests that got no database connection in time",
		"refused", first+later, "first_wait", first, "later_wait", later, "within", refusedWaitsEvery.String())
}
