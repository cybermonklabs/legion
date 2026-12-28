package testwait

import (
	"fmt"
	"testing"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

func Remaining(t *testing.T, spans ...Span) time.Duration {
	t.Helper()
	began := time.Now()
	deadline, limited := t.Deadline()
	limit, _ := lessMargin(deadline, limited)
	end := endOf(t, "Remaining", spans, began, limit, limited)
	if limited && !began.Before(limit) {
		text := fmt.Sprintf("testwait.Remaining: the test binary's deadline %s is %s away, less than the %s margin a wait leaves its test to fail in and run its cleanups",
			deadline.Format(time.RFC3339Nano), deadline.Sub(began).Round(time.Millisecond), Margin())
		shared.Fail(t, text, shared.Wait{Began: began, End: end.at, EndDescription: end.description(Margin())})
	}
	shared.Watch(t, shared.Bound{Function: "Remaining", Began: began, End: end.at, EndDescription: end.description(Margin()), Caller: packagePrefix})
	return end.at.Sub(began)
}
