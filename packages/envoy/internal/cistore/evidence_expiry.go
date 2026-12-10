package cistore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/id"
)

// evidenceLifetime is how long a head's source series lives after its last source change (D3, D15):
// its deadline is the stored time of that change, on the stream leader's clock, plus this. The
// bucket's physical MaxAge (EvidenceBucketConfig) is a day longer, a backstop for a series no sweep
// expired. A store's own lifetime (Store.lifetime) is this in every store but a test's.
const evidenceLifetime = 7 * 24 * time.Hour

// receiptKind is the kind of a source series' terminal expiry receipt (expiredReceipt).
const receiptKind = "ci-expired"

// transitionExpire is the kind of transition an expiry receipt names (ledgerDelta.Kind).
const transitionExpire = "expire"

// askAfterExpiry is the read a series made again after its head's expiry asks (sourceTransition): the
// history the old series held is gone, so the new one asks a whole read whatever its first change.
const askAfterExpiry = "a record made again after expiry"

// continued is what one transition continues (headLedger.Continues): the deadline of the source
// series it follows, in Unix nanoseconds on the stream leader's clock, 0 for a series' first change,
// which follows none, a number whose width stays the same from one deadline to the next, so a
// ledger's length does not move with it; and that series' sequence and the revisions the head owed
// just before the transition. A reader that finds the transition stored at or after that deadline
// takes the series as it stood before it (expiredReceipt).
type continued struct {
	Deadline int64       `json:"deadline,omitempty"`
	Seq      uint64      `json:"seq,omitempty"`
	Owed     []owedRange `json:"owed,omitempty"`
}

// deadline is the deadline c continues, zero for none.
func (c continued) deadline() time.Time {
	if c.Deadline == 0 {
		return time.Time{}
	}
	return time.Unix(0, c.Deadline).UTC()
}

// nanos is at in Unix nanoseconds, 0 for the zero time: a deadline as a ledger records it (continued).
func nanos(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	return at.UnixNano()
}

// peakOwed is the most revisions a head owed after any transition of its series, in each mode
// (headLedger.Peak): the most-owed figures of an hour whose reader missed a transition never name
// fewer than the head owed (D12).
type peakOwed struct {
	Joining uint8 `json:"joining,omitempty"`
	Sending uint8 `json:"sending,omitempty"`
}

// expiredReceipt is the small terminal value an expiry writes over a source series, at its key, in
// place of its evidence (D15): the head and the series, the time of its last source change and its
// logical expiry, its final source sequence, each revision it still owed and their count, the
// post-deadline transition it leaves out, if any, and its final ledger, whose transition follows the
// head's newest and whose expired count holds those revisions. It holds no evidence and no revision
// text. Its recorded time is the stored time of its own message. No write changes it: a new series of
// the head is written under another key, and the bucket's physical MaxAge removes it.
type expiredReceipt struct {
	Kind       string              `json:"kind"`
	Series     string              `json:"series"`
	Head       cievidence.Head     `json:"head"`
	LastChange time.Time           `json:"last_change"`
	ExpiredAt  time.Time           `json:"expired_at"`
	Seq        uint64              `json:"seq"`
	Revisions  []owedRange         `json:"revisions,omitempty"`
	Count      int                 `json:"count"`
	Excluded   *excludedTransition `json:"excluded,omitempty"`
	Ledger     headLedger          `json:"ledger"`
}

// excludedTransition is the transition of a series stored at or after the deadline it continues,
// which the series' receipt leaves out (D3): its number, the number of the transition it followed,
// the identity of the call that wrote it and the sequence it took. It is no change of the series,
// nothing is sent from it, and a writer whose own write it was gives its input again to the head's
// next series.
type excludedTransition struct {
	Transition  uint64 `json:"transition"`
	Predecessor uint64 `json:"predecessor"`
	Op          string `json:"op"`
	Seq         uint64 `json:"seq,omitempty"`
}

// expiryOutcome is what an expiry of one head found (Store.expireHead).
type expiryOutcome int

const (
	// expiryNone: the head's series is not due, or its receipt was already written.
	expiryNone expiryOutcome = iota
	// expiryWritten: this call wrote the series' receipt.
	expiryWritten
	// expiryMissing: the head holds no source series and no receipt, which only the bucket's physical
	// MaxAge removes, so its expiry outcome is lost.
	expiryMissing
)

// own is the ledger of the transition that wrote a source series' message: the sending state's it
// carries where that names the later transition of the series (a first send, Store.freezeSend),
// else the value's own.
func (value evidenceValue) own() headLedger {
	if value.Sent != nil && value.Sent.Series == value.Series && value.Sent.Ledger.Transition > value.Ledger.Transition {
		return value.Sent.Ledger
	}
	return value.Ledger
}

// postDeadline reports whether a transition whose ledger is own, stored at stored, is post-deadline
// (D3): a source change continuing a series, or a first send, whose stored time is at or after the
// deadline it continues. Every reader judges a committed value so, by its own stored time on the
// stream leader's clock: the head fence, the sender and the watcher's accounting alike.
func postDeadline(own headLedger, stored time.Time) bool {
	switch own.Delta.Kind {
	case transitionChange, transitionJoin, transitionSend:
		return own.Continues.Deadline != 0 && stored.UnixNano() >= own.Continues.Deadline
	}
	return false
}

// sourceDeadline is the deadline of a source series whose newest message, stored at stored, was
// written by the transition whose ledger is own: the deadline that message continues where it was a
// first send, which no source change made, or where it is post-deadline, which no reader takes as a
// change; else its own stored time plus lifetime.
func sourceDeadline(own headLedger, stored time.Time, lifetime time.Duration) time.Time {
	if own.Delta.Kind == transitionSend || postDeadline(own, stored) {
		return own.Continues.deadline()
	}
	return stored.Add(lifetime)
}

// late is the ledger of the head's newest transition where that transition is post-deadline, nil
// otherwise: a source change or a first send whose message is the head's frontier. The next
// transition of the head is its series' receipt, so no post-deadline transition is followed by
// another.
func (snap *headSnapshot) late() *headLedger {
	if snap.receipt != nil || snap.frontier == 0 {
		return nil
	}
	switch {
	case snap.frontier == snap.sourceAt:
		if own := snap.source.own(); postDeadline(own, snap.sourceTime) {
			return &own
		}
	case snap.frontier == snap.sentAt && snap.sent.Series == snap.source.Series && snap.source.Series != "":
		if postDeadline(snap.sent.Ledger, snap.sentTime) {
			own := snap.sent.Ledger
			return &own
		}
	}
	return nil
}

// expiry is the receipt snap's head is due, nil where none is: the head holds an active source series,
// and its newest transition is post-deadline or the store's clock is at or past the series' deadline
// (headSnapshot.due). Every writer, sender and sweep checks it before its own transition (changeHead,
// expireHead). The receipt takes the series as it stood at its last accepted transition: a
// post-deadline transition's own delta is left out, so its changes and joins are not counted, and the
// owed revisions, the sequence and the deadline are the ones it continued.
func (s *Store) expiry(snap *headSnapshot) *expiredReceipt {
	if snap.receipt != nil || snap.sourceAt == 0 || snap.source.Series == "" {
		return nil
	}
	late := snap.late()
	if late == nil && s.clock.Now().Before(snap.due) {
		return nil
	}
	newest := snap.ledger()
	accepted := newest
	deadline, seq, owed := snap.due, snap.source.Seq, owedRanges(snap.source, snap.acked())
	var excluded *excludedTransition
	if late != nil {
		excluded = &excludedTransition{Transition: late.Transition, Predecessor: late.Predecessor, Op: late.Delta.Op, Seq: late.Delta.Seq}
		accepted = late.before()
		deadline, seq, owed = late.Continues.deadline(), late.Continues.Seq, accepted.Owed
	}
	ledger := accepted
	ledger.Predecessor, ledger.Transition = newest.Transition, newest.Transition+1
	ledger.Setting, ledger.Epoch = snap.publishing.setting(), max(snap.publishing.Epoch, newest.Epoch)
	ledger.Expired += uint64(len(owed))
	ledger.Owed = nil
	ledger.Continues = continued{Deadline: nanos(deadline), Seq: seq}
	ledger.Delta = ledgerDelta{Kind: transitionExpire, Seq: seq, Op: id.New()}
	return &expiredReceipt{Kind: receiptKind, Series: snap.source.Series, Head: snap.head, LastChange: deadline.Add(-s.lifetime), ExpiredAt: deadline,
		Seq: seq, Revisions: owed, Count: len(owed), Excluded: excluded, Ledger: ledger}
}

// before is the ledger of the series as it stood before l's transition, l the ledger of a
// post-deadline transition (postDeadline), which no reader takes: its predecessor's number, its
// counts less its own delta (a change's or a join's), and the revisions owed before it.
func (l headLedger) before() headLedger {
	accepted := l
	accepted.Transition = l.Predecessor
	switch l.Delta.Kind {
	case transitionChange:
		accepted.Changes--
	case transitionJoin:
		accepted.Changes--
		accepted.Joined--
	}
	accepted.Owed = l.Continues.Owed
	return accepted
}

// encodeReceipt is receipt's stored value: its JSON, compressed, as the record part of a source
// series' frame, with no kept text, sending state or first-send text, so every reader of a source key
// reads it through the one decoder of that frame (inflateSource).
func encodeReceipt(receipt *expiredReceipt) ([]byte, error) {
	plain, err := json.Marshal(receipt)
	if err != nil {
		return nil, err
	}
	record, err := deflateValue(plain)
	if err != nil {
		return nil, err
	}
	return frameSource(sourceFrame{record: record}), nil
}

// writeExpiry commits receipt over snap's source series under the head fence, at snap's frontier, and
// answers whether this call committed it. A refused expectation (another transition of the head
// committed, or one is being replicated) counts nothing and waits before the caller reads the head
// again; an unanswered write is left to that read, which finds the receipt where it committed. Any
// other refusal, a full bucket's among them, leaves the series as it was, its revisions still owed: it
// is logged with its reason and answered.
func (s *Store) writeExpiry(ctx context.Context, snap *headSnapshot, receipt *expiredReceipt, attempt int) (bool, error) {
	data, err := encodeReceipt(receipt)
	if err != nil {
		return false, err
	}
	_, err = s.commitHead(ctx, snap.head, snap.frontier, &headWrite{key: sourceKeyPrefix + receipt.Series, data: data})
	switch {
	case err == nil:
		return true, nil
	case evidenceConflict(err):
		if s.fenceHook != nil {
			s.fenceHook(snap.head, err)
		}
		return false, s.clock.Sleep(ctx, casBackoff(attempt))
	case unknownOutcome(err) && ctx.Err() == nil:
		return false, nil
	}
	s.logger.Slog().Warn("ci revision expiry refused", "repo", snap.head.Owner+"/"+snap.head.Repo, "sha", snap.head.SHA, "series", receipt.Series,
		"count", receipt.Count, "reason", err.Error())
	return false, fmt.Errorf("cistore: the expiry receipt of %s series %s: %w", snap.head, receipt.Series, err)
}

// expireHead is the sweep's expiry of head (D15): it reads the head through the head fence's snapshot
// and, where its series is due (expiry), commits the series' receipt by the head's filter expectation,
// within RecordWait. A transition that committed first, a pre-deadline change, an acknowledgement or
// another sweep's receipt, moves the frontier: this attempt counts nothing and reads the head again,
// and a series a change carried past its deadline lives. A head whose source series the bucket no
// longer holds, with no receipt, is answered expiryMissing: its outcome is lost, and nothing is
// inferred of it.
func (s *Store) expireHead(ctx context.Context, head cievidence.Head) (expiryOutcome, error) {
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return expiryNone, err
		}
		snap, err := s.readHead(ctx, head)
		if err != nil {
			return expiryNone, err
		}
		if snap.epoch() > snap.publishing.Epoch {
			if err := s.clock.Sleep(ctx, casBackoff(attempt)); err != nil {
				return expiryNone, err
			}
			continue
		}
		if snap.receipt == nil && snap.sourceAt == 0 {
			return expiryMissing, nil
		}
		receipt := s.expiry(&snap)
		if receipt == nil {
			return expiryNone, nil
		}
		written, err := s.writeExpiry(ctx, &snap, receipt, attempt)
		if err != nil {
			return expiryNone, err
		}
		if written {
			return expiryWritten, nil
		}
	}
}

// landedLate reports whether write, which committed at the stream sequence sequence, landed
// post-deadline (D3): it continues a deadline (headWrite.deadline) and the leader stored it at or after
// it. The writer reads its own commit back by its sequence from the stream's leader; where a later
// write replaced it, that write is the series' receipt, which names a post-deadline write it left out
// (expiredReceipt.Excluded) by the identity op of the call that made it.
func (s *Store) landedLate(ctx context.Context, head cievidence.Head, write *headWrite, sequence uint64, op string) (bool, error) {
	if write.deadline.IsZero() {
		return false, nil
	}
	msg, ok, err := s.seqOnLeader(ctx, sequence)
	if err != nil {
		return false, err
	}
	if ok && msg.Subject == evidenceSubject(head, write.key) {
		return !msg.Time.Before(write.deadline), nil
	}
	receipt, err := s.readReceipt(ctx, head, write.series)
	if err != nil {
		return false, err
	}
	return receipt != nil && receipt.Excluded != nil && receipt.Excluded.Op == op, nil
}

// readReceipt is the receipt at series' key of head as the stream's leader holds it, nil where the key
// holds none.
func (s *Store) readReceipt(ctx context.Context, head cievidence.Head, series string) (*expiredReceipt, error) {
	msg, ok, err := s.lastOnLeader(ctx, evidenceSubject(head, sourceKeyPrefix+series))
	if err != nil || !ok {
		return nil, err
	}
	_, receipt, _, err := decodeHeadSource(head, msg)
	return receipt, err
}

// decodeReceipt reads record, the JSON of a source key's record part whose kind is receiptKind, as
// the receipt of head at msg's subject. A receipt that names another head, no series, a key other
// than its series', or that carries any other part of a source series' frame, is refused.
func decodeReceipt(head cievidence.Head, msg leaderMessage, record []byte, frame sourceFrame) (*expiredReceipt, error) {
	var receipt expiredReceipt
	if err := json.Unmarshal(record, &receipt); err != nil {
		return nil, fmt.Errorf("cistore: decode the expiry receipt of %s: %w", head, err)
	}
	if receipt.Series == "" || receipt.Head != head || msg.Subject != evidenceSubject(head, sourceKeyPrefix+receipt.Series) ||
		len(frame.kept) > 0 || len(frame.sending) > 0 || len(frame.sent) > 0 || receipt.Count != len(receipt.Revisions) {
		return nil, fmt.Errorf("cistore: invalid expiry receipt of %s at %s", head, msg.Subject)
	}
	return &receipt, nil
}
