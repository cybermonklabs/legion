package bus

// KeptExpiryStorageID is the message id of PublishKeptCopyExpiry for the copy of role at seq. Another writer of that
// notice takes it, so that the stream drops the second one.
func (c *Client) KeptExpiryStorageID(role string, seq uint64) string {
	return string(c.storageID("kept-expiry", KeptExpiryMsgID(role, seq)))
}

// EnvelopeStorageID is the message id under which this client stores an envelope with this logical id.
func (c *Client) EnvelopeStorageID(logical string) string {
	return string(c.storageID(messageStorageKind, logical))
}
