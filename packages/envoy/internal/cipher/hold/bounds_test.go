package hold_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
)

// TestTheAskOfAHangingDispatchEndsAtTheGatesStatedBounds: the gate's two bounds on an ask are
// numbers its callers rely on (hold.go, askTimeout and readReserve). An ask of a Dispatch that
// never answers ends three seconds after it starts, inside ciphertoken's five-second
// introspection bound; and a caller with a deadline, such as the NATS auth service's decision of
// 1.5 s, has its ask end half a second before that deadline, so the kept row can still be read
// before the caller gives up. Both are answered from what the broker keeps.
//
// The spans are written here as the numbers the callers rely on, never read from the package's
// constants: the rows that move the ask clock by hold.AskTimeout and hold.ReadReserve pass
// whatever those constants are, so this row is what fails when a bound moves.
//
// Controls: askTimeout set to 5 s, and the first wait fails, naming the bound the ask armed;
// readReserve set to 0, and the second wait fails, naming the caller's deadline as the bound.
func TestTheAskOfAHangingDispatchEndsAtTheGatesStatedBounds(t *testing.T) {
	t.Run("with no deadline of the caller's, three seconds on", func(t *testing.T) {
		url, calls, _ := stalling(t)
		r := newRig(url, projectaccesstest.StaticAccount("token"), storetest.Open(t), askingOn(clocktest.New(rigStart)))
		err := r.askEndsAfter(t, "the ask of a Dispatch that never answers, three seconds on", 3*time.Second, calls,
			func() <-chan error { return r.checking(t.Context(), ada) })
		if err != nil {
			t.Fatalf("Check(%s) against a Dispatch that never answers, with no answer kept = %v, want nil, served unchecked", ada, err)
		}
	})
	t.Run("with the callout's 1.5 s deadline, half a second before it", func(t *testing.T) {
		url, calls, _ := stalling(t)
		// The ask clock stands a century on, so the wall clock never reaches the caller's deadline
		// while the row runs, and the gate reads exactly the 1.5 s left.
		r := newRig(url, projectaccesstest.StaticAccount("token"), storetest.Open(t), askingOn(clocktest.New(rigStart.AddDate(100, 0, 0))))
		ctx, cancel := context.WithDeadline(t.Context(), r.ask.Now().Add(1500*time.Millisecond))
		defer cancel()
		err := r.askEndsAfter(t, "the ask of a Dispatch that never answers, half a second before the caller's 1.5 s deadline", time.Second, calls,
			func() <-chan error { return r.checking(ctx, ada) })
		if err != nil {
			t.Fatalf("Check(%s) against a Dispatch that never answers, under a 1.5 s deadline = %v, want nil, served unchecked", ada, err)
		}
	})
}
