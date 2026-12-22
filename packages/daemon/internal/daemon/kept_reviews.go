package daemon

import (
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// errNoStreamPoint is the failure of a read of GitHub that can record a pull request in a runtime
// with no intake consumers to read the stream's position from.
var errNoStreamPoint = errors.New("no intake consumers to read the notification stream's position from")

// streamAt is the notification stream's position just before a read of GitHub that can record a
// pull request (intake.Consumers.StreamPoint): the point at which that read records it, so the facts
// intake kept for it apply in stream order. A position that cannot be read fails the read, which its
// caller makes again on its own schedule, rather than recording at no known point.
func (w *workflowRuntime) streamAt(ctx context.Context) (intake.StreamPoint, error) {
	if w.consumers != nil {
		return w.consumers.StreamPoint(ctx)
	}
	return streamPointWithoutConsumers(ctx)
}

// streamPointForTests, which this package's tests set once (a _test.go file's init), answers the
// stream's position for a runtime or an outbox a test builds by hand with no intake consumers and no
// reader of its own; nil in production, where such a read fails (errNoStreamPoint).
var streamPointForTests func(ctx context.Context) (intake.StreamPoint, error)

// streamPointWithoutConsumers is streamPointForTests where a test set it, and errNoStreamPoint
// otherwise.
func streamPointWithoutConsumers(ctx context.Context) (intake.StreamPoint, error) {
	if streamPointForTests != nil {
		return streamPointForTests(ctx)
	}
	return intake.StreamPoint{}, errNoStreamPoint
}
