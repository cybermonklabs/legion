package bus

import (
	"context"
	"maps"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type publishHeadersKey struct{}

// WithPublishHeaders adds application headers to stored envelopes and retained payload publishes under ctx.
// Cursor publishes do not inherit them; internal message, keep and stream headers take precedence.
func WithPublishHeaders(ctx context.Context, header nats.Header) context.Context {
	cloned := make(nats.Header, len(header))
	for name, values := range header {
		cloned[name] = slices.Clone(values)
	}
	return context.WithValue(ctx, publishHeadersKey{}, cloned)
}

func contextPublishHeaders(ctx context.Context, header nats.Header) nats.Header {
	extra, _ := ctx.Value(publishHeadersKey{}).(nats.Header)
	if len(extra) == 0 {
		return header
	}
	merged := maps.Clone(extra)
	for name, values := range header {
		merged[name] = values
	}
	return merged
}

func conditionsOwnSubject(header nats.Header) bool {
	return header.Get(nats.ExpectedLastSubjSeqHdr) != "" &&
		header.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) == ""
}
