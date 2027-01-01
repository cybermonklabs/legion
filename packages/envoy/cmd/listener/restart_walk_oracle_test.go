package main

import (
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

type walkWriter struct {
	relay, run        string
	reading, boundary uint64
}

type walkReason struct {
	cause   string
	names   *walkPass
	reading uint64
}

type walkBegun struct {
	pass     *walkPass
	awaiting bool
	sure     bool
	at       uint64
	old      *walkConsumer
	made     *walkConsumer
	before   *walkBegun
}

type walkRelayState struct {
	id       string
	started  bool
	boundary uint64
	open     []*walkCreate
	raises   []uint64
	untold   bool
	must     bool
	may      bool
	ended    bool
	last     walkWriter
	before   []walkWriter
	later    []*walkRelayState
}

type walkDebt struct {
	right []walkReason
	relay *walkRelayState
}

type walkSentAt struct {
	create *walkCreate
	at     uint64
}

type walkOracle struct {
	mode     walkMode
	looked   bool
	last     *walkConsumer
	lookedAt uint64
	none     bool
	missing  bool
	noneAt   uint64
	began    *walkBegun
	sent     []walkSentAt
	owed     []walkDebt
	ended    bool
	begun    bool
	seen     uint64
	mine     []*walkCreate
	ran      walkWriter
	earlier  walkWriter
	relay    *walkRelayState
	relays   []*walkRelayState
}

func (o *walkOracle) begins(relay string) *walkRelayState {
	o.relay = &walkRelayState{id: relay, raises: []uint64{0}, before: o.writers(nil)}
	for _, earlier := range o.relays {
		earlier.later = append(earlier.later, o.relay)
	}
	o.relays = append(slices.Clone(o.relays), o.relay)
	o.owed = slices.Clone(o.owed)
	for i := range o.owed {
		if o.owed[i].relay == nil {
			o.owed[i].relay = o.relay
		}
	}
	return o.relay
}

func (o *walkOracle) forget() {
	o.looked, o.last, o.none, o.missing, o.began, o.sent, o.ended, o.begun = false, nil, false, false, nil, nil, false, false
	o.letsGo()
}

func (o *walkOracle) recordEnds() {
	if o.ran != (walkWriter{}) {
		o.earlier = o.ran
	}
	o.ran = walkWriter{}
}

func (o *walkOracle) returns() {
	o.last, o.none, o.missing, o.began, o.sent, o.ended = nil, false, false, nil, nil, false
	o.letsGo()
}

func (o *walkOracle) letsGo() {
	for _, create := range o.mine {
		create.letGo = true
	}
	o.mine = nil
}

func (o *walkOracle) learns(step walkStep, now uint64, relay *walkRelayState) {
	switch step.kind {
	case walkNone:
		if step.open && o.began != nil && o.began.made == nil {
			o.began.at = now
			return
		}
		o.began, o.missing, o.noneAt = nil, true, now
	case walkBegan:
		before := o.began
		if before != nil && before.made != nil {
			before = nil
		}
		o.began = &walkBegun{pass: step.pass, awaiting: step.awaiting, sure: !step.unsure, at: now, old: step.consumer, before: before}
	case walkSent:
		step.create.ends = o.began
		o.mine = append(slices.Clone(o.mine), step.create)
		o.sent = append(slices.Clone(o.sent), walkSentAt{create: step.create, at: now})
		if relay != nil {
			relay.open = append(slices.Clone(relay.open), step.create)
		}
	case walkMade:
		if ends := step.create.ends; ends != nil && ends.made == nil {
			ends.made, ends.at, step.consumer.ends = step.consumer, now, ends
		}
	}
}

func (o *walkOracle) settles() {
	o.sent = slices.DeleteFunc(slices.Clone(o.sent), func(sent walkSentAt) bool { return sent.create.known || o.mode == walkFresh })
	for _, r := range o.relays {
		for _, create := range r.open {
			if create.known && create.made != nil {
				r.must = r.must || create.gap
				r.raises = raised(r.raises, []uint64{create.reading})
			}
		}
		r.open = slices.DeleteFunc(slices.Clone(r.open), func(create *walkCreate) bool { return create.known })
	}
}

func raised(before, by []uint64) (both []uint64) {
	for _, a := range before {
		for _, b := range by {
			both = append(both, max(a, b))
		}
	}
	slices.Sort(both)
	return slices.Compact(both)
}

func (o *walkOracle) reasons(c *walkConsumer, now uint64) []walkReason {
	of := func(made *walkCreate, began *walkBegun) (reason walkReason) {
		if made != nil {
			reason.reading = made.reading
		}
		switch {
		case began != nil:
			reason.names = began.pass
		case made != nil:
			reason.names = made.pass
		}
		switch {
		case made != nil && made.by == walkRepair:
			reason.cause = consumerRestartRepair
		case began != nil && began.awaiting:
			reason.cause = consumerRestartRedeliver
		case began != nil:
			reason.cause = metrics.Other
		case o.missing && o.noneAt <= now:
			reason.cause = consumerRestartLost
		default:
			reason.cause = metrics.Other
		}
		return reason
	}
	by, began := c.by, c.ends
	if by != nil && by.letGo {
		by, began = nil, nil
	}
	var right []walkReason
	if began == nil && o.began != nil && o.began.made == nil && !(by != nil && by.known) {
		began = o.began
	}
	for ; began != nil && (began.old == c || !began.sure); began = began.before {
		if began.old != c {
			right = append(right, of(by, began))
		}
	}
	right = append(right, of(by, began))
	if o.mode == walkFixed {
		for _, sent := range o.sent {
			if sent.create != by && !sent.create.known {
				right = append(right, of(sent.create, began))
			}
		}
	}
	return right
}

func (o *walkOracle) finds(c *walkConsumer, now uint64, relay *walkRelayState) (right []walkReason) {
	if now < o.lookedAt {
		return nil
	}
	o.lookedAt = now
	if relay == nil || relay.ended {
		relay = o.relay
	}
	if relay != nil {
		relay.closes(o.mode, c)
	}
	if o.last != c && (o.last != nil || o.none) {
		right = o.reasons(c, now)
		o.owed = append(slices.Clone(o.owed), walkDebt{right: right, relay: relay})
	}
	o.letsGo()
	c.by, c.ends, o.last, o.none, o.missing = nil, nil, c, false, o.missing && o.noneAt > now
	if o.began != nil && o.began.at <= now {
		o.began = nil
	}
	o.sent = slices.DeleteFunc(slices.Clone(o.sent), func(sent walkSentAt) bool { return sent.at <= now })
	return right
}

func (o *walkOracle) passEndsOnNone(now uint64) {
	if now >= o.lookedAt {
		o.lookedAt, o.none = now, true
	}
}

func (o *walkOracle) relayFoundNone(now uint64) {
	if now >= o.lookedAt {
		o.lookedAt, o.none, o.missing, o.noneAt, o.began = now, true, true, now, nil
	}
}

func (r *walkRelayState) closes(mode walkMode, c *walkConsumer) {
	var floor uint64
	var doubts []*walkCreate
	found, lands := false, false
	for _, create := range r.open {
		switch {
		case create.made != nil && (create.known || mode == walkFresh && create.made == c):
			floor, r.must = max(floor, create.reading), r.must || create.gap
		case create.known:
		case mode == walkFixed || create.made != nil:
			doubts = append(doubts, create)
			found = found || create.made == c && create.gap
			lands = lands || create.made == c
		}
	}
	raises := []uint64{floor}
	if lands {
		raises, r.must = nil, r.must || found && !slices.ContainsFunc(doubts, func(create *walkCreate) bool { return !create.gap })
	}
	for _, doubt := range doubts {
		raises, r.may = append(raises, max(floor, doubt.reading)), r.may || doubt.gap
	}
	r.open, r.raises = nil, raised(r.raises, raises)
}

func (o *walkOracle) starts(r *walkRelayState, a walkAnswer, pass walkPass, boundary uint64, gap bool, raised []walkWriter) (wrong []string) {
	r.closes(o.mode, a.ends)
	base := a.reading
	if r.started {
		base = r.boundary
	}
	var raise []walkWriter
	if !a.created && boundary > base {
		raise = []walkWriter{{relay: pass.relay, run: pass.run, reading: a.reading, boundary: boundary}}
	}
	if !slices.Equal(raised, raise) {
		wrong = append(wrong, fmt.Sprintf("the start wrote the raises %+v, want %+v", raised, raise))
	}
	if a.putsBack {
		base = max(base, a.reading)
	}
	right := make([]uint64, len(r.raises))
	for i, raise := range r.raises {
		right[i] = max(base, raise)
	}
	if !slices.Contains(right, boundary) {
		wrong = append(wrong, fmt.Sprintf("the boundary is %d, want one of %v", boundary, right))
	}
	must := r.untold || r.must
	if may := must || r.may; must && !gap || gap && !may {
		wrong = append(wrong, fmt.Sprintf("the start tells a gap: %t, want %t", gap, must))
	}
	r.started, r.boundary, r.untold, r.must, r.may, r.raises = true, boundary, gap, false, false, []uint64{0}
	r.last = walkWriter{relay: pass.relay, run: pass.run, reading: a.reading, boundary: boundary}
	for _, later := range r.later {
		if later.started {
			return wrong
		}
		later.before = []walkWriter{r.last}
	}
	o.ran = r.last
	return wrong
}

func (o *walkOracle) relayEnds(relay *walkRelayState) {
	relay.ended = true
	o.relays = slices.DeleteFunc(slices.Clone(o.relays), func(r *walkRelayState) bool { return r == relay })
	if o.relay == relay {
		o.relay = nil
	}
}

func (o *walkOracle) counted(right [][]walkReason, causes []string) (wrong []string) {
	first := len(o.owed) - len(right)
	if len(causes) != len(right) {
		want := make([]string, len(right))
		for i, answers := range right {
			want[i] = answers[0].cause
		}
		o.owed = o.owed[:first]
		return []string{fmt.Sprintf("counted %v, want %v", causes, want)}
	}
	for i, answers := range right {
		chosen := slices.DeleteFunc(slices.Clone(answers), func(r walkReason) bool { return r.cause != causes[i] })
		if len(chosen) == 0 {
			wrong = append(wrong, fmt.Sprintf("counted %s, want %s", causes[i], answers[0].cause))
			chosen = answers
		}
		o.owed[first+i].right = chosen
	}
	return wrong
}

func (r walkReason) record(writer walkWriter) walkWriter {
	if r.reading != 0 {
		writer.reading = r.reading
	}
	if r.names != nil {
		writer.relay, writer.run = r.names.relay, r.names.run
	}
	return writer
}

func (o *walkOracle) writers(relay *walkRelayState) []walkWriter {
	switch {
	case relay != nil && relay.started:
		return []walkWriter{relay.last}
	case relay != nil:
		return relay.before
	case o.ran != (walkWriter{}):
		return []walkWriter{o.ran}
	}
	return []walkWriter{{}, o.earlier}
}

func (o *walkOracle) wrote(records []walkWriter, relay *walkRelayState, writers []walkWriter) (wrong []string) {
	var due, rest []walkDebt
	for _, debt := range o.owed {
		if debt.relay == relay {
			due = append(due, debt)
		} else {
			rest = append(rest, debt)
		}
	}
	o.owed = rest
	if len(records) != len(due) {
		return []string{fmt.Sprintf("wrote %d records, want %d", len(records), len(due))}
	}
	for _, got := range records {
		var right []walkWriter
		written := slices.IndexFunc(due, func(debt walkDebt) bool {
			for _, reason := range debt.right {
				for _, writer := range writers {
					right = append(right, reason.record(writer))
				}
			}
			return slices.Contains(right, got)
		})
		if written < 0 {
			wrong = append(wrong, fmt.Sprintf("the record says %+v, want one of %+v", got, right))
			written = 0
		}
		due = slices.Delete(due, written, written+1)
	}
	return wrong
}
