package catchup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type PredecessorState string

const (
	PredecessorLive         PredecessorState = "live"
	PredecessorUnresponsive PredecessorState = "unresponsive"
	PredecessorGone         PredecessorState = "gone"
)

type ChainRow struct {
	Successor    string
	Predecessor  string
	EffectiveEnd time.Time
	State        PredecessorState
}

type ChainPage struct {
	Rows         []ChainRow
	Continuation string
	Restart      bool
}

// The role service owns the chain's transport. Restart invalidates the whole walk so a changed
// chain or an unavailable page cannot authorize copies from an incomplete predecessor list.
type ChainReader interface {
	ReadChain(ctx context.Context, sid, continuation string) (ChainPage, error)
}

var errNoChainReader = errors.New("catchup: no chain reader is bound")

// SweepWatermarkReader reads the sweep watermark of a role mailbox subject from the role service's
// catch-up endpoint: the sequence at or below which the role service committed to delete, before it
// deleted anything there.
type SweepWatermarkReader interface {
	ReadSweepWatermark(ctx context.Context, roleSubject string) (uint64, error)
}

var errNoSweepWatermarkReader = errors.New("catchup: no sweep-watermark reader is bound")

// sweepWatermark is roleSubject's sweep watermark as the bound reader answers it. With no reader
// bound it answers errNoSweepWatermarkReader, never 0, so a role predecessor that only the
// watermark explains stays unexplained and its read answers unavailable.
func (s *Service) sweepWatermark(ctx context.Context, roleSubject string) (uint64, error) {
	if s.sweepWatermarks == nil {
		return 0, errNoSweepWatermarkReader
	}
	watermark, err := s.sweepWatermarks.ReadSweepWatermark(ctx, roleSubject)
	if err != nil {
		return 0, fmt.Errorf("read the sweep watermark of %s: %w", roleSubject, err)
	}
	return watermark, nil
}

func (s *Service) readChain(ctx context.Context, sid string) ([]ChainRow, error) {
	if s.chain == nil {
		return nil, errNoChainReader
	}
	var rows []ChainRow
	continuation := ""
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		page, err := s.chain.ReadChain(ctx, sid, continuation)
		if err != nil {
			return nil, fmt.Errorf("read the chain of %s: %w", sid, err)
		}
		if page.Restart {
			if continuation == "" {
				return nil, fmt.Errorf("the first page of the chain of %s answered restart", sid)
			}
			rows, continuation = nil, ""
			continue
		}
		rows = append(rows, page.Rows...)
		if page.Continuation == "" {
			break
		}
		continuation = page.Continuation
	}
	seen := map[string]bool{sid: true}
	successor := sid
	for _, row := range rows {
		switch {
		case row.Successor != successor:
			return nil, fmt.Errorf("the chain of %s links %s to %s after %s", sid, row.Successor, row.Predecessor, successor)
		case !native.ValidNativeSessionID(row.Predecessor) || seen[row.Predecessor]:
			return nil, fmt.Errorf("the chain of %s names the predecessor %q again or no session id of the native path", sid, row.Predecessor)
		case row.State != PredecessorLive && row.State != PredecessorUnresponsive && row.State != PredecessorGone:
			return nil, fmt.Errorf("the chain of %s names %s in the state %q", sid, row.Predecessor, row.State)
		}
		seen[row.Predecessor] = true
		successor = row.Predecessor
	}
	return rows, nil
}

// progressKey is a predecessor's progress key as read at the leader: its name and subject, its last
// revision, whether it holds no value (no message or a delete marker), and the value it holds under
// the identity read, with that value's encoding as stored.
type progressKey struct {
	name    string
	subject string
	last    uint64
	empty   bool
	value   listenerwire.CatchupPredecessorProgress
	data    []byte
}

func (s *Service) readProgress(ctx context.Context, conn *bus.Client, sid, cid, pred, identity string) (progressKey, error) {
	name, err := native.PredecessorProgressKey(sid, cid, pred)
	if err != nil {
		return progressKey{}, err
	}
	subject, err := native.PredecessorProgressKeySubject(sid, cid, pred)
	if err != nil {
		return progressKey{}, err
	}
	msg, read, err := s.readKey(ctx, conn, positionsStream, subject, ReadMissKey)
	if err != nil {
		return progressKey{}, fmt.Errorf("read the predecessor progress %s: %w", subject, err)
	}
	if read == keyUnlisted {
		return progressKey{name: name, subject: subject, empty: true}, nil
	}
	key := progressKey{name: name, subject: subject, last: msg.Sequence}
	if read == keyMarker {
		key.empty = true
		return key, nil
	}
	value, err := listenerwire.DecodeCatchup[listenerwire.CatchupPredecessorProgress](msg.Data)
	if err != nil {
		s.logger.Warn("catch-up read a predecessor progress that does not decode, and takes it as none", "subject", subject, "error", err)
		return key, nil
	}
	if value.MailboxStreamID == identity {
		key.value, key.data = value, msg.Data
	}
	return key, nil
}

// An unacknowledged write may already be durable. Reading its revision again avoids overwriting
// progress another replica committed while this replica waited for the acknowledgement; the value
// has one encoding, so the key holds that write where it holds the bytes the write sent. A key that
// holds no value is written through the guard (createIfAbsent): a value it finds is read again as a
// refused write's is, and a record the leader cannot read is an error.
func (s *Service) changeProgress(ctx context.Context, conn *bus.Client, sid, cid, pred, identity string, change func(listenerwire.CatchupPredecessorProgress) (listenerwire.CatchupPredecessorProgress, bool)) (bool, error) {
	var unconfirmed []byte
	for {
		key, err := s.readProgress(ctx, conn, sid, cid, pred, identity)
		if err != nil {
			return false, err
		}
		if unconfirmed != nil && bytes.Equal(key.data, unconfirmed) {
			return true, nil
		}
		next, changed := change(key.value)
		if !changed {
			return false, nil
		}
		next.MailboxStreamID = identity
		data, err := listenerwire.EncodeCatchup(next)
		if err != nil {
			return false, fmt.Errorf("encode the predecessor progress %s: %w", key.subject, err)
		}
		write := func(ctx context.Context, expected uint64) (uint64, error) {
			attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
			defer cancel()
			kind := kindProgressWrite
			if key.empty {
				kind = kindProgress
			}
			if err := s.hooks.conditional(attempt, kind, key.subject, expected); err != nil {
				return 0, err
			}
			return conn.UpdateKey(attempt, native.PositionsBucket, key.name, data, expected)
		}
		if key.empty {
			_, err = s.createIfAbsent(ctx, conn, positionsStream, key.subject, kindProgress, write)
		} else {
			_, err = write(ctx, key.last)
		}
		switch {
		case err == nil:
			return true, nil
		case ctx.Err() != nil:
			return false, ctx.Err()
		case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectExists):
		case errors.Is(err, bus.ErrUnacknowledged):
			unconfirmed = data
		default:
			return false, fmt.Errorf("write the predecessor progress %s: %w", key.subject, err)
		}
	}
}

func (s *Service) storeProgress(ctx context.Context, conn *bus.Client, sid, cid, identity string, chain []ChainRow, report native.ProgressReport) error {
	states := make(map[string]PredecessorState, len(chain))
	for _, row := range chain {
		states[row.Predecessor] = row.State
	}
	for _, entry := range report {
		if state, ok := states[entry.Session]; !ok || state == PredecessorLive {
			continue
		}
		var capped bool
		changed, err := s.changeProgress(ctx, conn, sid, cid, entry.Session, identity, func(value listenerwire.CatchupPredecessorProgress) (listenerwire.CatchupPredecessorProgress, bool) {
			capped = entry.LastSeq > value.SentThrough
			target := min(entry.LastSeq, value.SentThrough)
			if target <= value.Progress {
				return value, capped && value.MailboxStreamID != identity
			}
			value.Progress = target
			value.Unsent = unsentAbove(value.Unsent, target)
			return value, true
		})
		if err != nil {
			return err
		}
		progress, err := s.readProgress(ctx, conn, sid, cid, entry.Session, identity)
		if err != nil {
			return err
		}
		s.visibilityWaits.forgetInherited(sid, cid, identity, entry.Session, progress.value.Progress)
		if changed && capped {
			s.logger.Warn("catch-up stored a predecessor progress report capped at the last sequence it sent", "session", sid, "context", cid, "predecessor", entry.Session, "reported", entry.LastSeq)
		}
	}
	return nil
}

// raiseSentThrough stores what an inherited read sent N of pred's mailboxes (applied) on pred's
// progress key, in one compare-and-set on its revision.
func (s *Service) raiseSentThrough(ctx context.Context, conn *bus.Client, sid, cid, pred, identity string, sends *predecessorSends) error {
	_, err := s.changeProgress(ctx, conn, sid, cid, pred, identity, sends.applied)
	return err
}

// predecessorSends is what an inherited read sent N of one predecessor's mailboxes: through, its
// last frame, a copy or a gap item in a copy's place; sent, ascending, each copy it sent; and
// unsent, ascending, each other record of those mailboxes its selection read, whether passed over
// there, withheld at its send or stood in for by a gap item.
type predecessorSends struct {
	through uint64
	sent    []uint64
	unsent  []uint64
}

// framed records the read's frame of seq, a gap item where item holds. The read sends its frames in
// stream order, so sent stays ascending.
func (p *predecessorSends) framed(seq uint64, item bool) {
	if item {
		p.withheld(seq)
	} else {
		p.sent = append(p.sent, seq)
	}
	p.through = max(p.through, seq)
}

// withheld records seq as a record the read did not send N.
func (p *predecessorSends) withheld(seq uint64) {
	if i, found := slices.BinarySearch(p.unsent, seq); !found {
		p.unsent = slices.Insert(p.unsent, i, seq)
	}
}

// fits reports whether value, with the read's sends and its frame of seq (a gap item where item
// holds) applied, holds at most listenerwire.CatchupPredecessorProgressUnsentMax unsent ranges. The
// read ends its page before a frame that does not fit, so no range ever holds a copy it sent, and
// the successor's progress, which passes the ranges below its last handled copy, frees them.
func (p *predecessorSends) fits(value listenerwire.CatchupPredecessorProgress, seq uint64, item bool) bool {
	next := predecessorSends{through: p.through, sent: slices.Clip(p.sent), unsent: slices.Clip(p.unsent)}
	next.framed(seq, item)
	after, _ := next.applied(value)
	return len(after.Unsent) <= listenerwire.CatchupPredecessorProgressUnsentMax
}

// applied is value with the read's sends applied, and whether they change it. Each copy the read
// sent leaves the unsent ranges. Where the read's last frame is above sent_through, sent_through
// rises to it, and each record above the stored sent_through and at or below that frame that the
// read did not send joins them: records with no sent copy between them share one range, which may
// also hold sequences of no record of these mailboxes, and a range that starts just after the one
// before it merges into it. Ranges at or below progress drop.
func (p *predecessorSends) applied(value listenerwire.CatchupPredecessorProgress) (listenerwire.CatchupPredecessorProgress, bool) {
	unsent := make([]listenerwire.CatchupUnsentRange, 0, len(value.Unsent)+1)
	for _, r := range value.Unsent {
		i, _ := slices.BinarySearch(p.sent, r.First)
		for ; i < len(p.sent) && p.sent[i] <= r.Last; i++ {
			if p.sent[i] > r.First {
				unsent = append(unsent, listenerwire.CatchupUnsentRange{First: r.First, Last: p.sent[i] - 1})
			}
			r.First = p.sent[i] + 1
		}
		if r.First <= r.Last {
			unsent = append(unsent, r)
		}
	}
	raised := p.through > value.SentThrough
	if raised {
		j, _ := slices.BinarySearch(p.sent, value.SentThrough+1)
		i, _ := slices.BinarySearch(p.unsent, value.SentThrough+1)
		open := false
		for _, seq := range p.unsent[i:] {
			if seq > p.through {
				break
			}
			between := false
			for ; j < len(p.sent) && p.sent[j] < seq; j++ {
				between = true
			}
			if n := len(unsent); n > 0 && (open && !between || unsent[n-1].Last+1 == seq) {
				unsent[n-1].Last = seq
			} else {
				unsent = append(unsent, listenerwire.CatchupUnsentRange{First: seq, Last: seq})
			}
			open = true
		}
		value.SentThrough = p.through
	}
	unsent = unsentAbove(unsent, value.Progress)
	changed := raised || !slices.Equal(unsent, value.Unsent)
	value.Unsent = unsent
	return value, changed
}

// unsentAbove is ranges without their sequences at or below progress.
func unsentAbove(ranges []listenerwire.CatchupUnsentRange, progress uint64) []listenerwire.CatchupUnsentRange {
	for len(ranges) > 0 && ranges[0].Last <= progress {
		ranges = ranges[1:]
	}
	if len(ranges) > 0 && ranges[0].First <= progress {
		ranges = slices.Clone(ranges)
		ranges[0].First = progress + 1
	}
	return ranges
}

// inheritance is one request's walk of its session's predecessors: conn is the connection the walk
// reads and writes the stores on.
type inheritance struct {
	sid, cid     string
	identity     string
	tail         uint64
	requestID    string
	scope        contextScope
	conn         *bus.Client
	visibilities visibilities
}

// predecessor is one gone or unresponsive predecessor of an inherited read's walk: its chain row,
// its progress key, the floors of its own contexts, and the predecessor check of the records of
// its mailboxes the walk reads from its progress on. end is where those records end (mailboxEnd),
// once bounded says that the walk has read it.
type predecessor struct {
	row      ChainRow
	progress progressKey
	floors   *mergedView
	links    *mailboxChain
	end      uint64
	bounded  bool
}

// predecessorOf is the walk of row's predecessor from the successor's stored progress through it.
func (s *Service) predecessorOf(ctx context.Context, in *inheritance, row ChainRow) (*predecessor, error) {
	progress, err := s.readProgress(ctx, in.conn, in.sid, in.cid, row.Predecessor, in.identity)
	if err != nil {
		return nil, err
	}
	return &predecessor{
		row:      row,
		progress: progress,
		floors:   &mergedView{sid: row.Predecessor, identity: in.identity, floors: map[string]uint64{}, conn: in.conn},
		links:    newMailboxChain(in.identity, progress.value.Progress, false),
	}, nil
}

func (s *Service) inheritable(ctx context.Context, in *inheritance, pred string, floors *mergedView, frame native.Frame, data []byte) (bool, error) {
	return s.inheritableAt(ctx, in, pred, floors, frame, data, nil)
}

func (s *Service) inheritableAt(ctx context.Context, in *inheritance, pred string, floors *mergedView, frame native.Frame, data []byte, applied *passView) (bool, error) {
	item := frame.Item.Copy
	if frame.Mailbox != native.MailboxKindSession || frame.MailboxSession != pred || frame.Item.Type != native.ItemTypeCopy || item == nil {
		return false, nil
	}
	// A predecessor's own agent input is its direct mail; the successor must receive it only to
	// refuse and dead-letter it, never as ordinary mail.
	input := native.ParseAgentInputSubject(item.OriginSubject)
	if !directTo(item.OriginSubject, pred) && (input.Class != native.AgentInputInFamily || input.Input.Session != pred) {
		return false, nil
	}
	floor, err := s.floor(ctx, floors, frame.MailboxContext)
	if err != nil || frame.Sequence <= floor {
		return false, err
	}
	if _, _, _, _, mergeState := native.ParseMergeStateSubject(item.OriginSubject); mergeState {
		view, err := s.decisionView(ctx, in.conn, applied)
		if err != nil {
			return false, err
		}
		verdict, err := s.githubCopyVerdict(ctx, in.conn, view, in.scope, frame, data)
		return verdict == copySend, err
	}
	return s.permitted(ctx, in.conn, &visibilities{view: applied}, in.scope, item.OriginProject, item.OriginSubject)
}

// inheritedRecord is a record of a predecessor's mailboxes that an inherited read delivers:
// whether the successor inherits it, the frame builder's refusal of a record in the range the
// successor inherits from, nil for one the builder frames, whether the predecessor check told a
// retention gap before it that is the successor's (successorsGap), and that gap's missing sequence.
type inheritedRecord struct {
	msg      bus.SubjectMessage
	eligible bool
	refused  error
	wait     error
	gap      bool
	missing  uint64
}

// nextCopies reads the next record of p's mailboxes from from at the leader on in.conn, checks the
// predecessor it names (chainStep), and answers each record that delivers at or below the captured
// tail, those a re-read healed first, with whether the successor inherits it (inheritedCopy), up
// to one the frame builder refuses; none where no record remains through the tail, which the newest
// record of the mailboxes, read before the first, shows (mailboxEnd).
func (s *Service) nextCopies(ctx context.Context, in *inheritance, p *predecessor, from uint64) ([]inheritedRecord, error) {
	if from > in.tail {
		return nil, nil
	}
	mailboxes := native.SessionMailboxPrefix + p.row.Predecessor + ".*"
	if !p.bounded {
		end, err := s.mailboxEnd(ctx, in.conn, in.identity, mailboxes, in.tail)
		if err != nil {
			return nil, err
		}
		p.end, p.bounded = end, true
	}
	if from > p.end {
		return nil, nil
	}
	msg, err := s.nextStored(ctx, in.conn, native.MailboxStream, mailboxes, from, ReadMissMailbox)
	if errors.Is(err, bus.ErrNoMessage) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the mailboxes of %s from %d: %w", p.row.Predecessor, from, err)
	}
	step, err := s.chainStep(ctx, in.conn, p.links, msg)
	if err != nil {
		return nil, err
	}
	var records []inheritedRecord
	for _, record := range step.deliveries(msg) {
		if record.msg.Sequence > in.tail {
			break
		}
		eligible, refused, err := s.inheritedCopy(ctx, in, p, record.msg)
		gap, missing := false, uint64(0)
		if p.links.tells(record) {
			var gapErr error
			if gap, gapErr = s.successorsGap(ctx, p, record.msg, record.missing); gapErr != nil {
				return nil, gapErr
			}
			if gap {
				missing = record.missing.seq
			}
		}
		if err != nil {
			if errors.Is(err, errVisibilityWait) {
				if wait := (*copyWaitError)(nil); errors.As(err, &wait) {
					wait.key = copyKey{mailbox: record.msg.Subject, identity: in.identity, seq: record.msg.Sequence}
				}
				records = append(records, inheritedRecord{msg: record.msg, wait: err, gap: gap, missing: missing})
				break
			}
			return nil, err
		}
		records = append(records, inheritedRecord{msg: record.msg, eligible: eligible, refused: refused, gap: gap, missing: missing})
		if refused != nil {
			break
		}
	}
	return records, nil
}

// inheritedCopy reports whether the successor inherits msg, a record of p's mailboxes: a copy of a
// gone or unresponsive predecessor above its progress and before its effective end that the
// successor's scope takes (inheritable). A record in that range, and above the floor of the
// context its stored subject names (aboveFloor), that the frame builder refuses (storedFrame) is
// neither inherited nor passed over: refused is the builder's refusal, and the read ends before
// it. One at or below that floor, which the predecessor's context handled, is passed with no count.
func (s *Service) inheritedCopy(ctx context.Context, in *inheritance, p *predecessor, msg bus.SubjectMessage) (eligible bool, refused error, err error) {
	if !inheritedRange(p, msg) {
		return false, nil, nil
	}
	frame, refused := storedFrame(msg, in.identity, in.requestID)
	if refused != nil {
		above, err := s.aboveFloor(ctx, p, msg.Subject, msg.Sequence)
		if err != nil || !above {
			return false, nil, err
		}
		return false, refused, nil
	}
	eligible, err = s.inheritable(ctx, in, p.row.Predecessor, p.floors, frame, msg.Data)
	return eligible, nil, err
}

// inheritedRange reports whether msg lies in the range the successor inherits from p: p is not
// live, and msg is above the successor's progress through p and stored before the link's
// effective end.
func inheritedRange(p *predecessor, msg bus.SubjectMessage) bool {
	return p.row.State != PredecessorLive && msg.Sequence > p.progress.value.Progress && msg.Time.Before(p.row.EffectiveEnd)
}

// inheritedCopyAt is inheritedCopy's verdict of msg, whose frame the builder already gave, under
// the applied copy that the final decision before its send reads.
func (s *Service) inheritedCopyAt(ctx context.Context, in *inheritance, p *predecessor, msg bus.SubjectMessage, frame native.Frame, applied *passView) (bool, error) {
	if !inheritedRange(p, msg) {
		return false, nil
	}
	return s.inheritableAt(ctx, in, p.row.Predecessor, p.floors, frame, msg.Data, applied)
}

// aboveFloor reports whether seq is above the floor of the context that subject, a mailbox subject
// of p's, names. A subject whose context no position key can name is above every floor, so a
// damaged record still stops the read.
func (s *Service) aboveFloor(ctx context.Context, p *predecessor, subject string, seq uint64) (bool, error) {
	owner, ok := strings.CutPrefix(subject, native.SessionMailboxPrefix+p.row.Predecessor+".")
	if _, err := native.NativePositionKey(p.row.Predecessor, owner); !ok || err != nil {
		return true, nil
	}
	floor, err := s.floor(ctx, p.floors, owner)
	return seq > floor, err
}

// successorsGap reports whether a retention gap that the predecessor check told before msg, a
// record of p's mailboxes, for its missing predecessor missing, is the successor's: the missing copy
// is above the successor's stored progress through p, never the last copy the read sent, and above
// the floor of the context msg's subject names, and its time is 0, which tells none, or before the
// link's effective end plus J and S, since fan-out names a time at most J after the copy's stored
// time, on a clock at most S from the server's. The gap is judged by the copy that is missing,
// never by msg, which may be stored past the end or above the floor, and so for a gap on a copy for
// the successor as for an item in the place of one that is not.
func (s *Service) successorsGap(ctx context.Context, p *predecessor, msg bus.SubjectMessage, missing mailboxLink) (bool, error) {
	if missing.seq <= p.progress.value.Progress {
		return false, nil
	}
	if missing.unixMs != 0 && !time.UnixMilli(missing.unixMs).Before(p.row.EffectiveEnd.Add(contracts.PublishAckWindow+s.clockSkew)) {
		return false, nil
	}
	return s.aboveFloor(ctx, p, msg.Subject, missing.seq)
}

// predecessorMail reports whether a predecessor of chain holds a record the successor inherits
// after its progress, at or below the captured tail. A record in that range that the frame builder
// refuses (inheritedCopy) counts as such mail, so the inherited read is asked for and stops at it,
// which counts and alerts, and so does a copy not for the successor before which the predecessor
// check told a retention gap, so the inherited read tells the gap with an item in its place, until
// the successor's progress names that copy. A gap told before a marker counts once the next copy
// of the marker's mailbox is stored, never while the marker is that mailbox's last record.
func (s *Service) predecessorMail(ctx context.Context, in *inheritance, chain []ChainRow) (bool, error) {
	for _, row := range chain {
		if row.State == PredecessorLive {
			continue
		}
		p, err := s.predecessorOf(ctx, in, row)
		if err != nil {
			return false, err
		}
		owed := owedGaps{}
		for from := p.progress.value.Progress + 1; ; {
			records, err := s.nextCopies(ctx, in, p, from)
			if err != nil {
				return false, err
			}
			if len(records) == 0 {
				break
			}
			for _, record := range records {
				if record.wait != nil {
					if owed.due(record) {
						return true, nil
					}
					return false, record.wait
				}
				if record.eligible || record.refused != nil {
					return true, nil
				}
				if _, item := owed.carry(in, record); item {
					return true, nil
				}
			}
			from = records[len(records)-1].msg.Sequence + 1
		}
	}
	return false, nil
}

// copyRecord reports whether msg, a record of a predecessor's mailboxes, frames as a data copy, in
// whose place a retention gap item can stand; a marker or a record the frame builder refuses does
// not.
func copyRecord(in *inheritance, msg bus.SubjectMessage) bool {
	frame, err := storedFrame(msg, in.identity, in.requestID)
	return err == nil && frame.Item.Type == native.ItemTypeCopy
}

// owedGaps holds, for each mailbox subject whose told retention gap waits for its next copy, the
// lowest missing sequence among the gaps it owes.
type owedGaps map[string]uint64

// missing is the lowest missing sequence of the gap record tells or its subject owes, 0 for none.
func (o owedGaps) missing(record inheritedRecord) uint64 {
	owed := o[record.msg.Subject]
	if record.gap && (owed == 0 || record.missing < owed) {
		return record.missing
	}
	return owed
}

func (o owedGaps) due(record inheritedRecord) bool {
	return o.missing(record) != 0
}

// carry is the missing sequence of the gap record's frame tells, 0 for none, and whether a gap item
// goes in record's place; a gap that record cannot carry stays owed by its subject.
func (o owedGaps) carry(in *inheritance, record inheritedRecord) (missing uint64, item bool) {
	if missing = o.missing(record); missing == 0 {
		return 0, false
	}
	item = !record.eligible && copyRecord(in, record.msg)
	if record.eligible || item {
		delete(o, record.msg.Subject)
	} else {
		o[record.msg.Subject] = missing
	}
	return missing, item
}

func (s *Service) applyProgress(ctx context.Context, sid, cid string, report native.ProgressReport) error {
	if len(report) == 0 {
		return nil
	}
	conn, err := s.pinned()
	if err != nil {
		return err
	}
	taken, err := s.captureTail(ctx, conn)
	if err != nil {
		return err
	}
	chain, err := s.readChain(ctx, sid)
	if err != nil {
		return err
	}
	return s.storeProgress(ctx, conn, sid, cid, taken.identity, chain, report)
}
