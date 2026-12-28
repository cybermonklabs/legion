package envoybus

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

// KeptExpiryEvent is one expiry notice of a copy on a role's kept lane, as the notification stream
// holds it. DeliveryID is the whole Nats-Msg-Id the notice was stored under, as the server reads it
// in the stored header, and empty for a notice stored under none. Sequence is the notice's own
// stream sequence, not the sequence of the copy its body names. Subject is the subject it was stored
// on, and Data its body as stored.
type KeptExpiryEvent struct {
	DeliveryID string
	Sequence   uint64
	Subject    string
	Data       []byte
}

// KeptExpiries owns a connection dedicated to reading the expiry notices.
type KeptExpiries struct {
	reader *bus.KeptExpiryReader
}

// ConnectKeptExpiries opens the reader's connection using the credentials in environment, such as
// NATS_SERVICE_TOKEN_FILE, as ConnectRooms does. It tries each server once, for up to 5 seconds at
// one that accepts and stays silent. When none answers it returns the reader without an error, and
// the connection is made in the background. It neither creates nor changes the notification
// stream. A non-empty inboxPrefix names the connection's reply inboxes; an empty one keeps
// nats.go's own.
func ConnectKeptExpiries(name string, urls []string, environment func(string) (string, bool), inboxPrefix string) (*KeptExpiries, error) {
	options := []bus.ConnectOption{bus.WithName(name), bus.WithEnvironment(environment),
		bus.WithConnectInBackground(), bus.WithSilentCutDetection()}
	if inboxPrefix != "" {
		options = append(options, bus.WithInboxPrefix(inboxPrefix))
	}
	reader, err := bus.ConnectKeptExpiryReader(urls, options...)
	if err != nil {
		return nil, err
	}
	return &KeptExpiries{reader: reader}, nil
}

// Next reads the first expiry notice the stream holds at or after sequence. Its error is the
// read's own: one matching nats.ErrMsgNotFound when the stream holds no notice there, and one
// matching nats.ErrConnectionClosed once Close has run. It does not wait for the connection: while
// there is none, or when it is lost during the read, the error matches nats.ErrDisconnected at once.
// So it does for 30 seconds after a read that had no answer, on a new connection too. It ends when
// ctx does, whatever the client waits for. One goroutine reads at a time.
func (r *KeptExpiries) Next(ctx context.Context, sequence uint64) (KeptExpiryEvent, error) {
	stored, err := r.reader.Next(ctx, sequence)
	if err != nil {
		return KeptExpiryEvent{}, err
	}
	return keptExpiryEvent(stored), nil
}

func keptExpiryEvent(m bus.StoredMessage) KeptExpiryEvent {
	return KeptExpiryEvent{DeliveryID: m.MsgID, Sequence: m.Sequence, Subject: m.Subject, Data: m.Data}
}

// Close closes the reader's connection and waits for a read that ctx ended. A read after it fails.
func (r *KeptExpiries) Close() { r.reader.Close() }
