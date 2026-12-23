package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// positiveBindingRead runs listener's normal durable probe through its control until a probe
// settles a positive binding read before it returns, and answers that read: a read taken while a
// rebind is still confirming its subscription settles unbound, and the next probe reads again.
func positiveBindingRead(t *testing.T, listener *listenertest.Listener) listenertest.BindingReport {
	t.Helper()
	control := listener.Control
	return testwait.Until(t, "a probe of the listener to settle a positive binding read", func() (listenertest.BindingReport, bool) {
		seq := control.Seq(t)
		control.ProbeBinding(t)
		returned := control.Await(t, seq, "the triggered probe to return", func(event listenertest.Event) bool {
			return event.Kind == listenertest.EventBindingProbeReturned
		})
		for _, event := range control.Events(t, seq) {
			if event.Seq < returned.Seq && event.Kind == listenertest.EventBindingReadSettled && event.Binding != nil &&
				event.Binding.Result == listenertest.BindingReadPositive {
				return *event.Binding, true
			}
		}
		return listenertest.BindingReport{}, false
	})
}

// The observation build's report of a binding read names the generation the read began on: the
// bind id of the listener's latest successful bind, as its relay log's bind record carries it.
// When the durable is made again under the listener, its self-health monitor binds it again, and
// the next read names the new bind's id.
func TestTheBindingReadReportNamesItsBindGeneration(t *testing.T) {
	t.Parallel()
	const machine = "binding-read-generation"
	uri := testnats.URL(t)
	listener := startMoveListener(t, uri, machine, false, relayLogOn)
	first := awaitLogRecords(t, listener, relayEventBind, nil, 1)[0]
	before := positiveBindingRead(t, listener)
	if before.Generation == "" || before.Generation != first["bind_id"] {
		t.Fatalf("the read before the recreation names generation %q, want the bind's id %v", before.Generation, first["bind_id"])
	}

	recreateListenerDurable(t, connectPublisher(t, uri), bus.ListenerDurable(machine))
	second := awaitLogRecords(t, listener, relayEventBind, nil, 2)[1]
	if second["bind_id"] == first["bind_id"] {
		t.Fatalf("the rebind kept the first bind's id %v", first["bind_id"])
	}
	after := positiveBindingRead(t, listener)
	if after.Generation != second["bind_id"] {
		t.Fatalf("the read after the recreation names generation %q, want the rebind's id %v (the first was %v)", after.Generation, second["bind_id"], first["bind_id"])
	}
}
