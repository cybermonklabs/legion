package main

import (
	"errors"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAFailedResubscribeNamesTheStepOfTheDurableThatFailed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		machine string
		change  func(t *testing.T, rig *receiverRig)
		want    string
	}{
		{"a create the server refuses", "box-resubscribe-create", func(t *testing.T, rig *receiverRig) {
			if err := rig.client.JS().DeleteConsumer(bus.Stream, rig.consumer); err != nil {
				t.Fatalf("delete the durable: %v", err)
			}
		}, "create the durable consumer: "},
		{"a policy correction the server refuses", "box-resubscribe-correct", func(t *testing.T, rig *receiverRig) {
			info, err := rig.client.JS().ConsumerInfo(bus.Stream, rig.consumer)
			if err != nil {
				t.Fatalf("read the durable: %v", err)
			}
			changed := info.Config
			changed.MaxAckPending = consumerMaxAckPending / 2
			if _, err := rig.client.JS().UpdateConsumer(bus.Stream, &changed); err != nil {
				t.Fatalf("change the durable's policy: %v", err)
			}
		}, "correct the policy of the durable consumer: "},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, uri := testnats.StartConfig(t, listenerGrantConfig(), []string{"-js"}, false)
			uri = asListenerUser(t, uri)
			handle, _ := recordingHandler()
			rig := startReceiverRigOnHeldLeaseClock(t, uri, row.machine, "pod-a", handle, testReceiveTiming(), testLeaseTiming())
			waitFor(t, "pod-a to receive", func() bool { return rig.receiver.report().State == receiveActive })
			row.change(t, rig)
			if err := server.Reload(t, listenerGrantConfig("$JS.API.CONSUMER.CREATE.>", "$JS.API.CONSUMER.DURABLE.CREATE.>")); err != nil {
				t.Fatalf("leave the durable's create and update out of the grant: %v", err)
			}

			err := rig.receiver.resubscribe(testwait.Context(t))
			if !errors.Is(err, bus.ErrPublishDenied) && !errors.Is(err, natsgo.ErrPermissionViolation) {
				t.Fatalf("the resubscribe answered %v, want the server's refusal", err)
			}
			if !strings.HasPrefix(err.Error(), row.want) {
				t.Fatalf("the resubscribe answered %q, want it to begin %q: its read of the durable was answered", err, row.want)
			}
		})
	}
}
