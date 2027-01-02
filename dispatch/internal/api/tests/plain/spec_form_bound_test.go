//go:build testhooks

package plain_test

import (
	"context"
	"sync/atomic"
)

const boundDocumentBytes = 1_000_000

type cancelAtPoll struct {
	context.Context
	cancel context.CancelFunc
	poll   int64
	polls  atomic.Int64
}

func (c *cancelAtPoll) Err() error {
	if c.polls.Add(1) == c.poll {
		c.cancel()
	}
	return c.Context.Err()
}
