package bus_test

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
)

// unanswered is a connection to a stream without a leader: no server answers a request.
type unanswered struct{}

func (unanswered) RequestWithContext(ctx context.Context, _ string, _ []byte) (*nats.Msg, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestAReadOfAStreamWithoutALeaderEnds(t *testing.T) {
	api := bus.JetStreamAPI{Requests: unanswered{}}
	for name, read := range map[string]func(context.Context) error{
		"the summary": func(ctx context.Context) error {
			_, err := bus.ReadStreamSummary(ctx, api, "S")
			return err
		},
		"the last value": func(ctx context.Context) error {
			_, err := bus.LastValue(ctx, api, "S", "s.a", "test")
			return err
		},
		"the next value": func(ctx context.Context) error {
			_, err := bus.NextValue(ctx, api, "S", "s.>", 1)
			return err
		},
		"a direct value": func(ctx context.Context) error {
			_, err := bus.DirectValue(ctx, api, "S", "s.a")
			return err
		},
		"the subjects": func(ctx context.Context) error {
			_, err := bus.ListSubjects(ctx, api, "S", "s.>")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				require.ErrorIs(t, read(t.Context()), context.DeadlineExceeded)
			})
		})
	}
}
