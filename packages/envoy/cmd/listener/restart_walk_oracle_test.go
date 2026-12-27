package main

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/metrics"
)

// The oracle of the restart walk, from the words of R1, R2 and R7. The cause of a count and the
// relay and run that its record names follow who began the replacement. The boundary and the
// reading follow whose create made the consumer.
//
// Under fixed names every consumer has the same name. So while a create of this listener has no
// answer, the listener cannot tell its consumer from another process's, and a server can answer a
// create with an equal consumer that another process made. In both cases the oracle allows both
// answers.

type walkWriter struct {
	relay, run        string
	reading, boundary uint64
}

// walkReason is one right answer for one count: its cause, the pass that its record names (nil for
// the pass that writes it) and the reading its record has (0 for the writer's).
type walkReason struct {
	cause   string
	names   *walkPass
	reading uint64
}

// walkBegun is a replacement that a pass of this listener's relay began. It explains one consumer:
// the one that its own create was answered with, or else the first that a look finds. Where that is
// the old consumer again, the replacement did not happen. sure is false where the pass got no answer
// to the reservation, so it cannot know that it began. at is when the listener last learned of the
// replacement: a consumer that was read before that does not end it.
type walkBegun struct {
	pass     *walkPass
	awaiting bool
	sure     bool
	at       uint64
	made     *walkConsumer
}

// walkRelayState is what one relay owes its next start. Every create of the relay reads a gap here,
// and no other reading has one.
type walkRelayState struct {
	id       string
	started  bool
	boundary uint64
	open     []*walkCreate
	raises   []uint64
	untold   bool
	must     bool
	may      bool
	last     walkWriter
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
	owed     [][]walkReason
	ended    bool
	gone     bool
	recordAt uint64
	ran      walkWriter
	earlier  walkWriter
	relay    *walkRelayState
	orphan   bool
}

func (o *walkOracle) begins(relay string) { o.relay = &walkRelayState{id: relay, raises: []uint64{0}} }

func (o *walkOracle) forget() {
	o.looked, o.last, o.none, o.missing, o.began, o.sent = false, nil, false, false, nil, nil
	if o.ended {
		o.outlives(o.ran)
		o.ended, o.gone = false, true
	}
}

// outlives ends the runs of a session whose record ended. A record written after that, and before a
// relay runs again, names the last run or none.
func (o *walkOracle) outlives(last walkWriter) {
	if last != (walkWriter{}) {
		o.earlier = last
	}
	o.ran = walkWriter{}
}

// returns is the first look after the session came back: it compares with nothing.
func (o *walkOracle) returns() {
	o.last, o.none, o.missing, o.began, o.sent, o.ended = nil, false, false, nil, nil, false
}

// learns takes what a call read and did, also where the call is no look.
func (o *walkOracle) learns(step walkStep, now uint64) {
	switch step.kind {
	case walkNone:
		if step.open && o.began != nil && o.began.made == nil {
			o.began.at = now
			return
		}
		o.began, o.missing, o.noneAt = nil, true, now
	case walkBegan:
		o.began = &walkBegun{pass: step.pass, awaiting: step.awaiting, sure: !step.unsure, at: now}
	case walkSent:
		step.create.ends = o.began
		o.sent = append(slices.Clone(o.sent), walkSentAt{create: step.create, at: now})
		if step.create.by == walkRelay && o.relay != nil {
			o.relay.open = append(slices.Clone(o.relay.open), step.create)
		}
	case walkMade:
		if ends := step.create.ends; ends != nil && ends == o.began && ends.made == nil {
			ends.made, ends.at = step.consumer, now
		}
	}
}

// settles drops the creates that have an end from those in doubt, once an event is over.
func (o *walkOracle) settles() {
	o.sent = slices.DeleteFunc(slices.Clone(o.sent), func(sent walkSentAt) bool { return sent.create.known || o.mode == walkFresh })
	if r := o.relay; r != nil {
		for _, create := range r.open {
			if create.known && create.made != nil {
				r.must = true
				r.raises = raised(r.raises, []uint64{create.reading})
			}
		}
		r.open = slices.DeleteFunc(slices.Clone(r.open), func(create *walkCreate) bool { return create.known })
	}
}

// raised is each reading that is right where one of before and one of by are.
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
	of := func(made *walkCreate, explains bool) (reason walkReason) {
		if made != nil {
			reason.reading = made.reading
		}
		switch {
		case explains:
			reason.names = o.began.pass
		case made != nil:
			reason.names = made.pass
		}
		switch {
		case made != nil && made.by == walkRepair:
			reason.cause = consumerRestartRepair
		case explains && o.began.awaiting:
			reason.cause = consumerRestartRedeliver
		case explains:
			reason.cause = metrics.Other
		case o.missing && o.noneAt <= now || o.none:
			reason.cause = consumerRestartLost
		default:
			reason.cause = metrics.Other
		}
		return reason
	}
	explains := o.began != nil && (o.began.made == nil || o.began.made == c)
	right := []walkReason{of(c.by, explains)}
	if explains && !o.began.sure {
		right = append(right, of(c.by, false))
	}
	if o.mode == walkFixed {
		for _, sent := range o.sent {
			if sent.create != c.by && !sent.create.known {
				right = append(right, of(sent.create, explains))
			}
		}
	}
	return right
}

// finds is a look that finds c, read at the moment now. It returns the right answers where the look
// counts, and nil where it counts nothing.
func (o *walkOracle) finds(c *walkConsumer, now uint64) (right []walkReason) {
	if now < o.lookedAt {
		return nil
	}
	o.lookedAt = now
	if o.relay != nil {
		o.relay.closes(o.mode, c)
	}
	if o.last != c && (o.last != nil || o.none) {
		right = o.reasons(c, now)
		o.owed = append(o.owed, right)
	}
	c.by, o.last, o.none, o.missing = nil, c, false, o.missing && o.noneAt > now
	if o.began != nil && o.began.at <= now {
		o.began = nil
	}
	o.sent = slices.DeleteFunc(slices.Clone(o.sent), func(sent walkSentAt) bool { return sent.at <= now })
	return right
}

func (o *walkOracle) relayFoundNone(now uint64) {
	if now >= o.lookedAt {
		o.lookedAt, o.none, o.noneAt, o.began = now, true, now, nil
	}
}

// closes ends the relay's open creates at the first look, or start, that finds a consumer. The next
// start raises the boundary to the reading of each that made a consumer, and tells its gap.
func (r *walkRelayState) closes(mode walkMode, c *walkConsumer) {
	var floor uint64
	var doubts []uint64
	found := false
	for _, create := range r.open {
		switch {
		case create.made != nil && (create.known || mode == walkFresh && create.made == c):
			floor, r.must = max(floor, create.reading), true
		case create.known:
		case mode == walkFixed || create.made != nil:
			doubts = append(doubts, create.reading)
			found = found || create.made == c
		}
	}
	raises := []uint64{floor}
	if found {
		raises, r.must = nil, true
	}
	for _, doubt := range doubts {
		raises, r.may = append(raises, max(floor, doubt)), true
	}
	r.open, r.raises = nil, raised(r.raises, raises)
}

func (o *walkOracle) starts(a walkAnswer, pass walkPass, boundary uint64, gap bool) (wrong []string) {
	r := o.relay
	r.closes(o.mode, a.ends)
	base := a.reading
	if r.started {
		base = r.boundary
	}
	right := make([]uint64, len(r.raises))
	for i, raise := range r.raises {
		right[i] = max(base, raise)
	}
	if !slices.Contains(right, boundary) {
		wrong = append(wrong, fmt.Sprintf("the boundary is %d, want one of %v", boundary, right))
	}
	must := r.untold || r.must
	if may := must || r.may || o.orphan; must && !gap || gap && !may {
		wrong = append(wrong, fmt.Sprintf("the start tells a gap: %t, want %t", gap, must))
	}
	if gap {
		o.orphan = false
	}
	r.started, r.boundary, r.untold, r.must, r.may, r.raises = true, boundary, gap, false, false, []uint64{0}
	r.last = walkWriter{relay: pass.relay, run: pass.run, reading: a.reading, boundary: boundary}
	o.ran = r.last
	return wrong
}

// writer is what a record names where no pass of its own does: the relay that runs, or the last that
// ran.
func (o *walkOracle) writer() walkWriter {
	if o.relay != nil && o.relay.started {
		return o.relay.last
	}
	return o.ran
}

// relayEnds ends the relay. A gap that it did not tell can be told by the next relay, or by none.
func (o *walkOracle) relayEnds() (writer walkWriter) {
	writer = o.writer()
	r := o.relay
	if r.started {
		o.ran = r.last
	}
	if r.started && o.gone {
		o.outlives(r.last)
	}
	o.orphan = o.orphan || r.untold || r.must || r.may || len(r.open) > 0
	o.relay = nil
	return writer
}

// counted compares the causes that the product counted in one event with the right ones, and keeps
// for each count only the answers of the cause that the product chose.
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
		o.owed[first+i] = chosen
	}
	return wrong
}

// record is the record that is right for this answer where this writer writes it.
func (r walkReason) record(writer walkWriter) walkWriter {
	if r.reading != 0 {
		writer.reading = r.reading
	}
	if r.names != nil {
		writer.relay, writer.run = r.names.relay, r.names.run
	}
	return writer
}

// wrote compares the records that the product wrote in one event with those owed. all says that no
// count may stay without its record: the relay started or ended, or no relay is left to write it.
// Where no relay ran since the session's record began, a record names the last that ran before, or
// none.
func (o *walkOracle) wrote(records []walkWriter, writer walkWriter, all bool) (wrong []string) {
	if len(records) > len(o.owed) || all && len(records) < len(o.owed) {
		wrong = append(wrong, fmt.Sprintf("wrote %d records, want %d", len(records), len(o.owed)))
		o.owed = nil
		return wrong
	}
	for _, got := range records {
		var right []walkWriter
		written := slices.IndexFunc(o.owed, func(owed []walkReason) bool {
			for _, reason := range owed {
				right = append(right, reason.record(writer))
				if writer == (walkWriter{}) {
					right = append(right, reason.record(o.earlier))
				}
			}
			return slices.Contains(right, got)
		})
		if written < 0 {
			wrong = append(wrong, fmt.Sprintf("the record says %+v, want one of %+v", got, right))
			written = 0
		}
		o.owed = slices.Delete(slices.Clone(o.owed), written, written+1)
	}
	return wrong
}
