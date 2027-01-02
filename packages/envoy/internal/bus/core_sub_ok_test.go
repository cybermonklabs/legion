package bus

// CoreSubOK reports whether the client is connected and its core subscription to subject stands.
func (c *Client) CoreSubOK(subject string) bool {
	connOK := c.connOpen()
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	return connOK && subscriptionOK(c.coreSubscriptions[subject])
}
