package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

const (
	walkSessionID = "ses_walk"
	walkMachine   = "walk-machine"
	walkStream    = "walk-stream"
)

// walkProduct is this listener's own code behind the walk: its relays, their record and its looks,
// with each answer of the bus handed to them as the listener's calls hand it.
type walkProduct struct {
	world    *walkWorld
	relays   *sessionRelays
	delivery *sessionDelivery
	run      *relayRun
	now      time.Time
	causes   []string
	records  []walkWriter
	slow     *consumerCreate
}

func newWalkProduct(w *walkWorld) *walkProduct {
	p := &walkProduct{world: w, now: w.at}
	p.delivery = &sessionDelivery{}
	p.relays = &sessionRelays{delivery: p.delivery, log: &relayLog{logger: logging.NewWithWriter(walkMachine, p), processID: "walk"}}
	looks := &p.relays.looks
	looks.keepEnded = time.Minute
	looks.relayed = func(entry session.SessionEntry) bool { return entry.MachineID == walkMachine }
	looks.relays = func(string) (bool, relayCancelReason, uint64) {
		switch {
		case !w.bound:
			return false, relayCancelBindingLost, 0
		case w.entry == walkEnded:
			return false, relayCancelSessionGone, w.revision
		case w.entry == walkElsewhere:
			return false, relayCancelNotOurs, w.revision
		}
		return true, relayCancelUnknown, w.revision
	}
	looks.restarted = func(cause string) { p.causes = append(p.causes, cause) }
	looks.write = p.relays.log.consumersRecreated
	p.delivery.looks = looks
	return p
}

// Write takes the relay log's lines and keeps its consumer_recreated records.
func (p *walkProduct) Write(line []byte) (int, error) {
	if !bytes.Contains(line, []byte(relayEventConsumerRecreated)) {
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
	p.records = append(p.records, walkWriter{relay: record.Relay, run: record.Run, reading: record.Reading, boundary: record.Boundary})
	return len(line), nil
}

func (p *walkProduct) drain() (causes []string, records []walkWriter) {
	causes, records = p.causes, p.records
	p.causes, p.records = nil, nil
	return causes, records
}

func (p *walkProduct) mark() uint64 { return p.delivery.mark() }

func (p *walkProduct) ticks(tick uint64) {
	p.delivery.marks.Store(tick - 1)
	p.now = p.world.at
}

func (p *walkProduct) plan(create *walkCreate) bus.SessionConsumerStart {
	return bus.SessionConsumerStart{Created: true, Name: create.name, StreamID: walkStream, LastSeq: create.reading, Gap: create.by == walkRelay}
}

func (p *walkProduct) steps(a walkAnswer) (steps []bus.SessionConsumerStep) {
	for _, step := range a.steps {
		switch step.kind {
		case walkFound:
			steps = append(steps, bus.SessionConsumerStep{Kind: bus.ConsumerFound, CreatedAt: step.consumer.created})
		case walkNone:
			steps = append(steps, bus.SessionConsumerStep{Kind: bus.ConsumerMissing})
		case walkTried, walkBegan:
			steps = append(steps, bus.SessionConsumerStep{Kind: bus.ConsumerReplaced, Plan: bus.SessionConsumerStart{Created: true, Redeliver: step.awaiting}})
		case walkSent:
			steps = append(steps, bus.SessionConsumerStep{Kind: bus.ConsumerCreateSent, Plan: p.plan(step.create)})
		case walkMade:
			steps = append(steps, bus.SessionConsumerStep{Kind: bus.ConsumerMade, CreatedAt: step.consumer.created})
		case walkDisowned:
		case walkRefused:
			steps = append(steps, bus.SessionConsumerStep{Kind: bus.ConsumerCreateRefused})
		}
	}
	return steps
}

// start is the start that the call returns, or the one that its UnconfirmedCreateError holds.
func (p *walkProduct) start(a walkAnswer) (start bus.SessionConsumerStart) {
	switch {
	case a.ends == nil:
		return start
	case a.planned != nil:
		start = p.plan(a.planned)
	case a.created:
		start = bus.SessionConsumerStart{Created: true, Name: a.ends.name}
	default:
		start = bus.SessionConsumerStart{Name: a.ends.name, StreamID: walkStream, LastSeq: a.reading}
	}
	start.CreatedAt = a.ends.created
	return start
}

func (p *walkProduct) runs(id string) {
	next := &relayRun{id: id, sessionID: walkSessionID}
	p.relays.relayFor(walkSessionID, p.run, next, relayStartRegistration)
	p.run = next
}

func (p *walkProduct) relayID() string { return p.run.relay.id }

func (p *walkProduct) exits(cause relayCancelReason) {
	p.relays.runExited(p.run, cause)
	p.run = nil
}

func (p *walkProduct) answer(pass *walkPassing) (start bus.SessionConsumerStart) {
	start = p.start(pass.a)
	start.Steps = p.steps(pass.a)
	return start
}

// looks is what sessionRelays.restart does with an answer while it holds the session's lock.
func (p *walkProduct) looks(pass *walkPassing) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	if pass.told {
		cancel(relayCancelNotOurs)
	}
	start := p.answer(pass)
	var err error
	switch a := pass.a; {
	case a.given:
	case a.notFound:
		err = bus.ErrSessionConsumerNotFound
	case a.ends != nil:
		err = &bus.UnconfirmedCreateError{Start: start}
	default:
		err = errors.New("the call failed")
	}
	p.relays.looked(ctx, pass.run, pass.mark, start, err)
}

// starts is what it does once it let the lock go.
func (p *walkProduct) starts(pass *walkPassing) (boundary uint64, gap bool) {
	started := p.relays.relayStarted(pass.run, p.answer(pass))
	return pass.run.relay.positions[walkStream].boundary, started.Gap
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
	heard := session.Change{SessionID: walkSessionID, Entry: p.replaced(change.entry), Revision: change.revision}
	p.relays.looks.changed(heard, func() time.Time { return p.now })
}

// registers is what registerPass does with the outcome of consumerFor: the look once the entry is
// written, and otherwise what the call began.
func (p *walkProduct) registers(a walkAnswer, before walkEntry, written bool) {
	look := &consumerLook{by: lookRegistration, at: p.mark(), steps: p.steps(a)}
	if a.given {
		look.start = p.start(a)
	}
	if !written {
		p.delivery.unregistered(walkSessionID, look)
		return
	}
	p.relays.looks.registered(walkSessionID, p.replaced(before), look)
}

// registersSlowly is a registration that answers before its create ends.
func (p *walkProduct) registersSlowly(a walkAnswer, create *walkCreate, before walkEntry) {
	steps := p.steps(a)
	p.slow = &consumerCreate{start: p.plan(create), steps: steps, told: len(steps)}
	p.relays.looks.registered(walkSessionID, p.replaced(before), &consumerLook{by: lookRegistration, at: p.mark(), steps: steps})
}

// slowEnds is what runCreate records of the create, before it takes the create out of flight.
func (p *walkProduct) slowEnds(a walkAnswer) {
	p.slow.steps = append(p.slow.steps[:len(p.slow.steps):len(p.slow.steps)], p.steps(a)...)
	p.slow.landedAt = p.mark()
	if a.given {
		p.slow.landed = p.start(a)
		return
	}
	p.slow.err = errors.New("the create failed")
}

func (p *walkProduct) lands() {
	p.relays.looks.look(walkSessionID, p.slow.landing())
	p.slow = nil
}

func (p *walkProduct) repairs(a walkAnswer, by consumerLooker) {
	p.relays.looks.look(walkSessionID, consumerLook{by: by, at: p.mark(), steps: p.steps(a), start: p.start(a)})
}

func (p *walkProduct) deletes(a walkAnswer) {
	p.relays.looks.look(walkSessionID, consumerLook{by: lookDelete, at: p.mark(), steps: p.steps(a)})
}

// frames is a frame that tells the session the gap its relay holds.
func (p *walkProduct) frames() { p.run.relay.gapStream = "" }

func (p *walkProduct) forgets()    { p.relays.looks.forget(walkSessionID) }
func (p *walkProduct) forgetsAll() { p.relays.looks.forgetAll() }

func (p *walkProduct) prunes() {
	p.now = p.now.Add(time.Hour)
	p.relays.looks.prune(p.now)
}

func (p *walkProduct) remembers() (consumer, run bool) {
	_, ran := p.relays.looks.ran[walkSessionID]
	return p.relays.looks.remembers(walkSessionID), ran
}
