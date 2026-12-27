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
	if kept := len(relay.creates); kept != 2*openCreatesKept+1 {
		t.Errorf("the relay keeps %d creates, want each of the %d that it sent", kept, 2*openCreatesKept+1)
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

func TestARelayKeepsABoundedNumberOfCreatesThatNothingAnswers(t *testing.T) {
	t.Parallel()
	relay := &relayLooks{id: "relay-1"}
	for sent := range uint64(2 * relayCreatesKept) {
		create := &bus.SentCreate{Plan: bus.SessionConsumerStart{Name: "s-kept", StreamID: "stream-1", LastSeq: sent}}
		create.Sends()
		relay.step(bus.SessionConsumerStep{Kind: bus.ConsumerCreateSent, Create: create})
	}
	if kept := len(relay.creates); kept != relayCreatesKept || relay.creates[0].Plan.LastSeq != relayCreatesKept {
		t.Errorf("the relay keeps %d creates, the oldest of reading %d, want the last %d", kept, relay.creates[0].Plan.LastSeq, relayCreatesKept)
	}
}

func TestARecordKeepsTheReadingZeroOfACreateOnAnEmptyStream(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_empty_stream"
	looks := &consumerLooks{
		relays:    func(string) (bool, relayCancelReason, uint64) { return true, relayCancelUnknown, 1 },
		restarted: func(string) {},
	}
	relay := looks.relayBegins(sessionID, "relay-1")
	looks.look(sessionID, consumerLook{by: lookRepair, start: bus.SessionConsumerStart{Name: "s-empty", CreatedAt: time.Unix(1, 0)}})
	looks.relayRan(relay, relayRan{relayID: "relay-1", runID: "run-1", lastSeq: 7, boundary: 3})
	for made, want := range map[int64]uint64{2: 0, 3: 7} {
		start := bus.SessionConsumerStart{Name: "s-empty", CreatedAt: time.Unix(made, 0)}
		look := consumerLook{by: lookRegistration, start: start}
		if want == 0 {
			create := &bus.SentCreate{Plan: bus.SessionConsumerStart{Name: "s-empty", StreamID: "stream-2"}}
			create.Sends()
			create.Answers(&jetstream.ConsumerInfo{Created: start.CreatedAt}, nil)
			look.steps = []bus.SessionConsumerStep{{Kind: bus.ConsumerCreateSent, Create: create}}
		}
		looks.look(sessionID, look)
		if got := relay.ran.writes([]relayRecreation{relay.owed[len(relay.owed)-1]})[0].lastSeq; got != want {
			t.Errorf("the record of the consumer made at %d s says last_seq %d, want %d", made, got, want)
		}
	}
}
