package probe

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	directPath = iota
	rolePath
	nativeSessionPath
)

const messagePrefix = "envoy-probe"

const (
	relayHeaderStreamID  = "Envoy-Stream-Id"
	relayHeaderStreamSeq = "Envoy-Stream-Seq"
)

type frame struct {
	session  string
	header   nats.Header
	data     []byte
	mailPath string
	resume   *resumePoint
	reply    func(word string) error
}

type message struct {
	path       int
	n          uint64
	id         string
	sentAt     time.Time
	accepted   bool
	received   bool
	receivedAt time.Time
	overdue    bool
	held       *frame
	copies     int
	holdTimer  clock.Timer
	holdUntil  time.Time
	source     string
	mailPath   string
}

type pathState struct {
	issued   uint64
	pending  map[uint64]*message
	received idRanges
	lastSend time.Time
}

type idRanges [][2]uint64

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

type resumePoint struct {
	stream string
	seq    uint64
}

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

func (r resumePoint) point() *listenerwire.SubscribeResume {
	if r.stream == "" {
		return nil
	}
	return &listenerwire.SubscribeResume{StreamID: r.stream, Seq: new(r.seq)}
}

func (p *Probe) messageID(path int, n uint64) string {
	return p.run + "-" + paths[path] + "-" + strconv.FormatUint(n, 10)
}

func (p *Probe) issue(path int) (*message, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := &p.paths[path]
	state.issued++
	m := &message{path: path, n: state.issued, id: p.messageID(path, state.issued), sentAt: p.clock.Now()}
	state.pending[m.n] = m
	return m, messagePrefix + " " + m.id + " " + m.sentAt.UTC().Format(time.RFC3339Nano)
}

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
		ours = ours && f.session == p.receiver(path)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !ours {
		p.answer(f, bus.RelayReplyDone)
		p.out.write(line{Event: "foreign", MailPath: f.mailPath, Topic: envelope.Topic, SourceSession: envelope.SourceSession})
		return
	}
	state := &p.paths[path]
	m := state.pending[n]
	switch {
	case m == nil && state.received.contains(n), m != nil && m.received:
		p.answer(f, bus.RelayReplyReceived, bus.RelayReplyDone)
		p.series.duplicates.Inc(paths[path])
		p.out.write(line{Event: "duplicate", Path: paths[path], MailPath: f.mailPath, ID: p.messageID(path, n), SourceSession: envelope.SourceSession})
	case m == nil:
		p.answer(f, bus.RelayReplyDone)
		p.out.write(line{Event: "foreign", MailPath: f.mailPath, Topic: envelope.Topic, SourceSession: envelope.SourceSession})
	case m.held != nil || p.holdPath[path]:
		p.hold(m, f, envelope.SourceSession)
	case p.holdNext[path] > 0:
		m.holdUntil = m.sentAt.Add(p.holdNext[path])
		p.holdNext[path] = 0
		p.hold(m, f, envelope.SourceSession)
		release := func() { p.releaseHeldTo(m.path, m.n) }
		m.holdTimer = p.clock.AfterFunc(m.holdUntil.Sub(p.clock.Now()), release)
	default:
		m.source, m.mailPath = envelope.SourceSession, f.mailPath
		p.answer(f, bus.RelayReplyReceived, bus.RelayReplyDone)
		p.receipt(m, p.clock.Now())
	}
}

func (p *Probe) receiver(path int) string {
	if path == nativeSessionPath {
		return p.settings.NativeSessionID
	}
	return p.settings.SessionID
}

func (p *Probe) answer(f frame, words ...string) {
	for _, word := range words {
		if err := f.reply(word); err != nil {
			p.log.Warn("envoy-probe: answer a frame", "word", word, "error", err)
			return
		}
		if word == bus.RelayReplyDone && f.resume != nil {
			f.resume.wrote(f.header)
		}
	}
}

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

func (p *Probe) release(m *message) {
	f := *m.held
	m.mailPath = f.mailPath
	m.held, m.copies, m.holdUntil = nil, 0, time.Time{}
	p.answer(f, bus.RelayReplyReceived, bus.RelayReplyDone)
	p.receipt(m, p.clock.Now())
}

func (p *Probe) receipt(m *message, at time.Time) {
	if !m.accepted {
		m.received, m.receivedAt = true, at
		return
	}
	p.complete(m, at)
}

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
	if m.path != nativeSessionPath || m.mailPath == MailPathNative {
		p.series.sendToReceipt.Observe(age.Seconds(), name)
	}
	p.publish(m.path)
	p.out.write(line{Event: "receipt", Path: name, MailPath: m.mailPath, ID: m.id, SentAt: new(m.sentAt), At: new(at), Seconds: new(age.Seconds()),
		Overdue: m.overdue, SourceSession: m.source})
}

func (p *Probe) countOverdue(m *message, at time.Time) {
	m.overdue = true
	name := paths[m.path]
	p.series.overdueTotal.Inc(name)
	p.out.write(line{Event: "overdue", Path: name, ID: m.id, SentAt: new(m.sentAt), At: new(at)})
}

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

func unixSeconds(at time.Time) float64 {
	return float64(at.Unix()) + float64(at.Nanosecond())/float64(time.Second)
}
