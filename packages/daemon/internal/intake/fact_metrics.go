package intake

import (
	"context"
	"strings"
	"time"

	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/metrics"
)

type deliveredKey struct{}

func withDelivered(ctx context.Context, at time.Time) context.Context {
	return context.WithValue(ctx, deliveredKey{}, at)
}

func deliveredAt(ctx context.Context) time.Time {
	if at, ok := ctx.Value(deliveredKey{}).(time.Time); ok && !at.IsZero() {
		return at
	}
	return time.Now()
}

func metricConsumer(name, project string) metrics.Consumer {
	switch name {
	case dispatchConsumerName(project):
		return metrics.ConsumerDispatch
	case githubConsumerName(project):
		return metrics.ConsumerGitHub
	case wakeConsumerName(project):
		return metrics.ConsumerWake
	default:
		return ""
	}
}

func metricScope(subject, project string, fact Fact) metrics.IntakeScope {
	if key, _, ok := subjectforms.IssueEventKey(subject); ok {
		if projectIssueKey(key, project) {
			return metrics.ScopeOwn
		}
		if _, watched := fact.(ForeignIssue); watched {
			return metrics.ScopeWatched
		}
		return metrics.ScopeOther
	}
	if subject == legionWakeSubject || strings.HasPrefix(subject, "notifications.github.") || subject == projectUpdatedSubject(project) {
		return metrics.ScopeOwn
	}
	return metrics.ScopeOther
}

// SampleLag retains a consumer's last values when its current read is unavailable.
func (c *Consumers) SampleLag(ctx context.Context) {
	reg := metrics.From(ctx)
	for _, lag := range c.Lag(ctx) {
		consumer := metricConsumer(lag.Name, c.spec.Project)
		if consumer != "" && lag.Unavailable == "" {
			reg.SetIntakeLag(consumer, int(lag.Waiting), lag.OldestAge)
		}
	}
}
