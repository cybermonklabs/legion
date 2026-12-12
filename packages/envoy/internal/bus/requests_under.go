package bus

import (
	"context"
	"slices"

	"github.com/nats-io/nats.go"
)

// requestsUnder is js with the read of the deployed stream's subjects (StreamInfo, the one method
// below) bounded by ctx as well as by js's own MaxWait: nats.go's legacy JetStream context takes a
// context per call only (nats.Context; one given to JetStream() itself is not read by these
// calls), so the call here adds it. A reconnect hook gives it the run's context (whileConnected),
// so a read sent on a connection that then drops ends with the connection rather than at its
// MaxWait. A caller must not pass nats.MaxWait to the method: nats.go refuses a context and a wait
// together. Every other method is js's own and is not bounded by ctx.
func requestsUnder(ctx context.Context, js nats.JetStreamContext) nats.JetStreamContext {
	return contextRequests{JetStreamContext: js, ctx: ctx}
}

type contextRequests struct {
	nats.JetStreamContext
	ctx context.Context
}

func (r contextRequests) with(opts []nats.JSOpt) []nats.JSOpt {
	return append(slices.Clone(opts), nats.Context(r.ctx))
}

func (r contextRequests) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return r.JetStreamContext.StreamInfo(stream, r.with(opts)...)
}
