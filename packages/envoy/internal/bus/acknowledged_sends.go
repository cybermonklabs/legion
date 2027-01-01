package bus

import "time"

// AcknowledgedSend is one send the stream acknowledged: the subject it went to, whether it was a
// request, and the time from its hand-off to nats.go to the answer covering it. The stream answers a
// request as it answers a publish, by storing the message; no subscriber's reply is waited for.
type AcknowledgedSend struct {
	Subject   string
	Request   bool
	RoundTrip time.Duration
}

// ObserveAcknowledgedSends sets the client's one observer of acknowledged sends' round trips,
// from their hand-off to nats.go to the answer covering them, requests left out. nil observes
// nothing.
func (c *Client) ObserveAcknowledgedSends(observe func(time.Duration)) {
	if observe == nil {
		c.ObserveSends(nil)
		return
	}
	c.ObserveSends(func(send AcknowledgedSend) {
		if !send.Request {
			observe(send.RoundTrip)
		}
	})
}

// ObserveSends sets that same one observer to take each acknowledged send whole, requests
// included. nil observes nothing.
func (c *Client) ObserveSends(observe func(AcknowledgedSend)) {
	if observe == nil {
		c.acknowledgedSends.Store(nil)
		return
	}
	c.acknowledgedSends.Store(&observe)
}

// ObserveSends sets the observer of the reply path's acknowledged sends (Client.ObserveSends) in
// place of the one DialReplyPath took.
func (rp *ReplyPath) ObserveSends(observe func(AcknowledgedSend)) {
	rp.client.ObserveSends(observe)
}

func (c *Client) observeAcknowledgedSend(send AcknowledgedSend) {
	if observe := c.acknowledgedSends.Load(); observe != nil {
		(*observe)(send)
	}
}
