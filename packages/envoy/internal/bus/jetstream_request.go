package bus

import (
	"context"
	"slices"
	"sync"

	"github.com/nats-io/nats.go/jetstream"
)

// JetStreamRequest runs request with a jetstream client on client's connection. Where the server refuses
// a subject that request sent on, it ends at once with ErrPublishDenied and not at the end of ctx. An error
// while the connection is down wraps ErrReconnecting. RequestOnConnection and RequestOnConnectionWithoutWait
// around it also end a request whose connection is lost while it waits.
func JetStreamRequest[T any](ctx context.Context, client *Client, request func(context.Context, jetstream.JetStream) (T, error)) (T, error) {
	var sent sentSubjects
	conn := client.Connection()
	js, err := jetstream.New(conn, append(client.jetStreamOptions(),
		jetstream.WithClientTrace(&jetstream.ClientTrace{RequestSent: sent.note}))...)
	if err != nil {
		var none T
		return none, err
	}
	return refusedByContext(client, ctx, sent.all, func(ctx context.Context) (T, error) {
		value, err := request(ctx, js)
		return value, namedOn(ctx, conn, err)
	})
}

type sentSubjects struct {
	mu       sync.Mutex
	subjects []string
}

func (s *sentSubjects) note(subject string, _ []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subjects = append(s.subjects, subject)
}

func (s *sentSubjects) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.subjects)
}
