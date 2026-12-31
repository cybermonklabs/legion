package bus_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// A listener whose NATS user holds no session consumer calls, Dispatch's and every host's, asks
// the stream's consumer list once per refusal episode to learn so (Client.ProbeConsumerCalls), and
// the server refuses it. The probe reads the refusal from its own answer, and its caller logs the
// episode once (cmd/listener's grantRefusal), so the connection's async error report of it logs no
// ERROR. A consumer call the same user may not make and was not expected to ask, an info of a
// session consumer (Client.SessionReadFloor), still logs its refusal as an ERROR, which is also
// the row's proof that the report of the list, handed to the same callback before it, was written
// by then. Real server, real refusals: the user may publish to its inboxes alone.
func TestAGrantProbeTheServerRefusesLogsNoError(t *testing.T) {
	t.Parallel()
	logs := captureBusLogs()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "_INBOX.>")
	client, err := bus.Connect([]string{grant.URL},
		bus.WithName("grant-probe-refusal-"+t.Name()),
		bus.WithEnvironment(testnats.SeedOnly(seed)),
		bus.WithLogger(logs.logger))
	if err != nil {
		t.Fatalf("connect as a user with no session consumer calls: %v", err)
	}
	t.Cleanup(client.Close)

	if err := client.ProbeConsumerCalls(testnats.Context(t)); !errors.Is(err, bus.ErrConsumerNotGranted) {
		t.Fatalf("the probe of a user with no session consumer calls = %v, want ErrConsumerNotGranted", err)
	}
	if _, _, err := client.SessionReadFloor(testnats.Context(t), "ses_probe_refusal"); !errors.Is(err, bus.ErrConsumerNotGranted) {
		t.Fatalf("a session consumer's info for a user with no session consumer calls = %v, want ErrConsumerNotGranted", err)
	}

	info := `Permissions Violation for Publish to \"$JS.API.CONSUMER.INFO.` + bus.Stream + `.`
	waitFor(t, "the refused info's ERROR line", func() bool { return logs.lineAt("ERROR", info) != "" })
	if strings.Contains(logs.String(), "$JS.API.CONSUMER.LIST.") {
		t.Fatalf("the probe's refused consumer list was logged at INFO or above:\n%s", logs)
	}
}
