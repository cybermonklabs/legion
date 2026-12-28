package bustest

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// AwaitKeptExpiries waits until next, the read of an expiry notices' reader, is answered by the
// server: the reader connects in the background and reads nothing before it has.
func AwaitKeptExpiries[E any](t testing.TB, next func(context.Context, uint64) (E, error)) {
	t.Helper()
	testwait.Until(t, "the expiry notices' reader to read from the server", func() (error, bool) {
		_, err := next(testwait.Context(t), 1)
		return err, err == nil || errors.Is(err, nats.ErrMsgNotFound)
	})
}
