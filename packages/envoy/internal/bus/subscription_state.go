//go:build testhooks

package bus

// SubOKForTest reports whether the client's JetStream subscription, the registration Subscribe
// makes, is active on a live connection: the client holds a valid handle for it, on a connection
// that is not closed. It is for tests alone: no deployed program reads it, and no listener makes
// that registration, so a listener's client reports false. The tests of this package and of
// Dispatch's intakes, which make it, read it to see the subscription the client holds, which no
// other call shows.
func (c *Client) SubOKForTest() bool {
	connOK := c.connOpen()
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	return connOK && subscriptionOK(&c.streamSubscription)
}

// SubSubjectForTest is the subject the subscription this client holds on the JetStream transport
// delivers on, empty while the client is replacing it. A nats.Bind registration may name a filter
// subject, while the subscription nats.go returns carries the consumer's configured DeliverSubject:
// measured against a real server, sub.Subject equals info.Config.DeliverSubject for a nats.Bind
// push subscription. It is for tests alone: a test of Dispatch's Legion intake reads it beside
// SubOKForTest to see the subscription its client holds.
func (c *Client) SubSubjectForTest() string {
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	active := c.streamSubscription.active
	if active == nil || !active.IsValid() {
		return ""
	}
	return active.Subject
}
