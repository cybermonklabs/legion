package bus

import (
	"context"
	"slices"

	"github.com/nats-io/nats.go"
)

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// requestsUnder is js with every request the stream's ensure and its subject read make (the
// methods below) bounded by ctx as well as by js's own MaxWait: nats.go's legacy JetStream context
// takes a context per call only (nats.Context; one given to JetStream() itself is not read by
// these calls), so each call here adds it. A reconnect hook gives it the run's context
// (whileConnected), so a request sent on a connection that then drops ends with the connection
// rather than at its MaxWait. A caller must not pass nats.MaxWait to these methods: nats.go refuses
// a context and a wait together. Every other method is js's own and is not bounded by ctx.
// The embedded context keeps its unwatched marker: the reconnect ensure must not acquire a watch
// just because its caller added the run's per-request context here.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// requestsUnder is js with every request the stream's ensure and its subject read make (the
// methods below) bounded by ctx as well as by js's own MaxWait: nats.go's legacy JetStream context
// takes a context per call only (nats.Context; one given to JetStream() itself is not read by
// these calls), so each call here adds it. A reconnect hook gives it the run's context
// (whileConnected), so a request sent on a connection that then drops ends with the connection
// rather than at its MaxWait. A caller must not pass nats.MaxWait to these methods: nats.go refuses
// a context and a wait together. Every other method is js's own and is not bounded by ctx.
=======
// requestsUnder is js with the read of the deployed stream's subjects (StreamInfo, the one method
// below) bounded by ctx as well as by js's own MaxWait: nats.go's legacy JetStream context takes a
// context per call only (nats.Context; one given to JetStream() itself is not read by these
// calls), so the call here adds it. A reconnect hook gives it the run's context (whileConnected),
// so a read sent on a connection that then drops ends with the connection rather than at its
// MaxWait. A caller must not pass nats.MaxWait to the method: nats.go refuses a context and a wait
// together. Every other method is js's own and is not bounded by ctx.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
