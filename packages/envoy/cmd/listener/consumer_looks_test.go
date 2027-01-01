package main

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
)

func unansweredCreate(name string, reading uint64) bus.SessionConsumerStep {
	create := &bus.SentCreate{Plan: bus.SessionConsumerStart{Name: name, StreamID: "stream-1", LastSeq: reading}}
	create.Sends()
	return bus.SessionConsumerStep{Kind: bus.ConsumerCreateSent, Create: create}
}

func TestALookThatReadNothingLeavesAnEndedSessionAsItWas(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_read_nothing"
	at := func(second int64) time.Time { return time.Unix(second, 0).UTC() }
	for _, row := range []struct {
		name   string
		before consumerLook
		maker  consumerLooker
		want   string
	}{
		{name: "the repair after the delete reads nothing", before: consumerLook{by: lookRepairAfterDelete}, maker: lookRepairAfterDelete, want: consumerRestartRepair},
		{name: "another repair reads nothing", before: consumerLook{by: lookRepair}, maker: lookRepairAfterDelete, want: consumerRestartRepair},
		{name: "a relay's restart reads nothing", before: consumerLook{by: lookRestart}, maker: lookRepairAfterDelete, want: consumerRestartRepair},
		{name: "a relay's restart finds none, and its answer has no step", before: consumerLook{by: lookRestart, pauses: true}, maker: lookRegistration, want: consumerRestartLost},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var counted []string
			looks := &consumerLooks{
				relayed:   func(session.SessionEntry) bool { return true },
				relays:    func(string) (bool, relayCancelReason, uint64) { return true, relayCancelUnknown, 3 },
				restarted: func(reason string) { counted = append(counted, reason) },
			}
			looks.look(sessionID, consumerLook{by: lookRestart, start: bus.SessionConsumerStart{Name: "s-read", CreatedAt: at(1)}})
			looks.changed(session.Change{SessionID: sessionID, Order: 4}, func() time.Time { return at(2) })
			looks.changed(session.Change{SessionID: sessionID, Order: 5, Entry: &session.SessionEntry{}}, func() time.Time { return at(3) })
			looks.look(sessionID, row.before)
			create := unansweredCreate("s-read", 10)
			create.Create.Answers(&jetstream.ConsumerInfo{Created: at(5)}, nil)
			looks.look(sessionID, consumerLook{
				by:    row.maker,
				steps: []bus.SessionConsumerStep{{Kind: bus.ConsumerMissing}, create},
				start: bus.SessionConsumerStart{Name: "s-read", CreatedAt: at(5), Created: true},
			})
			if want := []string{row.want}; !slices.Equal(counted, want) {
				t.Errorf("counted %v once the consumer was made again, want %v", counted, want)
			}
		})
	}
}

func TestAnAnsweredCreateOutlastsTheOpenCreatesThatTheListenerKeeps(t *testing.T) {
	t.Parallel()
	const sessionID, limit = "ses_kept_creates", 256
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
	for reading := range uint64(2 * limit) {
		looks.look(sessionID, consumerLook{by: lookRestart, relay: relay, runID: "run-1", steps: []bus.SessionConsumerStep{sends(20 + reading)}})
	}
	if kept := len(looks.seen[sessionID].creates); kept != limit+1 {
		t.Errorf("the listener keeps %d creates, want the answered one and the last %d open ones", kept, limit)
	}
	if kept := len(relay.creates); kept != limit+1 {
		t.Errorf("the relay keeps %d creates, want the answered one and the last %d open ones", kept, limit)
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

// The listener and each relay keep the last 256 creates that got no answer. A start that finds the
// consumer of one still kept takes that create's cause, reading and maker, and where the relay sent
// it, its boundary and gap. Past them the start knows none of it: the boundary stays where the
// relay's last start left it, no gap is told, and the restart counts lost under the start's own run.
func TestAnOlderCreatePastTheKeptOnesIsForgotten(t *testing.T) {
	t.Parallel()
	const (
		byItsEarlierRun  = "the relay's earlier run"
		byAnEarlierRelay = "an earlier relay"
		byARepair        = "a repair"
	)
	const limit = 256
	const oldReading, createReading, laterReading, startReading = 5, 10, 20, 30
	for _, maker := range []string{byItsEarlierRun, byAnEarlierRelay, byARepair} {
		for _, later := range []int{limit - 1, limit} {
			t.Run(fmt.Sprintf("made by %s, %d later creates with no answer", maker, later), func(t *testing.T) {
				t.Parallel()
				p := newWalkProduct(&walkWorld{bound: true, entry: walkHere, order: 1})
				missing := bus.SessionConsumerStep{Kind: bus.ConsumerMissing}
				fails := func(run *relayRun, create bus.SessionConsumerStep) {
					p.relays.looked(t.Context(), run, bus.SessionConsumerStart{Steps: []bus.SessionConsumerStep{missing, create}}, errors.New("the create got no answer"))
				}
				starts := func(run *relayRun, start bus.SessionConsumerStart) bus.SessionConsumerStart {
					p.relays.looked(t.Context(), run, start, nil)
					return p.relays.relayStarted(run, start)
				}
				first := p.runs(nil, "run-1")
				starts(first, bus.SessionConsumerStart{Name: "s-old", StreamID: walkStream, CreatedAt: time.Unix(1, 0), LastSeq: oldReading})
				older := unansweredCreate("s-older", createReading)
				older.Create.Plan.StreamID, older.Create.Plan.Gap = walkStream, true
				if maker == byARepair {
					p.relays.looks.look(walkSessionID, consumerLook{by: lookRepair, steps: []bus.SessionConsumerStep{missing, older}})
				} else {
					fails(first, older)
				}
				previous, firstRelay := first, first.relay.id
				if maker == byAnEarlierRelay {
					p.exits(first, relayCancelNotOurs)
					previous = nil
				}
				run := p.runs(previous, "run-2")
				for i := range later {
					fails(run, unansweredCreate(fmt.Sprintf("s-later-%d", i), laterReading))
				}
				started := starts(run, bus.SessionConsumerStart{Name: "s-older", StreamID: walkStream, CreatedAt: time.Unix(2, 0), LastSeq: startReading})

				cause, gap := consumerRestartLost, false
				record := walkWriter{relay: run.relay.id, run: run.id, reading: startReading, boundary: oldReading}
				if maker == byAnEarlierRelay {
					record.boundary = startReading
				}
				if later < limit {
					record.reading = createReading
					switch maker {
					case byItsEarlierRun:
						record.run, record.boundary, gap = first.id, createReading, true
					case byAnEarlierRelay:
						record.relay, record.run = firstRelay, first.id
					case byARepair:
						cause = consumerRestartRepair
					}
				}
				causes, records := p.drain()
				if want := []string{cause}; !slices.Equal(causes, want) {
					t.Errorf("counted %v, want %v", causes, want)
				}
				if want := []walkWriter{record}; !slices.Equal(records, want) {
					t.Errorf("the relay's start writes %+v, want %+v", records, want)
				}
				if boundary := run.relay.positions[walkStream].boundary; boundary != record.boundary || started.Gap != gap {
					t.Errorf("the relay starts with its boundary at %d and a gap told %t, want %d and %t", boundary, started.Gap, record.boundary, gap)
				}
			})
		}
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
