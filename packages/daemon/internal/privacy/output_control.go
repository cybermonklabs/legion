package privacy

import (
	"context"
	"sync"
)

type outputControlKey struct{}

// OutputControl receives only the parent's hold bit, independently of every stderr write.
// A hold arriving before the project's Gate is constructed is retained for that gate.
type OutputControl struct {
	mu   sync.Mutex
	held bool
	gate *Gate
}

func WithOutputControl(ctx context.Context, control *OutputControl) context.Context {
	return context.WithValue(ctx, outputControlKey{}, control)
}
func (c *OutputControl) Set(held bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.held = held
	if c.gate != nil {
		c.gate.SetOutputHeld(held)
	}
}
func AttachOutputControl(ctx context.Context, g *Gate) {
	if c, _ := ctx.Value(outputControlKey{}).(*OutputControl); c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.gate = g
		g.SetOutputHeld(c.held)
	}
}
