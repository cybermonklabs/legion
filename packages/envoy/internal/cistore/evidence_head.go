package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
)

// The keys of one head's state in the evidence bucket, each under the head's prefix
// (evidencePrefix), so the head fence's filter (evidenceFilter) holds every one of them (D3): each
// source series at sourceKeyPrefix and its series id, the head's one sending state at sentKey, and
// each series' written key at writtenKeyPrefix and its series id (writtenKey).
const (
	sourceKeyPrefix  = "src."
	sentKey          = "sent"
	sentKind         = "ci-sent"
	writtenKeyPrefix = "written."
)

// maxEvidenceValueBytes bounds the message of a source series' write as the stream takes it: its
// stored value (frameSource), its current evidence, compressed, at most maxRecordBytes, the frozen
// text of the revision it keeps and the frozen text of its current revision's first send, each
// compressed as it was sent, and the sending state it carries, with their frame (D7, D16), and
// beside it the header block of the fenced write that carries it (headWriteHeaderBytes). The server
// holds a message's headers and data together to the bucket's stored-value bound, which the
// bucket's row in topology.Declared() sets to this (EvidenceBucketConfig answers that row, and
// TestEvidenceBucketConfigIsTheDeclaredRow holds the two equal), so a change the store takes is
// never one the server refuses for its size. A change or a first send whose write would pass it is
// refused before commit; no frozen text is trimmed to fit.
const maxEvidenceValueBytes = 960 << 10

// headPublishWait bounds the wait for the acknowledgement of one write of a head's state. A write
// that has none by then has an unknown outcome, not a refused one: the head fence reads the head
// again within its caller's deadline and finds whether the write committed (changeHead).
const headPublishWait = recordBudget / 2

// The kinds of transition a head's ledger names (ledgerDelta.Kind): a source change that starts a
// revision of its own, a source change that joins the current revision, the first send of a revision
// begun, a revision the stream acknowledged, and a send that failed.
const (
	transitionChange = "change"
	transitionJoin   = "join"
	transitionSend   = "send"
	transitionAck    = "ack"
	transitionFail   = "fail"
)

// The modes of a head (headLedger.Mode, D12). In joining mode, a later change may join the head's
// eligible unsent revision: before the head's activation, while the setting is off, and after a
// failed send. In sending mode, the head is activated and each healthy change has a revision of its
// own.
const (
	modeJoining = "joining"
	modeSending = "sending"
)

// The reasons a send of a revision fails (failedCounts), a bounded set (sendFailure).
const (
	failNoStream   = "no stream"
	failNoGrant    = "no grant"
	failFullStream = "full stream"
	failTimeout    = "timeout"
	failError      = "error"
)

// The reasons the store refuses a source change before it commits it, leaving its input pending
// (refuseChange): its evidence above maxRecordBytes compressed once output gave way, its evidence
// decompressing to more than cievidence.DecodedRevisionBytes once output gave way, its stored value
// with every frozen text and sending state it holds and its write's headers above
// maxEvidenceValueBytes (also the refusal of a first send whose write would pass it), a revision no
// reader would take, and no revision slot within the write's deadline.
const (
	refusedRecordBound  = "record bound"
	refusedDecodedBound = "decoded bound"
	refusedValueBound   = "stored-value bound"
	refusedRevision     = "revision encoding"
	refusedSlotsFull    = "revision slots full"
)

// ErrRevisionSlotsFull is a source change's refusal when the head already owes two revisions, the
// current and the kept, and no acknowledgement freed a slot by the write's deadline (D3, healthy
// changes): nothing committed, and the input that made the change stays pending for its caller to
// give again (the webhook answers its delivery failed, Dispatch's loop retries its read).
var ErrRevisionSlotsFull = errors.New("cistore: revision slots full")

// errSlotWait is a source transition's answer that its change waits for a revision slot.
var errSlotWait = errors.New("cistore: the change waits for a revision slot")

// headLedger is a head's transition ledger (D3): the series it counts, the number of this
// transition and of the one it follows, the counts of committed effects since the series began
// (source changes, changes joined into a revision already owed, acknowledged revisions by their
// flags, failed sends by reason, revisions expired while owed), the setting and the epoch the
// transition decided under, the head's mode after it, the revisions the head owes after it (at most
// two), what the transition continues (the deadline it continues and the series as it stood before
// it), the most the head owed in each mode, the series whose receipt a new series follows, and the
// transition's own delta. Each write of a head's state carries the ledger the head fence read, moved
// on by exactly that write's transition (headSnapshot.follow), so the newest value of the head holds
// every count even where a reader missed a version of its other key. Every field is bounded: no
// transition appends to it.
type headLedger struct {
	Series      string          `json:"series"`
	Transition  uint64          `json:"transition"`
	Predecessor uint64          `json:"predecessor"`
	Changes     uint64          `json:"changes"`
	Joined      uint64          `json:"joined"`
	Published   publishedCounts `json:"published"`
	Failed      failedCounts    `json:"failed"`
	Expired     uint64          `json:"expired"`
	Setting     string          `json:"setting"`
	Epoch       uint64          `json:"epoch"`
	Mode        string          `json:"mode"`
	Owed        []owedRange     `json:"owed,omitempty"`
	Continues   continued       `json:"continues,omitzero"`
	Peak        peakOwed        `json:"peak,omitzero"`
	After       string          `json:"after,omitempty"`
	Delta       ledgerDelta     `json:"delta"`
}

// owe sets the ledger's mode and the revisions the head owes after its transition, and keeps the
// most the head owed in that mode (Peak).
func (l *headLedger) owe(mode string, owed []owedRange) {
	l.Mode, l.Owed = mode, owed
	n := uint8(min(len(owed), math.MaxUint8))
	if mode == modeSending {
		l.Peak.Sending = max(l.Peak.Sending, n)
	} else {
		l.Peak.Joining = max(l.Peak.Joining, n)
	}
}

// publishedCounts counts the revisions the stream acknowledged, each once, by its settled and
// complete flags.
type publishedCounts struct {
	SettledComplete uint64 `json:"settled_complete,omitempty"`
	Settled         uint64 `json:"settled,omitempty"`
	Complete        uint64 `json:"complete,omitempty"`
	Neither         uint64 `json:"neither,omitempty"`
}

func (p *publishedCounts) add(settled, complete bool) {
	switch {
	case settled && complete:
		p.SettledComplete++
	case settled:
		p.Settled++
	case complete:
		p.Complete++
	default:
		p.Neither++
	}
}

// failedCounts counts the failed sends by their reason, one counter for each reason there is.
type failedCounts struct {
	NoStream   uint64 `json:"no_stream,omitempty"`
	NoGrant    uint64 `json:"no_grant,omitempty"`
	FullStream uint64 `json:"full_stream,omitempty"`
	Timeout    uint64 `json:"timeout,omitempty"`
	Error      uint64 `json:"error,omitempty"`
}

func (f *failedCounts) add(reason string) {
	switch reason {
	case failNoStream:
		f.NoStream++
	case failNoGrant:
		f.NoGrant++
	case failFullStream:
		f.FullStream++
	case failTimeout:
		f.Timeout++
	default:
		f.Error++
	}
}

// ledgerDelta is what one transition did: its kind, the sequence of the change or the revision it
// concerns, the reason of a failed send, and Op, the identity of the head fence's call that wrote it,
// by which a call whose acknowledgement was lost finds its own write (changeHead).
type ledgerDelta struct {
	Kind   string `json:"kind"`
	Seq    uint64 `json:"seq,omitempty"`
	Reason string `json:"reason,omitempty"`
	Op     string `json:"op"`
}

// owedRange is the inclusive range of record changes one revision carries.
type owedRange struct {
	LowestSeq uint64 `json:"lowest_seq"`
	Seq       uint64 `json:"seq"`
}

// follow is the ledger after the head's newest (ledger) for one transition of series, decided under
// the snapshot's publishing state: the next transition of the same series with the newest ledger's
// counts and the receipt its series follows (After), or the first of a new series, whose counts start
// at zero, stamped with the setting and the epoch it decided under, and with what it continues: the
// deadline of the snapshot's source series (headSnapshot.due), none for a new series, and that
// series' sequence and owed revisions as the snapshot holds them. changeHead decides no transition
// under an epoch older than the head's (headSnapshot.epoch), so no transition moves a head to an
// older epoch. Owed and Mode are left for the transition to set (headLedger.owe), and a new series'
// After for its first change (sourceTransition).
func (snap *headSnapshot) follow(series string, delta ledgerDelta) headLedger {
	ledger := snap.ledger()
	next := ledger
	if ledger.Series != series {
		next = headLedger{Series: series}
	}
	next.Predecessor = next.Transition
	next.Transition++
	next.Setting, next.Epoch = snap.publishing.setting(), snap.publishing.Epoch
	next.Owed = nil
	next.Continues = continued{Deadline: nanos(snap.due), Seq: snap.source.Seq, Owed: owedRanges(snap.source, snap.acked())}
	next.Delta = delta
	return next
}

// sentValue is a head's sending state, at its key sentKey (D3): the series it is of; Activated, the
// publishing epoch in which the sender committed the head's first frozen send with the setting on,
// from which on, while the setting stays on in that epoch, the head is activated and its healthy
// changes join no revision; the revision whose first send began and that the stream has not
// acknowledged, with its failed sends and the newest one's reason; the sequence of the series'
// newest acknowledged revision; and the head's ledger as of the transition that wrote it. It holds
// no evidence and no revision text.
type sentValue struct {
	Kind      string     `json:"kind"`
	Series    string     `json:"series"`
	Activated uint64     `json:"activated,omitempty"`
	Sending   *owedRange `json:"sending,omitempty"`
	Failures  uint32     `json:"failures,omitempty"`
	Failure   string     `json:"failure,omitempty"`
	Acked     uint64     `json:"acked"`
	Ledger    headLedger `json:"ledger"`
}

func (sent sentValue) write() (*headWrite, error) {
	data, err := json.Marshal(sent)
	if err != nil {
		return nil, err
	}
	return &headWrite{key: sentKey, data: data}, nil
}

// headWrite is the one write a transition makes: the key of the head's state it writes, the value's
// bytes, the series it continues, and the deadline it continues where it is a source change of a
// series or a first send, zero otherwise, by which its writer judges where the leader stored it
// (Store.landedLate).
type headWrite struct {
	key      string
	data     []byte
	series   string
	deadline time.Time
}

// headSnapshot is one consistent read of a head's state (readHead): its source series, with its
// record compressed as stored, or the receipt its expiry wrote over it, and its sending state, each
// with the stream sequence of its message and the time the leader stored it; the source series'
// written key (written, of writtenSeries); the source series' deadline (due); the head's frontier,
// the stream sequence of the newest write of any of its keys, which the head's next write names
// (changeHead); and the publishing state as the stream's leader held it after the head's values,
// under which a transition of the head decides (D3). The sending state is the head's newest
// (settle): the sending key's, or the one the source series carries where it was written after the
// key (sentInSource).
type headSnapshot struct {
	head          cievidence.Head
	frontier      uint64
	source        evidenceValue
	sourceRecord  []byte
	sourceAt      uint64
	sourceTime    time.Time
	receipt       *expiredReceipt
	due           time.Time
	sent          sentValue
	sentAt        uint64
	sentTime      time.Time
	sentInSource  bool
	written       []string
	writtenSeries string
	publishing    publishingState
}

// take places msg, a message of a key of the head, in the snapshot. A message with no data, a marker
// no writer of this build leaves, holds no value.
func (snap *headSnapshot) take(msg leaderMessage) error {
	key, ok := strings.CutPrefix(msg.Subject, evidenceSubject(snap.head, ""))
	switch {
	case !ok:
		return fmt.Errorf("cistore: the message at %s is no state of %s", msg.Subject, snap.head)
	case len(msg.Data) == 0:
		return nil
	case key == sentKey:
		var sent sentValue
		if err := json.Unmarshal(msg.Data, &sent); err != nil || sent.Kind != sentKind || sent.Series == "" {
			return fmt.Errorf("cistore: invalid sending state of %s at %s", snap.head, msg.Subject)
		}
		snap.sent, snap.sentAt, snap.sentTime = sent, msg.Sequence, msg.Time
	case strings.HasPrefix(key, sourceKeyPrefix):
		value, receipt, record, err := decodeHeadSource(snap.head, msg)
		if err != nil {
			return err
		}
		snap.source, snap.receipt, snap.sourceRecord, snap.sourceAt, snap.sourceTime = value, receipt, record, msg.Sequence, msg.Time
	case strings.HasPrefix(key, writtenKeyPrefix):
		written, err := decodeWritten(snap.head, msg)
		if err != nil {
			return err
		}
		snap.written, snap.writtenSeries = written, strings.TrimPrefix(key, writtenKeyPrefix)
	default:
		return fmt.Errorf("cistore: the key %s of %s is no key of a head's state", key, snap.head)
	}
	return nil
}

// settle makes the snapshot's sending state the head's newest once its values are read: the sending
// state the source series carries (evidenceValue.Sent), where the source was written after the
// sending key, which a first send of the current revision and the source changes after it leave so
// until the sending key's next write; else the sending key's. It sets the source series' deadline
// too, lifetime after its last accepted source change (sourceDeadline), zero where the head holds no
// active series, and gives the source series its own written key (evidenceValue.written), none of an
// expired series'.
func (snap *headSnapshot) settle(lifetime time.Duration) {
	if sent := snap.source.Sent; sent != nil && snap.sourceAt > snap.sentAt {
		snap.sent, snap.sentInSource = *sent, true
	}
	if snap.source.Series != "" {
		snap.due = sourceDeadline(snap.source.own(), snap.sourceTime, lifetime)
	}
	if snap.writtenSeries != snap.source.Series {
		snap.written, snap.writtenSeries = nil, ""
	}
	snap.source.written = snap.written
}

// ledger is the head's newest ledger: the receipt's where an expiry wrote one over the source series
// after the sending key's last write; the sending state's where it is of the source series and was
// written after it, or where the source series carries it and it is the newer transition of the two
// (a first send that wrote the source series); the source series' otherwise.
func (snap *headSnapshot) ledger() headLedger {
	if snap.receipt != nil && snap.sourceAt > snap.sentAt {
		return snap.receipt.Ledger
	}
	if snap.sent.Series == snap.source.Series && snap.sentAt > snap.sourceAt || snap.sourceAt == 0 {
		return snap.sent.Ledger
	}
	if snap.sentInSource && snap.sent.Ledger.Transition > snap.source.Ledger.Transition {
		return snap.sent.Ledger
	}
	return snap.source.Ledger
}

// carriedSent is the sending state a source change writes in its value: the head's newest where the
// source series carries it (sentInSource), so the change keeps what the first send of its current
// revision began; nil where the sending key holds it.
func (snap *headSnapshot) carriedSent() *sentValue {
	if !snap.sentInSource {
		return nil
	}
	sent := snap.sentFor(snap.source.Series)
	return &sent
}

// acked is the sequence of the source series' newest acknowledged revision, 0 for none.
func (snap *headSnapshot) acked() uint64 {
	if snap.sent.Series == snap.source.Series {
		return snap.sent.Acked
	}
	return 0
}

// sending is the source series' revision whose first send began and that the stream has not
// acknowledged, nil for none.
func (snap *headSnapshot) sending() *owedRange {
	if snap.sent.Series == snap.source.Series {
		return snap.sent.Sending
	}
	return nil
}

// activated reports whether the head is activated under the snapshot's publishing state (D3,
// per-head activation): the setting is on and the sender committed the head's first frozen send in
// the current epoch. From then on a healthy change of the head joins no revision. Another head's send
// activates nothing here, and neither does a send in an earlier epoch or while the setting was off.
func (snap *headSnapshot) activated() bool {
	return snap.activatedBy(snap.sent)
}

// activatedBy reports whether a head whose sending state is sent is activated under the snapshot's
// publishing state.
func (snap *headSnapshot) activatedBy(sent sentValue) bool {
	return snap.publishing.on() && sent.Activated != 0 && sent.Activated == snap.publishing.Epoch
}

// failing reports whether a send of the source series' revision failed and the stream has not
// acknowledged it since: the head's later changes then join its eligible unsent revision (R4).
func (snap *headSnapshot) failing() bool {
	return snap.sending() != nil && snap.sent.Failures > 0
}

// collecting reports whether the source series' current revision may collect a change: its first
// send has not begun (D3, the join and send start race).
func (snap *headSnapshot) collecting() bool {
	sending := snap.sending()
	return sending == nil || sending.Seq != snap.source.Seq
}

// joining reports whether the head's next change joins its current revision where that revision
// collects (D3): while the head is not activated, which is every head while the setting is off and
// each head of a new epoch until its own first frozen send, and after a failed send.
func (snap *headSnapshot) joining() bool {
	return !snap.activated() || snap.failing()
}

// modeOf is the mode of the head once sent is its sending state and series its source series, under
// the snapshot's publishing state (headLedger.Mode).
func (snap *headSnapshot) modeOf(sent sentValue, series string) string {
	if snap.activatedBy(sent) && (sent.Series != series || sent.Sending == nil || sent.Failures == 0) {
		return modeSending
	}
	return modeJoining
}

// epoch is the newest publishing epoch the head's state names: of its newest transitions, of its
// series' receipt and of its activation.
func (snap *headSnapshot) epoch() uint64 {
	epoch := max(snap.source.Ledger.Epoch, snap.sent.Ledger.Epoch, snap.sent.Activated)
	if snap.receipt != nil {
		epoch = max(epoch, snap.receipt.Ledger.Epoch)
	}
	return epoch
}

// owedRevision is one revision a head owes: its range, and whether the source series keeps it in
// its kept slot (its text is Kept's) rather than as its current revision.
type owedRevision struct {
	owedRange
	kept bool
}

// owed is each revision the head owes, the kept one first, in the order of their sequence.
func (snap *headSnapshot) owed() []owedRevision {
	acked := snap.acked()
	var owed []owedRevision
	if kept := snap.source.Kept; kept != nil && kept.Seq > acked {
		owed = append(owed, owedRevision{owedRange{kept.LowestSeq, kept.Seq}, true})
	}
	if snap.source.Seq > acked {
		owed = append(owed, owedRevision{owedRange{snap.source.LowestSeq, snap.source.Seq}, false})
	}
	return owed
}

// owedRanges is the ledger's projection of what a head whose source series is value owes once the
// series' revisions up to acked are acknowledged.
func owedRanges(value evidenceValue, acked uint64) []owedRange {
	var owed []owedRange
	if value.Kept != nil && value.Kept.Seq > acked {
		owed = append(owed, owedRange{value.Kept.LowestSeq, value.Kept.Seq})
	}
	if value.Seq > acked {
		owed = append(owed, owedRange{value.LowestSeq, value.Seq})
	}
	return owed
}

// text is the stored text of rev, a revision whose first send began: the kept slot's frozen text, or
// the current revision's first-send text (evidenceValue.SentText), each the compressed bytes its
// first send published. Nothing encodes a revision whose send began, so a revision whose send began
// with no stored text is refused.
func (snap *headSnapshot) text(rev owedRevision) ([]byte, error) {
	if rev.kept {
		return snap.source.Kept.Text, nil
	}
	if len(snap.source.SentText) == 0 {
		return nil, fmt.Errorf("cistore: the revision %d of %s began its send with no stored text", rev.Seq, snap.head)
	}
	return snap.source.SentText, nil
}

// sourceSeq is the newest source sequence snap holds: its source series' Seq, or, where the receipt
// of its expired series stands in place of a series, the receipt's (expiredReceipt.Seq); 0 for a
// head that holds neither.
func (snap *headSnapshot) sourceSeq() uint64 {
	if snap.receipt != nil {
		return snap.receipt.Seq
	}
	return snap.source.Seq
}

// nextSeq is the sequence of the head's next change: past every sequence the head's state names,
// its expired series' receipt and the post-deadline change that receipt left out among them, and at
// least now in Unix microseconds, so the sequence goes on rising across a series made again.
func (snap *headSnapshot) nextSeq(now time.Time) uint64 {
	next := max(snap.source.Seq, snap.sent.Acked) + 1
	if sending := snap.sent.Sending; sending != nil {
		next = max(next, sending.Seq+1)
	}
	if receipt := snap.receipt; receipt != nil {
		next = max(next, receipt.Seq+1)
		if receipt.Excluded != nil {
			next = max(next, receipt.Excluded.Seq+1)
		}
	}
	if micros := now.UnixMicro(); micros > 0 && uint64(micros) > next {
		next = uint64(micros)
	}
	return next
}

// revisionSlot is where a head's next healthy change goes (headSnapshot.slot).
type revisionSlot int

const (
	// slotNew: the head owes nothing, so the change starts the current revision.
	slotNew revisionSlot = iota
	// slotJoin: the change joins the current revision, which collects and whose head joins
	// (headSnapshot.collecting, headSnapshot.joining).
	slotJoin
	// slotKeep: the change keeps the current revision's text in the free kept slot and starts a new
	// current revision.
	slotKeep
	// slotFull: the head owes two revisions and may join neither, so the change waits.
	slotFull
)

// slot is where the head's next change goes (D3): a head that owes nothing starts a revision; a
// current revision whose first send has not begun collects the change where its head joins (before
// its activation in the current epoch, while the setting is off, after a failed send); otherwise the
// current revision goes to the kept slot, frozen, where that slot is free, and the change waits where
// it is not. A healthy change of an activated head never joins, and no head owes a third revision.
func (snap *headSnapshot) slot() revisionSlot {
	acked := snap.acked()
	if snap.source.Seq == 0 || snap.source.Seq <= acked {
		return slotNew
	}
	if snap.collecting() && snap.joining() {
		return slotJoin
	}
	if kept := snap.source.Kept; kept != nil && kept.Seq > acked {
		return slotFull
	}
	return slotKeep
}

// sentFor is the head's sending state for series, as the next sending transition starts from it:
// the snapshot's where it is of series, else a new one that keeps the head's activation.
func (snap *headSnapshot) sentFor(series string) sentValue {
	if snap.sent.Series == series {
		sent := snap.sent
		if sent.Sending != nil {
			sending := *sent.Sending
			sent.Sending = &sending
		}
		return sent
	}
	return sentValue{Kind: sentKind, Series: series, Activated: snap.sent.Activated}
}

// revision is the current revision value holds: its range, its flags and its record with held
// runs and statuses left out.
func (value evidenceValue) revision() cievidence.Revision {
	return cievidence.Revision{Seq: value.Seq, LowestSeq: value.LowestSeq, Settled: value.settled(), Complete: value.Complete, AnswersRead: value.AnswersRead, Record: value.revisionRecord()}
}

// readHead reads head's state from the stream's leader in one consistent snapshot (D3): the newest
// message of any key of the head, then the newest of the key kinds it is not (the source series, the
// sending state, and the source series' written key), then the publishing state, then the newest of
// any key of the head again. It takes the snapshot only where the two reads of the head's newest
// message agree, which makes the newest value it read the head's frontier; otherwise it reads again.
// A head with no state is read with the publishing state alone.
func (s *Store) readHead(ctx context.Context, head cievidence.Head) (headSnapshot, error) {
	filter := evidenceFilter(head)
	for attempt := 0; ; attempt++ {
		snap := headSnapshot{head: head}
		front, ok, err := s.lastOnLeader(ctx, filter)
		if err != nil {
			return snap, err
		}
		if !ok {
			snap.publishing, err = s.readPublishing(ctx)
			return snap, err
		}
		snap.frontier = front.Sequence
		if err := snap.take(front); err != nil {
			return snap, err
		}
		for _, key := range []string{sourceKeyPrefix + ">", sentKey} {
			if snap.sourceAt == front.Sequence && key != sentKey || snap.sentAt == front.Sequence && key == sentKey {
				continue
			}
			msg, ok, err := s.lastOnLeader(ctx, evidenceSubject(head, key))
			if err != nil {
				return snap, err
			}
			if ok {
				if err := snap.take(msg); err != nil {
					return snap, err
				}
			}
		}
		if series := snap.source.Series; series != "" && snap.writtenSeries != series {
			msg, ok, err := s.lastOnLeader(ctx, evidenceSubject(head, writtenKey(series)))
			if err != nil {
				return snap, err
			}
			if ok {
				if err := snap.take(msg); err != nil {
					return snap, err
				}
			}
		}
		if snap.publishing, err = s.readPublishing(ctx); err != nil {
			return snap, err
		}
		again, _, err := s.lastOnLeader(ctx, filter)
		if err != nil {
			return snap, err
		}
		if again.Sequence == front.Sequence {
			snap.settle(s.lifetime)
			return snap, nil
		}
		if err := s.clock.Sleep(ctx, casBackoff(attempt)); err != nil {
			return snap, err
		}
	}
}

// changeHead is the head fence (D3): the one write of any key of a head's state, its source series
// and its sending state alike. No writer of a head's key uses an ordinary KV put, create, update,
// delete or purge. It reads the head in one consistent snapshot (readHead), has decide make exactly
// one transition of it, and publishes that transition's value with the expectation that the newest
// message of the head's whole filter (evidenceFilter) is still the snapshot's frontier, on the
// evidence bucket's stream: never the global expected stream sequence, nor one key's own last
// sequence. A refused expectation, JetStream's 10071 (another write of the head committed) or 10164
// (a write of the filter is still being replicated), is classified by its code, counts nothing and
// reads the head again. A write whose acknowledgement does not come is an unknown outcome: the
// helper reads the head again and returns committed where the head's newest values carry this
// call's identity (ledgerDelta.Op), else decides again. A snapshot whose head names a newer
// publishing epoch than the publishing state it read (headSnapshot.epoch) holds an old read of that
// state: no transition decides under it, and the head is read again, so no writer moves a head to an
// older epoch or joins after an activation it did not see. A transition that waits for a revision
// slot (errSlotWait) reads the head again after a short pause, until the caller's deadline, and then
// fails with ErrRevisionSlotsFull wherever the deadline ends the wait, in a pause or in a read after
// one, before a decision finds a slot; a writer whose state of the setting was older than the head's
// can only wait so, or keep a revision, and its next read decides again. decide answers nil for no
// transition; changeHead answers whether a transition committed.
//
// Every transition checks the series' deadline first (D3, D15): where the head's series is due, or
// its newest transition landed post-deadline, the transition the snapshot takes is the series'
// receipt (Store.expiry, writeExpiry), and decide then decides on the head as the receipt leaves it,
// so a source change starts the head's next series and a send finds nothing owed. A source change or
// a first send that committed reads its own commit back (landedLate): one the leader stored at or
// after the deadline it continues is no change of its series and nothing is sent from it, so this
// call goes on, its next snapshot writes the receipt, and decide gives the same input to the next
// series.
func (s *Store) changeHead(ctx context.Context, head cievidence.Head, decide func(snap *headSnapshot, op string) (*headWrite, error)) (bool, error) {
	op := id.New()
	unknown := false
	waited := false
	slotsFull := func(err error) error {
		if waited && ctx.Err() != nil {
			return fmt.Errorf("%w: %s owes two revisions and none was acknowledged within the write's deadline", ErrRevisionSlotsFull, head)
		}
		return err
	}
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return false, slotsFull(err)
		}
		snap, err := s.readHead(ctx, head)
		if err != nil {
			return false, slotsFull(err)
		}
		if unknown && (snap.source.Ledger.Delta.Op == op || snap.sent.Ledger.Delta.Op == op) {
			if late := snap.late(); late == nil || late.Delta.Op != op {
				return true, nil
			}
			s.logLanded(head, snap.source.Series)
		}
		unknown = false
		if snap.epoch() > snap.publishing.Epoch {
			if err := s.clock.Sleep(ctx, casBackoff(attempt)); err != nil {
				return false, slotsFull(err)
			}
			continue
		}
		if receipt := s.expiry(&snap); receipt != nil {
			if _, err := s.writeExpiry(ctx, &snap, receipt, attempt); err != nil {
				return false, err
			}
			continue
		}
		write, err := decide(&snap, op)
		waited = errors.Is(err, errSlotWait)
		if waited {
			if s.slotHook != nil {
				s.slotHook(head)
			}
			if err := s.clock.Sleep(ctx, slotPoll(attempt)); err != nil {
				return false, slotsFull(err)
			}
			continue
		}
		if err != nil || write == nil {
			return false, err
		}
		ack, err := s.commitHead(ctx, head, snap.frontier, write)
		switch {
		case err == nil:
			late, err := s.landedLate(ctx, head, write, ack.Sequence, op)
			switch {
			case err != nil:
				// The read back did not answer: the next snapshot judges the commit, as it judges
				// one whose acknowledgement was lost.
				unknown = true
			case !late:
				return true, nil
			default:
				s.logLanded(head, write.series)
			}
		case evidenceConflict(err):
			if s.fenceHook != nil {
				s.fenceHook(head, err)
			}
			if err := s.clock.Sleep(ctx, casBackoff(attempt)); err != nil {
				return false, err
			}
		case unknownOutcome(err) && ctx.Err() == nil:
			unknown = true
		default:
			return false, fmt.Errorf("cistore: write %s of %s: %w", write.key, head, err)
		}
	}
}

// logLanded logs a write of head's series that the leader stored at or after the deadline it
// continues (landedLate): no change of the series, and nothing is sent from it.
func (s *Store) logLanded(head cievidence.Head, series string) {
	s.logger.Slog().Info("ci evidence write landed after its deadline", "repo", head.Owner+"/"+head.Repo, "sha", head.SHA, "series", series)
}

// commitHead publishes write under the head fence: at the head's frontier, on the evidence bucket's
// stream, waiting headPublishWait at most for the acknowledgement, which it answers.
func (s *Store) commitHead(ctx context.Context, head cievidence.Head, frontier uint64, write *headWrite) (*jetstream.PubAck, error) {
	ctx, cancel := s.clock.WithTimeout(ctx, headPublishWait)
	defer cancel()
	return s.evidence.Streams().PublishMsg(ctx, &nats.Msg{Subject: evidenceSubject(head, write.key), Data: write.data},
		jetstream.WithExpectLastSequenceForSubject(frontier, evidenceFilter(head)), jetstream.WithExpectStream(evidenceStream))
}

// headWriteHeader is the header block a write of head's state at frontier carries (commitHead): the
// expected last sequence of the head's filter, the filter, and the stream the write expects, the
// headers jetstream.WithExpectLastSequenceForSubject and jetstream.WithExpectStream set on it.
func headWriteHeader(head cievidence.Head, frontier uint64) nats.Header {
	header := nats.Header{}
	header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(frontier, 10))
	header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, evidenceFilter(head))
	header.Set(jetstream.ExpectedStreamHeader, evidenceStream)
	return header
}

// headWriteHeaderBytes is the size of the header block of a write of head's state at its largest,
// its frontier a uint64's twenty digits, as nats.go writes it on the wire: the version line, each
// header's line and the blank line that ends them. The server counts it with the write's data
// against the bucket's stored-value bound, and so does the store (encodeEvidence).
func headWriteHeaderBytes(head cievidence.Head) int {
	size := len("NATS/1.0\r\n") + len("\r\n")
	for key, values := range headWriteHeader(head, math.MaxUint64) {
		for _, value := range values {
			size += len(key) + len(": ") + len(value) + len("\r\n")
		}
	}
	return size
}

// evidenceConflict reports whether err is the stream's refusal of a head write's expectation, by its
// JetStream error code: 10071, the filter's newest message is another, and 10164, a write of the
// filter is still being replicated. bus.IsCASConflict matches the legacy nats error values alone,
// and jetstream.PublishMsg returns a wrapped *jetstream.APIError.
func evidenceConflict(err error) bool {
	var api *jetstream.APIError
	return errors.As(err, &api) && (api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant)
}

// unknownOutcome reports whether err leaves a write's outcome unknown: its acknowledgement did not
// come, which is no proof that the write did not commit.
func unknownOutcome(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout)
}

// slotPoll is the pause before a change that waits for a revision slot reads its head again: 20 ms,
// doubled at each read, never more than 200 ms.
func slotPoll(attempt int) time.Duration {
	wait := 20 * time.Millisecond << min(attempt, 4)
	return min(wait, 200*time.Millisecond)
}

// changeEvidence is a source change of head's evidence record through the head fence, within
// RecordWait (changeSource), followed by the renewal of the head's read request of the contract
// (renewAsk) wherever the head the change leaves owes a whole read (evidenceValue.AskReason): the
// value the change committed, or, where it changed nothing, the stored one, so an unchanged
// redelivery renews the request too. A head that owes none gets no request written. A renewal that
// fails is the change's error, so its caller gives the input again, and that retry, which changes
// nothing, renews the request. It answers the value as apply left it and whether the change
// committed.
//
// A change refused at a bound (bus.ErrTooLarge) whose value keeps a run's last full row
// (evidenceValue.LastFull) commits nothing and keeps no row by dropping one: its input stays pending
// with its caller, a source fact in a pull request's record. The read request its value owed is
// renewed all the same, outside the refused commit, so Dispatch reads the head: the whole answer
// gives the run whole, which ends the row before that answer's own value is judged against its
// bounds. A renewal that fails is joined to the refusal.
func (s *Store) changeEvidence(ctx context.Context, head cievidence.Head, apply func(*evidenceValue, uint64) bool) (evidenceValue, bool, error) {
	if !s.evidence.Opened() {
		return evidenceValue{}, false, nil
	}
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	change, err := s.changeSource(ctx, head, func(value *evidenceValue, seq, _ uint64) bool { return apply(value, seq) })
	if err != nil {
		if refused := change.value; errors.Is(err, bus.ErrTooLarge) && len(refused.LastFull) > 0 && refused.AskReason != "" {
			if renewal := s.renewAsk(ctx, head, refused.AskReason); renewal != nil {
				err = errors.Join(err, renewal)
			}
		}
		return evidenceValue{}, false, err
	}
	if change.owed != "" {
		if err := s.renewAsk(ctx, head, change.owed); err != nil {
			return change.value, change.committed, err
		}
	}
	return change.value, change.committed, nil
}

// sourceChange is what one source change of a head did (changeSource), as the head fence's last
// attempt of it left it: the value as apply left it, written or not, and on a refusal the value the
// refused attempt made, which no commit holds; whether it committed; and the read the head owes once
// it is done, as stored -- the committed value's AskReason, or, where nothing committed, the stored
// series' ("" where the head holds no series).
type sourceChange struct {
	value     evidenceValue
	committed bool
	owed      string
}

// changeSource is a source change of head's evidence record through the head fence, within ctx:
// apply changes the evidence as of the snapshot's source series at the change's sequence, given the
// newest source sequence that snapshot holds (before, headSnapshot.sourceSeq), and answers whether
// it changed it. An unchanged record commits nothing. A change commits one source transition
// (sourceTransition), unless its head owes two revisions already, where it waits for a slot and at
// ctx's end fails with ErrRevisionSlotsFull, its refusal counted and logged (refuseChange). The head
// fence runs apply once for each attempt it decides, and what changeSource answers is the last
// attempt's: the one that committed, where one did. A committed change that moved LegacyGuardAt
// (settleGuards' dated) is logged (logGuardSeeded), and so is one that set or cleared the series'
// LegacyGuardUnreadable (logGuardUnreadable). It renews no read request (changeEvidence).
func (s *Store) changeSource(ctx context.Context, head cievidence.Head, apply func(value *evidenceValue, seq, before uint64) bool) (sourceChange, error) {
	var change sourceChange
	var before uint64
	var stored, series string
	var unreadable bool
	attempt := func(value *evidenceValue, seq uint64) bool { return apply(value, seq, before) }
	committed, err := s.changeHead(ctx, head, func(snap *headSnapshot, op string) (*headWrite, error) {
		before, stored = snap.sourceSeq(), snap.source.AskReason
		series, unreadable = snap.source.Series, snap.source.LegacyGuardUnreadable
		return s.sourceTransition(snap, op, attempt, &change.value)
	})
	if errors.Is(err, ErrRevisionSlotsFull) {
		s.refuseChange(head, refusedSlotsFull, err)
	}
	if err != nil {
		return sourceChange{value: change.value}, err
	}
	change.committed, change.owed = committed, stored
	if committed {
		change.owed = change.value.AskReason
		if change.value.dated != nil {
			s.logGuardSeeded(head, change.value)
		}
		if change.value.Series != series {
			unreadable = false
		}
		if change.value.LegacyGuardUnreadable != unreadable {
			s.logGuardUnreadable(head, change.value)
		}
	}
	return change, nil
}

// askUnknownHead is the read a new series asks where no expiry receipt of its head precedes it
// (sourceTransition): the store held no record of the head, so nothing says what the head's CI did
// before the change that made the record.
const askUnknownHead = "a record made for an unknown head"

// statusesAlone prefixes the read a series owes while commit statuses that name no pull request, a
// `status` webhook's (recordStatus), made it and no pull request has been named since: most commits
// a CI service reports on are no pull request's head, so a read asked for such a status would spend
// the GitHub App's budget on a head nothing settles. renewAsk writes no request for a reason it
// prefixes. A later write that names no pull request either, such as a workflow run's event
// (recordSuite), keeps the prefix while the bucket holds no pull request's record of the head, and
// so does a status whose delivery lists branches that contain the head and none at it
// (statusOffBranchHeads) whatever records the bucket holds; the head's first other source write
// that names a pull request, or that finds such a record, drops it (settleDeferredRead), so the
// series asks its read from then on.
const statusesAlone = "statuses alone: "

// defersRead reports whether a source change of value, by a write that names no pull request and
// finds no record of a pull request that may be at its head, keeps its read deferred
// (statusesAlone): the series defers its read already, or the change makes it (Seq 0) where starts,
// the write being a commit status that names no pull request.
func (value *evidenceValue) defersRead(starts bool) bool {
	return (starts && value.Seq == 0) || strings.HasPrefix(value.AskReason, statusesAlone)
}

// settleDeferredRead sets the read value owes after a source change of its head (writeHead):
// prefixed with statusesAlone where alone, a change that keeps its read deferred (defersRead), and
// unprefixed otherwise. It answers whether it dropped the prefix, which is a change of the series
// in itself: only a committed change leaves the series owing the read, and so renewAsk asking it.
func (value *evidenceValue) settleDeferredRead(alone bool) bool {
	deferred := strings.HasPrefix(value.AskReason, statusesAlone)
	reason := strings.TrimPrefix(value.AskReason, statusesAlone)
	if alone && reason != "" {
		reason = statusesAlone + reason
	}
	value.AskReason = reason
	return deferred && !alone
}

// sourceTransition is one source change of snap's head (D3): the change's next sequence, a new
// series where the head has none, and apply's change at that sequence. A new series asks a whole
// read, whatever its first change: the head had no record (askUnknownHead), or only the receipt of
// its expired series, which the new series names (headLedger.After) and whose history is gone
// (askAfterExpiry). Only a read answer clears that reason (recordAnswer, and RecordUnreadable where
// no cause newer than its boundary stands): every record an observation makes asks a read, though
// one a commit status that names no pull request makes defers it until a pull request is named
// (statusesAlone), and a record an answer makes asks only for what the answer leaves held or
// unresolved (askForHeldRuns).
// Where the change goes depends on the head's slots (headSnapshot.slot): it starts the current
// revision, joins it, or keeps the current revision's text in the kept slot first; with both slots
// owed it waits (errSlotWait). The kept slot takes the text the current revision's first send
// stored, as it is, where that send began, and otherwise the revision's encoding, made here, its
// one. The value carries the sending state the head's newest first send left in the source series,
// while no write of the sending key followed (headSnapshot.carriedSent), and the ledger moved on by
// the change, and is checked against its bounds before it is written (encodeEvidence). The write
// names the deadline the change continues, the snapshot's (headSnapshot.due), none for a series'
// first change. out is the value as apply left it, written or not.
func (s *Store) sourceTransition(snap *headSnapshot, op string, apply func(*evidenceValue, uint64) bool, out *evidenceValue) (*headWrite, error) {
	value := snap.source
	next := snap.nextSeq(s.clock.Now())
	if value.Seq == 0 {
		value = evidenceValue{Kind: evidenceKind, Series: id.New(), Record: cievidence.Record{Head: snap.head}, AskReason: askUnknownHead, FirstSeq: next}
		if snap.receipt != nil {
			value.AskReason = askAfterExpiry
		}
	}
	slot := snap.slot()
	var kept *keptRevision
	if slot == slotKeep {
		var text []byte
		var err error
		if snap.collecting() {
			text, err = s.encodeRevision(snap.source.revision())
		} else {
			text, err = snap.text(owedRevision{owedRange: owedRange{snap.source.LowestSeq, snap.source.Seq}})
		}
		if err != nil {
			return nil, fmt.Errorf("cistore: the revision %d of %s has no text for the kept slot: %w", snap.source.Seq, snap.head, err)
		}
		kept = &keptRevision{Seq: snap.source.Seq, LowestSeq: snap.source.LowestSeq, Text: text}
	}
	if slot != slotJoin {
		value.AnswersRead = false
	}
	changed := apply(&value, next)
	*out = value
	if !changed {
		return nil, nil
	}
	if slot == slotFull {
		return nil, errSlotWait
	}
	value.settleGuards(s.clock.Now())
	acked := snap.acked()
	if value.Kept != nil && value.Kept.Seq <= acked {
		value.Kept = nil
	}
	if kept != nil {
		value.Kept = kept
	}
	value.Sent, value.SentText = snap.carriedSent(), nil
	if slot != slotJoin {
		value.LowestSeq = next
	}
	value.Seq = next
	value.Complete = value.Read != nil && !value.holdsForRead() && value.Unreadable == ""
	delta := ledgerDelta{Kind: transitionChange, Seq: next, Op: op}
	if slot == slotJoin {
		delta.Kind = transitionJoin
	}
	value.Ledger = snap.follow(value.Series, delta)
	if snap.receipt != nil {
		value.Ledger.After = snap.receipt.Series
	}
	value.Ledger.Changes++
	if slot == slotJoin {
		value.Ledger.Joined++
	}
	value.Ledger.owe(snap.modeOf(snap.sent, value.Series), owedRanges(value, acked))
	data, err := s.encodeEvidence(&value)
	*out = value
	if err != nil {
		return nil, err
	}
	return &headWrite{key: sourceKeyPrefix + value.Series, data: data, series: value.Series, deadline: snap.due}, nil
}

// encodeEvidence is value's stored value (frameSource), checked against its bounds before commit
// (D7, D16), each on its bytes as stored or sent: its record, the value without its sending state
// and its texts, at most maxRecordBytes compressed and decompressing to at most
// cievidence.DecodedRevisionBytes, run output giving way first (logged), identity and status never;
// its current revision one a reader takes (the store's encoder, cievidence.EncodeRevision, which
// writes no text that decompresses to more); and the framed value within its bound (frameEvidence).
// A value that passes a bound is refused with its reason (refuseChange) and nothing is written: no
// frozen text is trimmed, no accepted run dropped, and no run's last full row (LastFull) trimmed or
// dropped, its output included, since a revision carries that row whole.
func (s *Store) encodeEvidence(value *evidenceValue) ([]byte, error) {
	head := value.Record.Head
	record, decoded, err := recordBytes(value)
	if err != nil {
		return nil, err
	}
	if record == nil || len(record) > maxRecordBytes {
		// Drop output before any identity or source state. The change still holds every run and
		// status.
		for i := range value.Record.CheckRuns {
			value.Record.CheckRuns[i].Output = cievidence.Output{}
		}
		if record, decoded, err = recordBytes(value); err != nil {
			return nil, err
		}
		switch {
		case record == nil:
			err := fmt.Errorf("%w: evidence of %s decompresses to %d bytes without output, bound %d", bus.ErrTooLarge, head, decoded, cievidence.DecodedRevisionBytes)
			s.refuseChange(head, refusedDecodedBound, err)
			return nil, err
		case len(record) > maxRecordBytes:
			err := fmt.Errorf("%w: evidence of %s is %d bytes compressed without output, bound %d", bus.ErrTooLarge, head, len(record), maxRecordBytes)
			s.refuseChange(head, refusedRecordBound, err)
			return nil, err
		}
		s.logger.Slog().Warn("ci evidence output dropped at record bound", "repo", head.Owner+"/"+head.Repo, "sha", head.SHA,
			"bytes", len(record), "decoded_bytes", decoded, "bound", maxRecordBytes)
	}
	if _, err := s.encodeRevision(value.revision()); err != nil {
		err = fmt.Errorf("cistore: the change %d of %s makes no revision a reader takes: %w", value.Seq, head, err)
		s.refuseChange(head, refusedRevision, err)
		return nil, err
	}
	return s.frameEvidence(value, record)
}

// frameEvidence is value's stored value, record its record compressed as stored: framed with the
// kept revision's frozen text, the sending state it carries, compressed, and its current revision's
// first-send text (frameSource), and checked, every part counted, within maxEvidenceValueBytes
// together with the header block of the write that carries it (headWriteHeaderBytes), as the server
// counts it. Its fullest is a value that keeps a revision while its current revision's send began:
// the record and two frozen texts. A value that passes the bound is refused with its reason
// (refuseChange) and nothing is written: no frozen text is trimmed.
func (s *Store) frameEvidence(value *evidenceValue, record []byte) ([]byte, error) {
	head := value.Record.Head
	frame := sourceFrame{record: record, sent: value.SentText}
	if value.Kept != nil {
		frame.kept = value.Kept.Text
	}
	if value.Sent != nil {
		sending, err := json.Marshal(value.Sent)
		if err != nil {
			return nil, err
		}
		if frame.sending, err = deflateValue(sending); err != nil {
			return nil, err
		}
	}
	if headers := headWriteHeaderBytes(head); frame.size()+headers > maxEvidenceValueBytes {
		err := fmt.Errorf("%w: evidence of %s is %d bytes stored with the revision it keeps and %d of its write's headers, bound %d: its record %d bytes, its kept text %d, its sending state %d and its current revision's first-send text %d",
			bus.ErrTooLarge, head, frame.size(), headers, maxEvidenceValueBytes, len(frame.record), len(frame.kept), len(frame.sending), len(frame.sent))
		s.refuseChange(head, refusedValueBound, err)
		return nil, err
	}
	return frameSource(frame), nil
}

// recordBytes is value's record as stored: its JSON, which leaves out its sending state and its
// texts, compressed (deflateValue), and the size of that JSON. A JSON of more than
// cievidence.DecodedRevisionBytes, which no reader takes, it does not compress, and answers nil.
func recordBytes(value *evidenceValue) ([]byte, int, error) {
	plain, err := json.Marshal(value)
	if err != nil || len(plain) > cievidence.DecodedRevisionBytes {
		return nil, len(plain), err
	}
	record, err := deflateValue(plain)
	return record, len(plain), err
}

// refuseChange counts and logs a source change of head the store refused before commit, for reason
// (one of the refused* reasons): its input stays pending with its caller, and nothing is dropped in
// silence.
func (s *Store) refuseChange(head cievidence.Head, reason string, err error) {
	repo := head.Owner + "/" + head.Repo
	s.refusals.add(repo, reason)
	s.logger.Slog().Warn("ci evidence record refused", "repo", repo, "sha", head.SHA, "refusal", reason, "reason", err.Error())
}

// refusalCounts counts the source changes a store refused before commit, by repository and reason
// (refuseChange): the counts of the process's hourly accounting. It is bounded by the repositories
// the store writes and the five reasons there are.
type refusalCounts struct {
	mu     sync.Mutex
	counts map[refusalKey]uint64
}

type refusalKey struct{ repo, reason string }

func (r *refusalCounts) add(repo, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.counts == nil {
		r.counts = make(map[refusalKey]uint64)
	}
	r.counts[refusalKey{repo, reason}]++
}

// count is how many changes of repo the store refused for reason.
func (r *refusalCounts) count(repo, reason string) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counts[refusalKey{repo, reason}]
}

// pendingRevision is the next revision a head owes, as its send takes it (startSend): the series it
// is of, its range, whether the source keeps it in its kept slot, and its text.
type pendingRevision struct {
	series string
	owedRevision
	text []byte
}

// startSend takes the next revision head owes, in the order of their sequence, and commits its
// first send under the head fence before the caller publishes it (D3, the join and send start race):
// a change that commits first moves the frontier, and the send reads again; a send whose first
// send began already (a send again, after a failure, a lost acknowledgement or a crash) commits
// nothing and keeps the revision's sequence and the text its first send stored. The first send of a
// kept revision publishes the text the kept slot holds and writes the sending state; the first send
// of the current revision encodes its text, the revision's one encoding, and commits it in the source
// series beside the sending state (freezeSend). A first send committed while the setting is on
// activates the head in the current epoch (sentValue.Activated), where its own first frozen send of
// the epoch did not already; one committed while the setting is off activates nothing. It answers
// false where the head owes nothing: a series that is due is expired before it (changeHead), so no
// expired revision is sent, and a first send the leader stored at or after the deadline it continues
// is answered nothing to send, its series' receipt written after it.
func (s *Store) startSend(ctx context.Context, head cievidence.Head) (pendingRevision, bool, error) {
	if s.sendHook != nil {
		s.sendHook(ctx, head)
	}
	var next pendingRevision
	_, err := s.changeHead(ctx, head, func(snap *headSnapshot, op string) (*headWrite, error) {
		next = pendingRevision{}
		owed := snap.owed()
		if len(owed) == 0 {
			return nil, nil
		}
		next = pendingRevision{series: snap.source.Series, owedRevision: owed[0]}
		if sending := snap.sending(); sending != nil && *sending == owed[0].owedRange {
			text, err := snap.text(owed[0])
			next.text = text
			return nil, err
		}
		sent := snap.sentFor(snap.source.Series)
		sending := owed[0].owedRange
		sent.Sending, sent.Failures, sent.Failure = &sending, 0, ""
		if snap.publishing.on() {
			sent.Activated = snap.publishing.Epoch
		}
		sent.Ledger = snap.follow(sent.Series, ledgerDelta{Kind: transitionSend, Seq: sending.Seq, Op: op})
		sent.Ledger.owe(snap.modeOf(sent, sent.Series), owedRanges(snap.source, snap.acked()))
		var write *headWrite
		var err error
		if owed[0].kept {
			next.text = snap.source.Kept.Text
			write, err = sent.write()
		} else {
			write, err = s.freezeSend(snap, sent, &next)
		}
		if write != nil {
			write.series, write.deadline = sent.Series, snap.due
		}
		return write, err
	})
	if err != nil {
		return pendingRevision{}, false, err
	}
	return next, next.Seq != 0, nil
}

// freezeSend is the write of the first send of snap's current revision (D3, D7): the revision's
// text, encoded here through the store's encoder, the one encoding the revision ever has, stored in
// the source series as the exact bytes next's publish sends, with sent, the sending state the send
// begins, beside it, so the text and the state commit together under the head fence before the
// publish. The record is the one the snapshot read, written as its stored bytes, not compressed
// again, save that the text of a kept revision the stream acknowledged, which nothing sends again, is
// let go with it, and the framed value is held to its bound (frameEvidence).
func (s *Store) freezeSend(snap *headSnapshot, sent sentValue, next *pendingRevision) (*headWrite, error) {
	text, err := s.encodeRevision(snap.source.revision())
	if err != nil {
		return nil, fmt.Errorf("cistore: the revision %d of %s does not encode: %w", snap.source.Seq, snap.head, err)
	}
	value := snap.source
	record := snap.sourceRecord
	if value.Kept != nil && value.Kept.Seq <= snap.acked() {
		// The record without the kept revision is shorter than the one the store took, so it is
		// within the decoded bound that one was.
		value.Kept = nil
		var decoded int
		if record, decoded, err = recordBytes(&value); err != nil {
			return nil, err
		}
		if record == nil {
			return nil, fmt.Errorf("%w: evidence of %s decompresses to %d bytes, bound %d", bus.ErrTooLarge, snap.head, decoded, cievidence.DecodedRevisionBytes)
		}
	}
	value.Sent, value.SentText = &sent, text
	data, err := s.frameEvidence(&value, record)
	if err != nil {
		return nil, err
	}
	next.text = text
	return &headWrite{key: sourceKeyPrefix + value.Series, data: data}, nil
}

// ackSend marks rev acknowledged under the head fence and counts it published once, by its flags,
// where the same obligation is still owed: rev's series is the head's, and the head owes rev's
// range. A sequence already acknowledged, and a revision the head no longer owes, commit nothing. An
// acknowledgement that finds rev's series no longer the head's, its receipt written first
// (changeHead), commits nothing and is logged late: the receipt counted the revision expired while
// owed, and no acknowledgement moves that outcome. It answers whether the acknowledgement committed.
func (s *Store) ackSend(ctx context.Context, head cievidence.Head, rev pendingRevision, settled, complete bool) (bool, error) {
	expired := false
	committed, err := s.changeHead(ctx, head, func(snap *headSnapshot, op string) (*headWrite, error) {
		expired = snap.source.Series != rev.series
		if snap.source.Series != rev.series || snap.acked() >= rev.Seq || !snap.owes(rev.owedRange) {
			return nil, nil
		}
		sent := snap.sentFor(rev.series)
		sent.Acked = rev.Seq
		if sent.Sending != nil && sent.Sending.Seq <= rev.Seq {
			sent.Sending, sent.Failures, sent.Failure = nil, 0, ""
		}
		sent.Ledger = snap.follow(rev.series, ledgerDelta{Kind: transitionAck, Seq: rev.Seq, Op: op})
		sent.Ledger.Published.add(settled, complete)
		sent.Ledger.owe(snap.modeOf(sent, rev.series), owedRanges(snap.source, rev.Seq))
		return sent.write()
	})
	if err == nil && !committed && expired {
		s.logger.Slog().Warn("ci revision acknowledged after its expiry", "repo", head.Owner+"/"+head.Repo, "sha", head.SHA, "series", rev.series,
			"seq", rev.Seq, "lowest_seq", rev.LowestSeq)
	}
	return committed, err
}

// failSend records a failed send of rev for reason under the head fence: the revision stays owed,
// frozen, with its failures counted. A revision whose send is no longer the head's, its series'
// expired among them, records nothing. It answers the failures of rev's send so far, the one
// recorded included.
func (s *Store) failSend(ctx context.Context, head cievidence.Head, rev pendingRevision, reason string) (uint32, error) {
	var failures uint32
	_, err := s.changeHead(ctx, head, func(snap *headSnapshot, op string) (*headWrite, error) {
		failures = 0
		sending := snap.sending()
		if snap.source.Series != rev.series || sending == nil || *sending != rev.owedRange {
			return nil, nil
		}
		sent := snap.sentFor(rev.series)
		sent.Failures++
		sent.Failure = reason
		failures = sent.Failures
		sent.Ledger = snap.follow(rev.series, ledgerDelta{Kind: transitionFail, Seq: rev.Seq, Reason: reason, Op: op})
		sent.Ledger.Failed.add(reason)
		sent.Ledger.owe(snap.modeOf(sent, rev.series), owedRanges(snap.source, snap.acked()))
		return sent.write()
	})
	return failures, err
}

// owes reports whether the head owes the revision of range r.
func (snap *headSnapshot) owes(r owedRange) bool {
	for _, owed := range snap.owed() {
		if owed.owedRange == r {
			return true
		}
	}
	return false
}
