//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestASessionsConnectionThatReadsNoMarkerReportsNoMarkerStall(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, WithReconnectWait(10*time.Millisecond))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	errHook := errors.New("a hook that reads no marker")
	consumers.client.AddReconnectHook(func(context.Context, *natsgo.Conn) error { return errHook })
	if err := consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	testwait.Until(t, "the connection's hook to fail", func() (string, bool) {
		stall, hookErr := consumers.client.HookStall()
		return fmt.Sprintf("HookStall %v, %v", stall, hookErr), errors.Is(hookErr, errHook)
	})
	if stall, readErr := consumers.MarkerStall(); stall != 0 || readErr != nil {
		t.Fatalf("the marker's stall of a connection that reads none = %v, %v, want none", stall, readErr)
	}
}
