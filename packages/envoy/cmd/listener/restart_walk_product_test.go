package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

const (
	walkSessionID = "ses_walk"
	walkMachine   = "walk-machine"
	walkStream    = "walk-stream"
	walkStill     = "ses_still"
)

type walkProduct struct {
	world    *walkWorld
	relays   *sessionRelays
	delivery *sessionDelivery
	now      time.Time
	causes   []string
	records  []walkWriter
	raised   []walkWriter
	sent     map[*walkCreate]*bus.SentCreate
	release  func()
	still    *relayLooks
	kept     bool
}

func newWalkProduct(w *walkWorld) *walkProduct {
	p := &walkProduct{world: w, now: w.at, sent: map[*walkCreate]*bus.SentCreate{}, release: func() {}}
	p.delivery = &sessionDelivery{}
	p.relays = &sessionRelays{delivery: p.delivery, log: &relayLog{logger: logging.NewWithWriter(walkMachine, p), processID: "walk"}}
	looks := &p.relays.looks
	looks.keepEnded = time.Minute
	looks.relayed = func(entry session.SessionEntry) bool { return entry.MachineID == walkMachine }
	looks.recorded = func(sessionID string) bool { return sessionID == walkStill || w.entry != walkEnded }
	looks.relays = func(sessionID string) (bool, relayCancelReason, uint64) {
		switch {
		case sessionID == walkStill:
			return true, relayCancelUnknown, 0
		case !w.bound:
			return false, relayCancelTermEnded, 0
		case w.entry == walkEnded:
			return false, relayCancelSessionGone, 0
		case w.entry == walkElsewhere:
			return false, relayCancelNotOurs, 0
		}
		return true, relayCancelUnknown, w.order
	}
	looks.restarted = func(cause string) { p.causes = append(p.causes, cause) }
	looks.write = p.relays.log.consumersRecreated
	p.delivery.looks = looks
	p.still = looks.relayBegins(walkStill, walkStill)
	looks.look(walkStill, consumerLook{by: lookRepair, start: bus.SessionConsumerStart{Name: walkStill, CreatedAt: time.Unix(1, 0)}})
	return p
}

func (p *walkProduct) disturbs() []string {
	looks := &p.relays.looks
	seen := looks.seen[walkStill]
	switch {
	case p.kept:
		return []string{"the listener did not forget every session"}
	case seen == nil || !seen.created.Equal(time.Unix(1, 0)) || len(p.still.owed) > 0 || looks.latest[walkStill] != p.still || !looks.listStands(walkStill, "", time.Time{}):
		return []string{"another session's looks changed"}
	}
	return nil
}

func (p *walkProduct) Write(line []byte) (int, error) {
	records := &p.records
	switch {
	case bytes.Contains(line, []byte(relayEventBoundaryRaised)):
		records = &p.raised
	case !bytes.Contains(line, []byte(relayEventConsumerRecreated)):
		return len(line), nil
	}
	var record struct {
		Relay    string `json:"relay_id"`
		Run      string `json:"run_id"`
		Reading  uint64 `json:"last_seq"`
		Boundary uint64 `json:"boundary"`
	}
	if err := json.Unmarshal(line, &record); err != nil {
		return 0, err
	}
	*records = append(*records, walkWriter{relay: record.Relay, run: record.Run, reading: record.Reading, boundary: record.Boundary})
	return len(line), nil
}

func (p *walkProduct) drain() (causes []string, records []walkWriter) {
	causes, records = p.causes, p.records
	p.causes, p.records = nil, nil
	return causes, records
}

func (p *walkProduct) ticks() {
	p.now = p.world.at
}

func (p *walkProduct) plan(create *walkCreate) bus.SessionConsumerStart {
	return bus.SessionConsumerStart{Created: true, Name: create.name, StreamID: walkStream, LastSeq: create.reading, Gap: create.gap}
}

func (p *walkProduct) steps(a walkAnswer) (steps []bus.SessionConsumerStep) {
	for _, step := range a.steps {
		switch step.kind {
		case walkFound:
			steps = append(steps, bus.SessionConsumerStep{Kind: bus.ConsumerFound, Name: step.consumer.name, CreatedAt: step.consumer.created})
		case walkNone:
			steps = append(steps, bus.SessionConsumerStep{Kind: bus.ConsumerMissing, Open: step.open})
		case walkBegan:
			if !step.unsure {
				steps = append(steps, bus.SessionConsumerStep{Kind: bus.ConsumerReplaced, Prior: bus.SessionConsumerStart{Redeliver: step.awaiting, PriorCreated: step.consumer.created}})
			}
		case walkSent:
			sent := &bus.SentCreate{Plan: p.plan(step.create)}
			sent.Sends()
			p.sent[step.create] = sent
			steps = append(steps, bus.SessionConsumerStep{Kind: bus.ConsumerCreateSent, Create: sent})
		case walkMade:
			p.sent[step.create].Answers(&jetstream.ConsumerInfo{Created: step.consumer.created}, nil)
		case walkRefused:
			p.sent[step.create].Answers(nil, &jetstream.APIError{Code: 400, ErrorCode: jetstream.JSErrCodeConsumerExists})
		case walkDisowned:
			p.sent[step.create].Disown()
		}
	}
	return steps
}

func (p *walkProduct) start(a walkAnswer) (start bus.SessionConsumerStart) {
	switch {
	case a.ends == nil:
		return start
	case a.planned != nil:
		start = p.plan(a.planned)
	case a.created:
		start = bus.SessionConsumerStart{Created: true, Name: a.ends.name}
	default:
		start = bus.SessionConsumerStart{Name: a.ends.name, StreamID: walkStream, LastSeq: a.reading, Redeliver: a.putsBack}
	}
	start.CreatedAt = a.ends.created
	return start
}

func (p *walkProduct) lists() { p.release = p.relays.looks.holdCalls() }

func (p *walkProduct) dropsList() { p.release() }

func (p *walkProduct) listIsTrue(listed *walkConsumer) bool {
	if listed == nil {
		return p.relays.looks.listStands(walkSessionID, "", time.Time{})
	}
	return p.relays.looks.listStands(walkSessionID, listed.name, listed.created)
}

func (p *walkProduct) runs(previous *relayRun, id string) *relayRun {
	next := &relayRun{id: id, sessionID: walkSessionID, cancel: func(error) {}}
	p.relays.relayFor(walkSessionID, previous, next, relayStartRegistration)
	return next
}

func (p *walkProduct) stops(run *relayRun, cause relayCancelReason) {
	if ended := run.stop(context.Background(), cause); ended != relayCancelNewEpoch {
		p.relays.endRelayOf(run, ended)
	}
}

func (p *walkProduct) exits(run *relayRun, cause relayCancelReason) { p.relays.runExited(run, cause) }

func (p *walkProduct) looks(run *walkRun) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	if run.stopped != relayCancelUnknown {
		cancel(run.stopped)
	}
	start := p.start(run.passing.a)
	start.Steps = run.passing.steps
	var err error
	switch a := run.passing.a; {
	case a.given:
	case a.notFound:
		err = bus.ErrSessionConsumerNotFound
	case a.ends != nil:
		err = &bus.UnconfirmedCreateError{Start: start}
	default:
		err = errors.New("the call failed")
	}
	p.relays.looked(ctx, run.run, start, err)
}

func (p *walkProduct) starts(run *walkRun) (boundary uint64, gap bool, raised []walkWriter) {
	p.raised = nil
	started := p.relays.relayStarted(run.run, p.start(run.passing.a))
	return run.run.relay.positions[walkStream].boundary, started.Gap, p.raised
}

func (p *walkProduct) replaced(entry walkEntry) *session.SessionEntry {
	switch entry {
	case walkHere:
		return &session.SessionEntry{MachineID: walkMachine}
	case walkElsewhere:
		return &session.SessionEntry{MachineID: "another-machine"}
	}
	return nil
}

func (p *walkProduct) hears(change walkChange) {
	heard := session.Change{SessionID: walkSessionID, Entry: p.replaced(change.entry), Order: change.order}
	p.relays.looks.changed(heard, func() time.Time { return p.now })
}

func (p *walkProduct) registers(a walkAnswer, before walkEntry, written bool) {
	look := &consumerLook{by: lookRegistration, steps: p.steps(a)}
	if a.given {
		look.start = p.start(a)
	}
	if !written {
		p.delivery.unregistered(walkSessionID, look)
		return
	}
	p.relays.looks.registered(walkSessionID, p.replaced(before), look)
}

func (p *walkProduct) joins(before walkEntry) {
	p.relays.looks.registered(walkSessionID, p.replaced(before), nil)
}

func (p *walkProduct) slowEnds(a walkAnswer) {
	p.steps(a)
	look := consumerLook{by: lookRegistration, steps: []bus.SessionConsumerStep{{Kind: bus.ConsumerCreateSent}}}
	if a.given {
		look.start = p.start(a)
	}
	p.relays.looks.calls(walkSessionID, look)
}

func (p *walkProduct) repairs(a walkAnswer, by consumerLooker) {
	p.relays.looks.look(walkSessionID, consumerLook{by: by, steps: p.steps(a), start: p.start(a)})
}

func (p *walkProduct) deletes(a walkAnswer) {
	p.relays.looks.look(walkSessionID, consumerLook{by: lookDelete, steps: p.steps(a)})
}

func (p *walkProduct) frames(run *relayRun) { run.relay.gaps = nil }

func (p *walkProduct) forgets() { p.relays.looks.forget(walkSessionID) }

func (p *walkProduct) forgetsAll() {
	still := p.relays.looks.seen[walkStill]
	p.relays.looks.forgetAll()
	p.kept = p.relays.looks.seen[walkStill] != nil
	p.relays.looks.seen[walkStill] = still
}

func (p *walkProduct) prunes() {
	p.now = p.now.Add(time.Hour)
	p.relays.looks.prune(p.now)
}

func (p *walkProduct) remembers() (consumer, runs, ran bool) {
	looks := &p.relays.looks
	relay := looks.latest[walkSessionID]
	return looks.remembers(walkSessionID), relay.running(), relay != nil
}
