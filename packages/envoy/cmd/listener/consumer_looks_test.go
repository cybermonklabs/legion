package main

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestAnAnsweredCreateOutlastsTheOpenCreatesThatTheListenerKeeps(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_kept_creates"
	var counted []string
	looks := &consumerLooks{
		relays:    func(string) (bool, relayCancelReason, uint64) { return true, relayCancelUnknown, 1 },
		restarted: func(reason string) { counted = append(counted, reason) },
	}
	relay := looks.relayBegins(sessionID, "relay-1")
	at := func(second int64) time.Time { return time.Unix(second, 0).UTC() }
	sends := func(reading uint64) bus.SessionConsumerStep {
		create := &bus.SentCreate{Plan: bus.SessionConsumerStart{Name: "s-kept", StreamID: "stream-1", LastSeq: reading}}
		create.Sends()
		return bus.SessionConsumerStep{Kind: bus.ConsumerCreateSent, Create: create}
	}
	looks.look(sessionID, consumerLook{by: lookRestart, relay: relay, runID: "run-1", start: bus.SessionConsumerStart{Name: "s-kept", CreatedAt: at(1)}})

	answered := sends(10)
	answered.Create.Answers(&jetstream.ConsumerInfo{Created: at(2)}, nil)
	pass := consumerLook{by: lookRestart, relay: relay, runID: "run-1", steps: []bus.SessionConsumerStep{
		{Kind: bus.ConsumerReplaced, Prior: bus.SessionConsumerStart{Redeliver: true}}, answered,
	}}
	looks.look(sessionID, pass)
	for reading := range uint64(2 * openCreatesKept) {
		looks.look(sessionID, consumerLook{by: lookRestart, relay: relay, runID: "run-1", steps: []bus.SessionConsumerStep{sends(20 + reading)}})
	}
	if kept := len(looks.seen[sessionID].creates); kept != openCreatesKept+1 {
		t.Errorf("the listener keeps %d creates, want the answered one and the last %d open ones", kept, openCreatesKept)
	}
	looks.look(sessionID, consumerLook{by: lookRepair, start: bus.SessionConsumerStart{Name: "s-kept", CreatedAt: at(2)}})
	if want := []string{consumerRestartRedeliver}; !slices.Equal(counted, want) {
		t.Errorf("counted %v, want %v", counted, want)
	}
	made, owed := looks.relayStarts(relay, bus.SessionConsumerStart{Name: "s-kept", StreamID: "stream-1", CreatedAt: at(2)})
	if !slices.ContainsFunc(made, func(start bus.SessionConsumerStart) bool { return start.LastSeq == 10 && start.CreatedAt.Equal(at(2)) }) {
		t.Errorf("the relay's start takes %+v, want the answered create's reading 10", made)
	}
	if len(owed) != 1 || owed[0].lastSeq != 10 {
		t.Errorf("the relay owes %+v, want one record with the answered create's reading 10", owed)
	}
}
