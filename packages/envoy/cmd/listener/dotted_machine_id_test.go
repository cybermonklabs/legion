package main

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestADottedMachineIDStartsAndDelivers(t *testing.T) {
	t.Parallel()
	const machineID = "host.example.internal"
	binary := heldRequestWaitListenerBinary(t)
	uri := testnats.URL(t)

	t.Run("a dotted machine id reaches ready and delivers one message to a session", func(t *testing.T) {
		listener := startListenerProcess(t, binary, uri, machineID)
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("the listener's output:\n%s", listener.Output.String())
			}
		})
		listener.waitHealthy(t)

		publisher := connectPublisher(t, uri)
		durable := bus.ListenerDurable(machineID)
		info, err := publisher.JS().ConsumerInfo(bus.Stream, durable)
		if err != nil {
			t.Fatalf("read the durable %q of the listener %s: %v", durable, machineID, err)
		}
		if !info.PushBound {
			t.Fatalf("the durable %q is not bound to the listener's subscription", durable)
		}

		sessionID := "ses_dotted_machine_" + id.New()
		standIn := startSessionStandIn(t, uri, sessionID, answerDone)
		postListener(t, listener.port, "/v1/interests/subscribe", consumerRegistrationIn(t, sessionID, "epoch-1", "/work/dotted-machine"))
		listener.awaitSessionMachine(t, sessionID, machineID)

		item := newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), "a message for a session on a machine with a dotted id")
		publish(t, publisher, item)
		requireFrames(t, standIn.receive(t, 1), item)
		standIn.noneThroughPublishedMarker(t, publisher, item.Topic, "end of the dotted machine delivery check")
	})

	t.Run("a machine id that would encode as the dotted one is refused at start", func(t *testing.T) {
		twin := strings.TrimPrefix(bus.ListenerDurable(machineID), "listener-")
		if twin == machineID {
			t.Fatalf("the durable of %s is listener-%s: the dots are not encoded, so NATS refuses the name", machineID, twin)
		}
		if bus.ListenerDurable(twin) != bus.ListenerDurable(machineID) || bus.ListenerQueue(twin) != bus.ListenerQueue(machineID) {
			t.Fatalf("%q and %q no longer encode alike (durables %q and %q): choose another pair",
				twin, machineID, bus.ListenerDurable(twin), bus.ListenerDurable(machineID))
		}
		listener := startListenerProcess(t, binary, uri, twin)
		listener.WaitExit(t, "a start as "+twin)
		output := listener.Output.String()
		if code := listener.Cmd.ProcessState.ExitCode(); code != 1 {
			t.Fatalf("a listener started as %q exited %d, want 1:\n%s", twin, code, output)
		}
		if !strings.Contains(output, "ENVOY_MACHINE_ID") {
			t.Fatalf("the refusal of %q does not name ENVOY_MACHINE_ID:\n%s", twin, output)
		}
		if strings.Contains(output, "envoy-listener listening") {
			t.Fatalf("a listener started as %q served before it refused the id:\n%s", twin, output)
		}
	})
}
