package testwait

import (
	"context"
	"testing"
	"time"
)

// TeardownGrace is the time after a test binary's -timeout that its post-test teardown may use.
// Go stops the binary's own alarm once m.Run returns, and cmd/go then allows one further minute
// before it kills the process. A teardown that waits for a database backend therefore ends inside
// that minute rather than on a fixed retry window that a loaded machine can spend.
const TeardownGrace = 30 * time.Second

// TeardownDeadline is the deadline for work a test binary runs after m.Run returns: the end of
// DefaultSpan from this call, or the binary's -test.timeout deadline plus TeardownGrace where that
// comes first. Under -test.timeout 0 it is the end of the span alone.
func TeardownDeadline() time.Time {
	end := time.Now().Add(defaultSpan)
	if deadline, bounded := flagDeadline(); bounded && deadline.Add(TeardownGrace).Before(end) {
		return deadline.Add(TeardownGrace)
	}
	return end
}

// TeardownContext bounds a test cleanup that drops its database. It is taken inside the cleanup,
// so its bound starts when the cleanup runs: the end of DefaultSpan from this call, or, where that
// comes first, the test binary's deadline less a reserve, the smaller of TeardownGrace and a
// quarter of what is left of the deadline. The reserve leaves the drop's last holder read and the
// cleanup's own error time before go test's alarm, and a run under a short -timeout still gives the
// drop its remaining time less the reserve. Under -timeout 0 the span alone bounds it, so a backend
// that never exits fails by name rather than retrying for ever. The caller cancels it after the
// cleanup.
func TeardownContext(t testing.TB) (context.Context, context.CancelFunc) {
	end := time.Now().Add(defaultSpan)
	if deadline, bounded := teardownDeadlineOf(t); bounded {
		reserve := min(TeardownGrace, max(time.Until(deadline), 0)/4)
		if limit := deadline.Add(-reserve); limit.Before(end) {
			end = limit
		}
	}
	return context.WithDeadline(context.Background(), end)
}

// teardownDeadlineOf is the test binary's deadline: a *testing.T names its own; another testing.TB
// (a benchmark) has the -timeout flag's.
func teardownDeadlineOf(t testing.TB) (time.Time, bool) {
	if named, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		return named.Deadline()
	}
	return flagDeadline()
}
