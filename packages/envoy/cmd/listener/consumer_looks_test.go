package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

func unansweredCreate(name string, reading uint64) bus.SessionConsumerStep {
	create := &bus.SentCreate{Plan: bus.SessionConsumerStart{Name: name, StreamID: "stream-1", LastSeq: reading}}
	create.Sends()
	return bus.SessionConsumerStep{Kind: bus.ConsumerCreateSent, Create: create}
}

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
	sends := func(reading uint64) bus.SessionConsumerStep { return unansweredCreate("s-kept", reading) }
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
	if kept := len(relay.creates); kept != openCreatesKept+1 {
		t.Errorf("the relay keeps %d creates, want the answered one and the last %d open ones", kept, openCreatesKept)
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

func TestARepairsCreatePastTheKeptOnesCountsLost(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_past_the_kept_creates"
	at := func(second int64) time.Time { return time.Unix(second, 0).UTC() }
	for _, row := range []struct {
		later  int
		counts string
		writes relayRecreation
	}{
		{later: openCreatesKept - 1, counts: consumerRestartRepair, writes: relayRecreation{streamID: "stream-1", read: true, lastSeq: 10}},
		{later: openCreatesKept, counts: consumerRestartLost, writes: relayRecreation{lastSeq: 900}},
	} {
		t.Run(fmt.Sprintf("%d later creates with no answer", row.later), func(t *testing.T) {
			t.Parallel()
			var counted []string
			looks := &consumerLooks{
				relays:    func(string) (bool, relayCancelReason, uint64) { return true, relayCancelUnknown, 1 },
				restarted: func(reason string) { counted = append(counted, reason) },
			}
			relay := looks.relayBegins(sessionID, "relay-1")
			missing := bus.SessionConsumerStep{Kind: bus.ConsumerMissing}
			looks.look(sessionID, consumerLook{by: lookRestart, relay: relay, runID: "run-1", start: bus.SessionConsumerStart{Name: "s-old", CreatedAt: at(1)}})
			looks.look(sessionID, consumerLook{by: lookRepair, steps: []bus.SessionConsumerStep{missing, unansweredCreate("s-repair", 10)}})
			for later := range row.later {
				looks.look(sessionID, consumerLook{by: lookRestart, relay: relay, runID: "run-1", steps: []bus.SessionConsumerStep{missing, unansweredCreate(fmt.Sprintf("s-later-%d", later), 20)}})
			}
			found := bus.SessionConsumerStart{Name: "s-repair", StreamID: "stream-1", CreatedAt: at(2)}
			looks.look(sessionID, consumerLook{by: lookRestart, relay: relay, runID: "run-2", start: found})
			if want := []string{row.counts}; !slices.Equal(counted, want) {
				t.Errorf("counted %v, want %v", counted, want)
			}
			_, owed := looks.relayStarts(relay, found)
			want := row.writes
			want.sessionID, want.relayID, want.runID, want.created, want.boundary = sessionID, "relay-1", "run-2", at(2), 300
			if got := (relayRan{relayID: "relay-1", runID: "run-2", lastSeq: 900, boundary: 300}).writes(owed); !slices.Equal(got, []relayRecreation{want}) {
				t.Errorf("the relay's start writes %+v, want %+v", got, want)
			}
		})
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
