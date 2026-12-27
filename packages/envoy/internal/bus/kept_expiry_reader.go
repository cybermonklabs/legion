package bus

import "context"

// KeptExpiryReader reads the expiry notices of every role's kept lane (KeptExpiredSubject) from the
// notification stream, on a client of its own (Connect), which owns no stream: the reader behind
// envoybus.KeptExpiries.
type KeptExpiryReader struct {
	client *Client
}

// ConnectKeptExpiryReader makes the reader's client with options, as Connect makes it.
func ConnectKeptExpiryReader(urls []string, options ...ConnectOption) (*KeptExpiryReader, error) {
	client, err := Connect(urls, options...)
	if err != nil {
		return nil, err
	}
	return &KeptExpiryReader{client: client}, nil
}

// Next reads the first expiry notice the stream holds at or after sequence, with NextStoredMessage's
// answer and errors: nats.ErrMsgNotFound past the last notice, and nats.ErrConnectionClosed once
// Close has run.
func (r *KeptExpiryReader) Next(ctx context.Context, sequence uint64) (StoredMessage, error) {
	return r.client.NextStoredMessage(ctx, KeptExpiredSubjectPrefix+">", sequence)
}

// Close stops the reader's client and closes its connection.
func (r *KeptExpiryReader) Close() {
	r.client.Close()
}
