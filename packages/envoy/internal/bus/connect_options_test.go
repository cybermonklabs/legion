package bus

import (
	"log/slog"
	"testing"

	"github.com/nats-io/nats.go"
)

// A connection made in the background reconnects without a limit and through an authorization error
// that a server repeats, which nats.go otherwise takes as the connection's end: so a service whose
// connects are refused while its writers are held connects again once they are let go.
func TestTheConnectOptionsReconnectWithoutLimitThroughAnAuthorizationError(t *testing.T) {
	t.Parallel()
	const name = "connect-options-test"
	urls := []string{"nats://127.0.0.1:4222"}
	lines := newCallbackLines(slog.Default(), name)
	opts := options(lines, name, urls, connectCallbacks{}, nil)
	if err := connectInBackground(lines, name, urls, newReconnectErrThrottle(nil), func(*nats.Conn) {})(&opts); err != nil {
		t.Fatalf("apply the background connect's options: %v", err)
	}
	if opts.MaxReconnect != -1 {
		t.Errorf("the connection ends after %d refused reconnects, want -1, no limit", opts.MaxReconnect)
	}
	if !opts.IgnoreAuthErrorAbort {
		t.Error("the connection ends at a repeated authorization error, want it to go on")
	}
}
