package bussig

import (
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
)

// Result is a reader's verdict on one message.
type Result string

const (
	ResultNotALane            Result = "not_a_lane"            // on no lane: passes, counted nowhere
	ResultVerified            Result = "verified"              // signed, valid and stored within MaxStoreLag of its signing
	ResultUnsigned            Result = "unsigned"              // no signature, before its lane's cutover is in force
	ResultUnverifiable        Result = "unverifiable"          // signed while the reader holds no key of its lane, before the cutover
	ResultBadSignaturePassed  Result = "bad_signature_passed"  // a bad signature or a replay, before the cutover
	ResultRefusedUnsigned     Result = "refused_unsigned"      // no signature, with the cutover in force
	ResultRefusedBadSignature Result = "refused_bad_signature" // a bad signature, or none the reader can check, with the cutover in force
	ResultRefusedReplay       Result = "refused_replay"        // valid but stored more than MaxStoreLag from its signing, with the cutover in force
)

// laneResults are the results a lane message can have, in the order a snapshot lists them.
var laneResults = [...]Result{
	ResultVerified, ResultUnsigned, ResultUnverifiable, ResultBadSignaturePassed,
	ResultRefusedUnsigned, ResultRefusedBadSignature, ResultRefusedReplay,
}

// PassedBadSignatureLine is the WARN line of a message that passed with a bad signature or as a
// replay because its lane's cutover was not in force for it.
const PassedBadSignatureLine = "bus message passed with a bad signature before its lane's cutover"

// Message is what a reader knows of a message it judges. StoredAt is the stream's store time,
// zero when the reader has none (a core delivery), and StreamSeq its stream sequence, for the logs.
// ReceivedAt is when the reader took the message off the wire, zero for now: a reader that holds
// messages before it judges them sets it, so a message is not refused for the time it waited.
type Message struct {
	Subject    string
	Header     nats.Header
	Data       []byte
	StoredAt   time.Time
	ReceivedAt time.Time
	StreamSeq  uint64
}

// Decision is a Gate's verdict on one message: its lane and result, what its signature vouches for
// when verified, and why it is not verified otherwise.
type Decision struct {
	Lane     Lane
	OnLane   bool
	Result   Result
	Verified Verified
	Err      error
}

// Pass is whether the reader may act on the message. A message it may not act on, it
// acknowledges and applies nowhere.
func (d Decision) Pass() bool {
	switch d.Result {
	case ResultRefusedUnsigned, ResultRefusedBadSignature, ResultRefusedReplay:
		return false
	}
	return true
}

var errUnsigned = errors.New("the message carries no signature")

// GateOptions are a Gate's clock, time.Now when nil, and a call for each lane message's result,
// such as a metric's.
type GateOptions struct {
	Now     func() time.Time
	Observe func(lane string, r Result)
}

// Gate judges the messages one reader takes, counts its results by lane, and logs each refusal and
// each bad signature that passed. Its methods may be called from any goroutine.
type Gate struct {
	trust   *TrustSource
	reader  string
	logger  *slog.Logger
	now     func() time.Time
	observe func(string, Result)
	lanes   map[string]*laneCounts
}

type laneCounts struct {
	counts [len(laneResults)]atomic.Uint64
	// newestUnsigned is the latest store time, in Unix nanoseconds, of a message with no signature:
	// the cutover is chosen after it stops moving.
	newestUnsigned atomic.Int64
}

// NewGate is the gate of reader, which names it in logs and snapshots.
func NewGate(trust *TrustSource, reader string, logger *slog.Logger, opts GateOptions) *Gate {
	g := &Gate{trust: trust, reader: reader, logger: logger, now: opts.Now, observe: opts.Observe, lanes: map[string]*laneCounts{}}
	if g.now == nil {
		g.now = time.Now
	}
	for _, lane := range Lanes() {
		g.lanes[lane.Name] = &laneCounts{}
	}
	return g
}

// Judge is the verdict on m under the trust the gate's source holds now. A message on two lanes is
// judged on each, counted on each, and refused when either refuses it.
func (g *Gate) Judge(m Message) Decision {
	on := LanesOf(m.Subject, m.Data)
	if len(on) == 0 {
		return Decision{Result: ResultNotALane}
	}
	now := g.now()
	if !m.ReceivedAt.IsZero() {
		now = m.ReceivedAt
	}
	trust := g.trust.Current()
	var decision Decision
	for i, lane := range on {
		d := judge(lane, trust.Lane(lane), m, now)
		g.record(m, now, d)
		if i == 0 || decision.Pass() && !d.Pass() {
			decision = d
		}
	}
	return decision
}

func (g *Gate) record(m Message, now time.Time, d Decision) {
	counts := g.lanes[d.Lane.Name]
	for i, r := range laneResults {
		if r == d.Result {
			counts.counts[i].Add(1)
		}
	}
	if d.Result == ResultUnsigned || d.Result == ResultRefusedUnsigned {
		stored := m.StoredAt
		if stored.IsZero() {
			stored = now
		}
		for newest := counts.newestUnsigned.Load(); stored.UnixNano() > newest; newest = counts.newestUnsigned.Load() {
			if counts.newestUnsigned.CompareAndSwap(newest, stored.UnixNano()) {
				break
			}
		}
	}
	if g.observe != nil {
		g.observe(d.Lane.Name, d.Result)
	}
	switch {
	case !d.Pass():
		LogRefusal(g.logger, d.Lane.Name, g.reader, m.Subject, m.StreamSeq, d.Result, d.Err)
	case d.Result == ResultBadSignaturePassed:
		g.logger.Warn(PassedBadSignatureLine, judgedAttrs(d.Lane.Name, g.reader, m.Subject, m.StreamSeq, d.Result, d.Err)...)
	}
}

// judge is the verdict on m, on lane l whose trust is lt, at now. Times are compared to the
// millisecond, the precision of the signing time and of a TypeScript reader's clock.
func judge(l Lane, lt LaneTrust, m Message, now time.Time) Decision {
	now = now.Truncate(time.Millisecond)
	stored := m.StoredAt.Truncate(time.Millisecond)
	if m.StoredAt.IsZero() {
		stored = now
	}
	inForce := l.SignedFromName == "" ||
		!lt.SignedFrom.IsZero() && (!stored.Before(lt.SignedFrom) || !now.Before(lt.SignedFrom.Add(StoreRetention)))
	d := Decision{Lane: l, OnLane: true}
	verdict := func(passing, refused Result, err error) Decision {
		d.Result, d.Err = passing, err
		if inForce {
			d.Result = refused
		}
		return d
	}
	if unsigned(m.Header) {
		return verdict(ResultUnsigned, ResultRefusedUnsigned, errUnsigned)
	}
	verified, err := Verify(lt.Keys, l.Purpose, m.Subject, m.Header, m.Data)
	if err != nil {
		var refusal Refusal
		if lt.Keys.Len() == 0 && errors.As(err, &refusal) && refusal.Code == UnknownKey {
			return verdict(ResultUnverifiable, ResultRefusedBadSignature, err)
		}
		return verdict(ResultBadSignaturePassed, ResultRefusedBadSignature, err)
	}
	if lag := stored.Sub(verified.SignedAt).Abs(); lag > MaxStoreLag {
		return verdict(ResultBadSignaturePassed, ResultRefusedReplay,
			fmt.Errorf("stored %s from its signing, more than %s: a signed message stored again", lag, MaxStoreLag))
	}
	// A session's plugin reads the store time from a frame header anyone can write, so the age of
	// the signature bounds a replay too: the stream holds no message signed this long ago.
	if age := now.Sub(verified.SignedAt); age > StoreRetention+MaxStoreLag {
		return verdict(ResultBadSignaturePassed, ResultRefusedReplay,
			fmt.Errorf("signed %s ago, longer than the stream holds a message: a signed message sent again", age))
	}
	d.Result, d.Verified = ResultVerified, verified
	return d
}

func unsigned(h nats.Header) bool {
	for _, name := range []string{HeaderSignature, HeaderKeyID, HeaderSignedAt, HeaderSignedFields} {
		if _, held := h[name]; held {
			return false
		}
	}
	return true
}

// GateSnapshot is what a gate has judged, by lane name, and the trust it judges with now.
type GateSnapshot struct {
	Reader, TrustRevision string
	Lanes                 map[string]LaneSnapshot
}

// LaneSnapshot is one lane's trust and counts, with every result's count, 0 included.
type LaneSnapshot struct {
	Keys                   int
	SignedFrom             time.Time
	NewestUnsignedStoredAt time.Time
	Counts                 map[Result]uint64
}

// Snapshot reads each counter on its own, so it is no one instant of judgments made while it reads.
func (g *Gate) Snapshot() GateSnapshot {
	trust := g.trust.Current()
	snapshot := GateSnapshot{Reader: g.reader, TrustRevision: trust.Revision, Lanes: map[string]LaneSnapshot{}}
	for _, lane := range Lanes() {
		counts := g.lanes[lane.Name]
		held := trust.Lane(lane)
		judged := LaneSnapshot{Keys: held.Keys.Len(), SignedFrom: held.SignedFrom, Counts: map[Result]uint64{}}
		if newest := counts.newestUnsigned.Load(); newest != 0 {
			judged.NewestUnsignedStoredAt = time.Unix(0, newest).UTC()
		}
		for i, r := range laneResults {
			judged.Counts[r] = counts.counts[i].Load()
		}
		snapshot.Lanes[lane.Name] = judged
	}
	return snapshot
}

// LogRefusal logs a message a reader refused, at ERROR, with RefusedLine as the line's message, so
// one alert matches every reader's refusals.
func LogRefusal(l *slog.Logger, lane, reader, subject string, streamSeq uint64, r Result, err error) {
	l.Error(RefusedLine, judgedAttrs(lane, reader, subject, streamSeq, r, err)...)
}

func judgedAttrs(lane, reader, subject string, streamSeq uint64, r Result, err error) []any {
	reason := ""
	if err != nil {
		reason = err.Error()
	}
	return []any{
		slog.String("lane", lane), slog.String("reader", reader), slog.String("subject", subject),
		slog.Uint64("stream_seq", streamSeq), slog.String("result", string(r)), slog.String("reason", reason),
	}
}
