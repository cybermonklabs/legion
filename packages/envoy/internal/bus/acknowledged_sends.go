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

// ObserveSends sets the client's one observer of acknowledged sends, requests included.
func (c *Client) ObserveSends(observe func(AcknowledgedSend)) {
	c.acknowledgedSends.Store(&observe)
}

// ObserveSends sets the observer of the reply path's acknowledged sends (Client.ObserveSends).
func (rp *ReplyPath) ObserveSends(observe func(AcknowledgedSend)) {
	rp.client.ObserveSends(observe)
}

func (c *Client) observeAcknowledgedSend(send AcknowledgedSend) {
	if observe := c.acknowledgedSends.Load(); observe != nil {
		(*observe)(send)
	}
}
