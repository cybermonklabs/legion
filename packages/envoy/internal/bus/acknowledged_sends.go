package bus

import "time"

// ObserveAcknowledgedSends sets the client's one observer of acknowledged sends' round trips,
// from their hand-off to nats.go to the answer covering them. nil observes nothing.
func (c *Client) ObserveAcknowledgedSends(observe func(time.Duration)) {
	if observe == nil {
		c.acknowledgedSends.Store(nil)
		return
	}
	c.acknowledgedSends.Store(&observe)
}

func (c *Client) observeAcknowledgedSend(elapsed time.Duration) {
	if observe := c.acknowledgedSends.Load(); observe != nil {
		(*observe)(elapsed)
	}
}

// INFRA-6469 one-job stress: do not merge.
