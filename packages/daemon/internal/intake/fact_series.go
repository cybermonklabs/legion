package intake

import (
	"context"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

type deliveredKey struct{}
type metricScopeKey struct{}

func withDelivered(ctx context.Context, at time.Time) context.Context {
	return context.WithValue(ctx, deliveredKey{}, at)
}

func deliveredAt(ctx context.Context) time.Time {
	if at, ok := ctx.Value(deliveredKey{}).(time.Time); ok { return at }
	return time.Now()
}

func metricConsumer(metadata *jetstream.MsgMetadata, project string) string {
	if metadata == nil { return "" }
	switch metadata.Consumer {
	case dispatchConsumerName(project): return "dispatch"
	case githubConsumerName(project): return "github"
	case wakeConsumerName(project): return "wake"
	default: return ""
	}
}

func metricScope(decoded decodedMessage, project, consumer string) string {
	if consumer == "github" || consumer == "wake" { return "own" }
	if decoded.IssueKey != "" {
		if projectIssueKey(decoded.IssueKey, project) { return "own" }
		if decoded.Fact != nil { return "watched" }
	}
	if decoded.ProjectKey == project { return "own" }
	return "other"
}
