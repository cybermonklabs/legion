package testwait

import (
	"fmt"
	"testing"
	"time"

	shared "github.com/cybermonklabs/legion/packages/envoy/testwait"
)

func Remaining(t *testing.T, spans ...Span) time.Duration {
	t.Helper()
	began := time.Now()
	deadline, limited := t.Deadline()
	margin := Margin()
	end := endOf(t, "Remaining", spans, began, deadline.Add(-margin), limited)
	if left := deadline.Sub(began); limited && left <= margin {
		text := fmt.Sprintf("testwait.Remaining: the test binary's deadline %s is %s away, less than the %s margin a wait leaves its test to fail in and run its cleanups",
			deadline.Format(time.RFC3339Nano), left.Round(time.Millisecond), margin)
		shared.Fail(t, text, shared.Wait{Began: began, End: end.at, EndDescription: end.description(margin)})
	}
	shared.Watch(t, shared.Bound{Function: "Remaining", Began: began, End: end.at, EndDescription: end.description(margin), Caller: packagePrefix})
	return end.at.Sub(began)
}
