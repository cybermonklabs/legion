package intake

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type deliveredKey struct{}

func withDelivered(ctx context.Context, at time.Time) context.Context {
	return context.WithValue(ctx, deliveredKey{}, at)
}

func deliveredAt(ctx context.Context) (time.Time, bool) {
	at, ok := ctx.Value(deliveredKey{}).(time.Time)
	return at, ok && !at.IsZero()
}

func metricConsumer(name, project string) metrics.Consumer {
	switch consumernames.LogicalOf(name) {
	case dispatchConsumerName(project):
		return metrics.ConsumerDispatch
	case githubConsumerName(project):
		return metrics.ConsumerGitHub
	case WakeConsumerName(project):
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
	if subject == legionWakeSubject || strings.HasPrefix(subject, githubSubjectPrefix) {
		return metrics.ScopeOwn
	}
	for _, event := range projectRankEventTypes {
		if subject == projectEventSubject(project, event) {
			return metrics.ScopeOwn
		}
	}
	if _, watched := fact.(ProjectUpdated); watched {
		return metrics.ScopeWatched
	}
	return metrics.ScopeOther
}

func metricScopeOfFailure(failure record.IntakeFailure, project string) metrics.IntakeScope {
	scope := metricScope(failure.Subject, project, nil)
	if scope == metrics.ScopeOther && strings.HasPrefix(failure.EventID, "rank:"+project+":") {
		if key, _, ok := subjectforms.IssueEventKey(failure.Subject); ok && !projectIssueKey(key, project) {
			return metrics.ScopeWatched
		}
	}
	return scope
}

// countGivenUp counts a give-up from its persisted message when no delivery is in hand.
func countGivenUp(ctx context.Context, failure record.IntakeFailure) {
	if consumer := metricConsumer(failure.Consumer, failure.Project); consumer != "" {
		metrics.From(ctx).IntakeMessage(consumer, metrics.IntakeGaveUp, metricScopeOfFailure(failure, failure.Project))
	}
}

type lagSampleError struct {
	consumer string
	read     lagReadFailure
	err      error
}

func (e *lagSampleError) Error() string {
	return fmt.Sprintf("%s: %s: %v", e.consumer, e.SeriesFailureKind(), e.err)
}
func (e *lagSampleError) Unwrap() error { return e.err }
func (e *lagSampleError) SeriesFailureKind() string {
	if e.read == lagOldestFailed {
		return "oldest waiting message"
	}
	return "consumer info"
}

// SampleLag keeps each reading that NATS answered and reports failed reads.
func (c *Consumers) SampleLag(ctx context.Context) error {
	reg := metrics.From(ctx)
	var failures []error
	for _, lag := range c.Lag(ctx) {
		consumer := metricConsumer(lag.Name, c.spec.Project)
		if lag.readErr != nil {
			failures = append(failures, &lagSampleError{consumer: lag.Name, read: lag.failedRead, err: lag.readErr})
		}
		if consumer == "" || lag.failedRead == lagInfoFailed {
			continue
		}
		reg.SetIntakePending(consumer, int(lag.Waiting))
		if lag.failedRead != lagOldestFailed {
			reg.SetIntakeOldest(consumer, max(lag.OldestAge, 0))
		}
	}
	return errors.Join(failures...)
}
