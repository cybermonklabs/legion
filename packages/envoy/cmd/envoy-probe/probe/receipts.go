package probe

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/listenerwire"
)

// The indexes of the two paths in paths.
const (
	directPath = 0
	rolePath   = 1
)

// messagePrefix opens the text of every message the probe sends: "envoy-probe <id> <send time>",
// the id being "<run>-<path>-<n>", n counting the path's sends of this run from 1. The text is one
// short line, so the envelope carries it whole as its payload summary.
const messagePrefix = "envoy-probe"

// The headers of a relay frame that name the stream and the message's sequence in it, which the
// listener's session relay writes (cmd/listener/session_relay.go), read for the session's resume
// point as a session plugin reads them.
const (
	relayHeaderStreamID  = "Envoy-Stream-Id"
	relayHeaderStreamSeq = "Envoy-Stream-Seq"
)

// frame is one relay frame on the session's relay subject: its headers, its data (the envelope)
// and the reply that answers it on its own reply subject.
type frame struct {
	header nats.Header
	data   []byte
	reply  func(word string) error
}

// message is one send the probe made, from its issue until the listener refused it or, once
// accepted, until its receipt.
type message struct {
	path   int
	n      uint64
	id     string
	sentAt time.Time
	// accepted is set once the listener answered the send with success.
	accepted bool
	// received and receivedAt are a receipt that came before the listener answered the send,
	// which the message's completion takes once the send is accepted.
	received   bool
	receivedAt time.Time
	// overdue is set once the message was counted overdue, which happens once.
	overdue bool
	// held is the newest copy of the message's frame the probe holds unanswered, nil for none,
	// and copies how many copies it held; holdTimer releases a copy held to an age (holdUntil).
	held      *frame
	copies    int
	holdTimer clock.Timer
	holdUntil time.Time
	// source is the session the envelope of its first frame names as its sender.
	source string
}

// pathState is one path's messages: issued is the number of the last send issued; pending holds
// each message issued and not yet completed, an accepted one until its receipt; received holds
// the numbers of the messages whose receipt was recorded, as ranges, so a later copy of one is
// told as a duplicate without keeping each completed message; lastSend is the send time of the
// path's newest accepted send.
type pathState struct {
	issued   uint64
	pending  map[uint64]*message
	received idRanges
	lastSend time.Time
}

// idRanges is a set of message numbers held as sorted, disjoint, non-adjacent closed ranges. The
// probe's receipts come mostly in order, so it holds one range for each run of numbers with no
// receipt between them: a refused or failed send, or a message still awaited.
type idRanges [][2]uint64

// index is the first range whose end is at n or past it.
func (r idRanges) index(n uint64) int {
	i, _ := slices.BinarySearchFunc(r, n, func(span [2]uint64, n uint64) int {
		if span[1] < n {
			return -1
		}
		return 1
	})
	return i
}

func (r idRanges) contains(n uint64) bool {
	i := r.index(n)
	return i < len(r) && r[i][0] <= n
}

// add puts n in the set, joining the ranges it touches.
func (r *idRanges) add(n uint64) {
	spans := *r
	i := spans.index(n)
	if i < len(spans) && spans[i][0] <= n {
		return
	}
	joinsBefore := i > 0 && spans[i-1][1]+1 == n
	joinsAfter := i < len(spans) && spans[i][0] == n+1
	switch {
	case joinsBefore && joinsAfter:
		spans[i-1][1] = spans[i][1]
		spans = slices.Delete(spans, i, i+1)
	case joinsBefore:
		spans[i-1][1] = n
	case joinsAfter:
		spans[i][0] = n
	default:
		spans = slices.Insert(spans, i, [2]uint64{n, n})
	}
	*r = spans
}

// resumePoint is the session's resume point as a session plugin keeps it: the stream its last
// registration answer or answered frame named, and the highest sequence of it the probe answered
// done, raised to the one below its consumer's start.
type resumePoint struct {
	stream string
	seq    uint64
}

// answered takes a registration answer's stream and consumer start.
func (r *resumePoint) answered(stream string, consumerStart uint64) {
	if stream == "" {
		return
	}
	if stream != r.stream {
		*r = resumePoint{stream: stream}
	}
	if consumerStart > 0 {
		r.seq = max(r.seq, consumerStart-1)
	}
}

// wrote takes a frame answered done.
func (r *resumePoint) wrote(header nats.Header) {
	stream := header.Get(relayHeaderStreamID)
	seq, err := strconv.ParseUint(header.Get(relayHeaderStreamSeq), 10, 64)
	if stream == "" || err != nil {
		return
	}
	if stream != r.stream {
		*r = resumePoint{stream: stream}
	}
	r.seq = max(r.seq, seq)
}

// point is the registration's resume point, nil before any answer or frame named a stream.
func (r resumePoint) point() *listenerwire.SubscribeResume {
	if r.stream == "" {
		return nil
	}
	return &listenerwire.SubscribeResume{StreamID: r.stream, Seq: new(r.seq)}
}

// messageID is the id of path's n-th message of this run.
func (p *Probe) messageID(path int, n uint64) string {
	return p.run + "-" + paths[path] + "-" + strconv.FormatUint(n, 10)
}

// issue makes the next message of path, sent now, pending before its send goes out, so a receipt
// that comes before the listener's answer finds it, and answers it with its text.
func (p *Probe) issue(path int) (*message, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := &p.paths[path]
	state.issued++
	m := &message{path: path, n: state.issued, id: p.messageID(path, state.issued), sentAt: p.clock.Now()}
	state.pending[m.n] = m
	return m, messagePrefix + " " + m.id + " " + m.sentAt.UTC().Format(time.RFC3339Nano)
}

// messageOf reads text, an envelope's payload summary, as a message of this run: its path and its
// number, and false for any other text.
func (p *Probe) messageOf(text string) (int, uint64, bool) {
	fields := strings.Fields(text)
	if len(fields) != 3 || fields[0] != messagePrefix {
		return 0, 0, false
	}
	parts := strings.Split(fields[1], "-")
	if len(parts) != 3 || parts[0] != p.run {
		return 0, 0, false
	}
	path, err := pathIndex(parts[1])
	if err != nil {
		return 0, 0, false
	}
	n, err := strconv.ParseUint(parts[2], 10, 64)
	if err != nil || n == 0 {
		return 0, 0, false
	}
	return path, n, true
}

// answered records what the listener answered the send of m: result, with the status it answered
// and, for a send it did not accept, what it said. An accepted send is the path's last send unless
// a newer send was accepted first, and completes at once when its receipt came first; any other
// leaves the path's messages, and a copy of its frame held meanwhile is answered done.
func (p *Probe) answered(m *message, result string, status int, detail string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	name := paths[m.path]
	p.series.sends.Inc(name, result)
	p.out.write(line{Event: "send", Path: name, ID: m.id, Result: result, Status: status, Detail: detail, SentAt: new(m.sentAt)})
	state := &p.paths[m.path]
	if result != ResultAccepted {
		delete(state.pending, m.n)
		p.releaseHold(m)
		return
	}
	m.accepted = true
	if m.sentAt.After(state.lastSend) {
		state.lastSend = m.sentAt
		p.series.lastSend.Set(unixSeconds(m.sentAt), name)
	}
	if m.received {
		p.complete(m, m.receivedAt)
		return
	}
	if now := p.clock.Now(); !now.Before(m.sentAt.Add(p.settings.ReceiptBound)) {
		p.countOverdue(m, now)
	}
	p.publish(m.path)
}

// releaseHold drops what holds m, a message that leaves the path's messages unreceived: its
// timer, and a copy held unanswered, answered done.
func (p *Probe) releaseHold(m *message) {
	if m.holdTimer != nil {
		m.holdTimer.Stop()
		m.holdTimer = nil
	}
	if m.held != nil {
		p.answer(*m.held, bus.RelayReplyDone)
		m.held = nil
	}
}

// handleFrame answers one frame on the session's relay subject. A connection probe is answered
// done. A frame of a message of this run whose send is still pending is answered received, then
// done, and its receipt is recorded, unless a hold of its path, or of the path's next receipt,
// holds it unanswered; a copy of a message already received is answered so and counted a
// duplicate. Any other frame, one of another run or of no probe, is answered done and counted in
// no path.
func (p *Probe) handleFrame(f frame) {
	if f.header.Get(bus.ConnectionProbeHeader) == "1" {
		if err := f.reply(bus.RelayReplyDone); err != nil {
			p.log.Warn("envoy-probe: answer a connection probe", "error", err)
		}
		return
	}
	var envelope listenerwire.Envelope
	path, n, ours := 0, uint64(0), false
	if json.Unmarshal(f.data, &envelope) == nil {
		path, n, ours = p.messageOf(envelope.PayloadSummary)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !ours {
		p.answer(f, bus.RelayReplyDone)
		p.out.write(line{Event: "foreign", Topic: envelope.Topic, SourceSession: envelope.SourceSession})
		return
	}
	state := &p.paths[path]
	m := state.pending[n]
	switch {
	case m == nil && state.received.contains(n), m != nil && m.received:
		p.answer(f, bus.RelayReplyReceived, bus.RelayReplyDone)
		p.series.duplicates.Inc(paths[path])
		p.out.write(line{Event: "duplicate", Path: paths[path], ID: p.messageID(path, n), SourceSession: envelope.SourceSession})
	case m == nil:
		// A message of this run whose send the listener refused, or that failed, or one it never
		// sent: no path counts it.
		p.answer(f, bus.RelayReplyDone)
		p.out.write(line{Event: "foreign", Topic: envelope.Topic, SourceSession: envelope.SourceSession})
	case m.held != nil || p.holdPath[path]:
		p.hold(m, f, envelope.SourceSession)
	case p.holdNext[path] > 0:
		m.holdUntil = m.sentAt.Add(p.holdNext[path])
		p.holdNext[path] = 0
		p.hold(m, f, envelope.SourceSession)
		release := func() { p.releaseHeldTo(m.path, m.n) }
		m.holdTimer = p.clock.AfterFunc(m.holdUntil.Sub(p.clock.Now()), release)
	default:
		m.source = envelope.SourceSession
		p.answer(f, bus.RelayReplyReceived, bus.RelayReplyDone)
		p.receipt(m, p.clock.Now())
	}
}

// answer sends words on f's reply subject, in order, and moves the session's resume point past f
// once it answered done.
func (p *Probe) answer(f frame, words ...string) {
	for _, word := range words {
		if err := f.reply(word); err != nil {
			p.log.Warn("envoy-probe: answer a frame", "word", word, "error", err)
			return
		}
		if word == bus.RelayReplyDone {
			p.resume.wrote(f.header)
		}
	}
}

// hold keeps f, the newest copy of m's frame, unanswered, and says so at the first copy.
func (p *Probe) hold(m *message, f frame, source string) {
	if m.held == nil {
		m.copies = 0
		m.source = source
	}
	m.held = &f
	m.copies++
	if m.copies == 1 {
		held := line{Event: "held", Path: paths[m.path], ID: m.id, SentAt: new(m.sentAt), Copies: m.copies}
		if !m.holdUntil.IsZero() {
			held.At = new(m.holdUntil)
		}
		p.out.write(held)
	}
}

// releaseHeldTo is a hold timer's release of the copy it held to its age: the newest copy is
// answered and the receipt recorded now.
func (p *Probe) releaseHeldTo(path int, n uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.paths[path].pending[n]
	if m == nil || m.held == nil {
		return
	}
	m.holdTimer = nil
	p.release(m)
}

// release answers the newest held copy of m received, then done, and records its receipt now.
func (p *Probe) release(m *message) {
	f := *m.held
	m.held, m.copies, m.holdUntil = nil, 0, time.Time{}
	p.answer(f, bus.RelayReplyReceived, bus.RelayReplyDone)
	p.receipt(m, p.clock.Now())
}

// receipt records m's receipt at at: it completes an accepted message, and is kept for one whose
// send the listener has not answered yet.
func (p *Probe) receipt(m *message, at time.Time) {
	if !m.accepted {
		m.received, m.receivedAt = true, at
		return
	}
	p.complete(m, at)
}

// complete ends accepted m with its receipt at at: the message is counted overdue now when it had
// not been and its receipt came the receipt bound or later after its send, its send-to-receipt
// time is observed, and its number joins the path's received ones.
func (p *Probe) complete(m *message, at time.Time) {
	age := at.Sub(m.sentAt)
	if !m.overdue && age >= p.settings.ReceiptBound {
		p.countOverdue(m, at)
	}
	if m.holdTimer != nil {
		m.holdTimer.Stop()
		m.holdTimer = nil
	}
	state := &p.paths[m.path]
	delete(state.pending, m.n)
	state.received.add(m.n)
	name := paths[m.path]
	p.series.sendToReceipt.Observe(age.Seconds(), name)
	p.publish(m.path)
	p.out.write(line{Event: "receipt", Path: name, ID: m.id, SentAt: new(m.sentAt), At: new(at), Seconds: new(age.Seconds()),
		Overdue: m.overdue, SourceSession: m.source})
}

// countOverdue counts m overdue at at, once.
func (p *Probe) countOverdue(m *message, at time.Time) {
	m.overdue = true
	name := paths[m.path]
	p.series.overdueTotal.Inc(name)
	p.out.write(line{Event: "overdue", Path: name, ID: m.id, SentAt: new(m.sentAt), At: new(at)})
}

// publish sets path's gauges from its messages: the send time of its oldest accepted message with
// no receipt, and how many of those are overdue.
func (p *Probe) publish(path int) {
	var oldest time.Time
	overdue := 0
	for _, m := range p.paths[path].pending {
		if !m.accepted {
			continue
		}
		if oldest.IsZero() || m.sentAt.Before(oldest) {
			oldest = m.sentAt
		}
		if m.overdue {
			overdue++
		}
	}
	name := paths[path]
	if oldest.IsZero() {
		p.series.oldestUnreceived.Set(0, name)
	} else {
		p.series.oldestUnreceived.Set(unixSeconds(oldest), name)
	}
	p.series.overdue.Set(float64(overdue), name)
}

// scanOverdue is the overdue scan, which the probe runs every second of its clock from its start
// (overdueScan): it counts each accepted message with no receipt that has reached the receipt
// bound after its send, and arms the next scan a second after this one's moment, on the same
// timer. A receipt that comes at the bound or later before a scan reached it is counted at the
// receipt (complete), so each overdue message is counted once, whichever comes first.
func (p *Probe) scanOverdue() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return
	}
	p.nextScan = p.nextScan.Add(overdueScan)
	p.scanTimer.ResetAt(p.nextScan)
	now := p.clock.Now()
	for path := range p.paths {
		counted := false
		for _, m := range p.paths[path].pending {
			if m.accepted && !m.overdue && !now.Before(m.sentAt.Add(p.settings.ReceiptBound)) {
				p.countOverdue(m, now)
				counted = true
			}
		}
		if counted {
			p.publish(path)
		}
	}
}

// unixSeconds is at as a gauge holds a time: Unix seconds, with their fraction.
func unixSeconds(at time.Time) float64 {
	return float64(at.Unix()) + float64(at.Nanosecond())/float64(time.Second)
}
