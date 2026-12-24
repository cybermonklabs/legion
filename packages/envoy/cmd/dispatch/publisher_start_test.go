package main

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// dispatchStart is one Dispatch publisher start under test: the settings it resolved, the
// client, the buffer that holds the client's log lines, and the overrides a failure names.
type dispatchStart struct {
	boot      bootConfig
	client    *bus.Client
	logged    *cmdtest.LockedBuffer
	overrides map[string]string
}

// connectDispatchStream is the Dispatch server's publisher connect for the settings overrides
// names, as main makes it on the servers at urls: serverClient over dispatchClientOptions, with no
// clock of the test's own and no option but extra, which a caller passes to hold off a period main
// leaves at a production length, and the logger the client writes its lines to, the start's own
// buffer (bus.WithLogger) where main leaves them to the process's default logger: the lines are
// the same, and a test that reads them reads its own client's alone, so it runs in parallel with
// the package's other tests. No program makes a store, so the servers are provisioned first, as
// the deployment's provisioning step does (testnats.Provisioned, each byte limit under
// testnats.FixtureMaxBytesCap), and the client then connects with bus.Connect. It returns the start
// it made (dispatchStart). The client
// returns before it has connected (bus.WithConnectInBackground), so a caller waits for what it
// expects itself (dispatchStart.awaitStarted).
func connectDispatchStream(t *testing.T, urls []string, overrides map[string]string, extra ...bus.ConnectOption) dispatchStart {
	t.Helper()
	env := bootEnvironment(overrides)
	boot, err := resolveBootConfig(env)
	if err != nil {
		t.Fatalf("resolveBootConfig(%v): %v", overrides, err)
	}
	logged := &cmdtest.LockedBuffer{}
	options := append(dispatchClientOptions(env), extra...)
	options = append(options, bus.WithLogger(slog.New(slog.NewJSONHandler(logged, nil))))
	testnats.Provisioned(t, strings.Join(urls, ","), testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect(urls, serverClient(options...)...)
	if err != nil {
		t.Fatalf("connect Dispatch's publisher for %v: %v", overrides, err)
	}
	t.Cleanup(client.Close)
	return dispatchStart{boot: boot, client: client, logged: logged, overrides: overrides}
}

// awaitStarted waits through the shared wait until this client's first connection has run its
// reconnect hooks through (bus.Client.HookedConnectionEvents), the read of the deployed stream's
// subjects among them, and fails the test when it does not. Its failure message names how long the
// hooks have been due and the error of the last run that failed (bus.Client.HookStall).
func (s dispatchStart) awaitStarted(t *testing.T) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("Dispatch's start for %v to connect and run its hooks", s.overrides), func() (string, bool) {
		if s.client.Connected() && s.client.HookedConnectionEvents() >= 1 {
			return "", true
		}
		stall, hookErr := s.client.HookStall()
		return fmt.Sprintf("connected %t, hooked events %d, reconnect hooks due for %s, last failed run %v",
			s.client.Connected(), s.client.HookedConnectionEvents(), stall, hookErr), false
	})
}

// startDispatchStream is the Dispatch server's publisher connect for the settings overrides names,
// built as main builds it, with extra over it (connectDispatchStream), waited for through the
// shared wait until this client's own first connection has run its hooks
// (dispatchStart.awaitStarted).
func startDispatchStream(t *testing.T, urls []string, overrides map[string]string, extra ...bus.ConnectOption) *bus.Client {
	t.Helper()
	start := connectDispatchStream(t, urls, overrides, extra...)
	start.awaitStarted(t)
	return start.client
}
