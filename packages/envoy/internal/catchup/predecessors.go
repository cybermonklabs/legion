package catchup

import (
	"context"
	"errors"
	"fmt"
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
// the identity read.
type progressKey struct {
	name    string
	subject string
	last    uint64
	empty   bool
	value   listenerwire.CatchupPredecessorProgress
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
		key.value = value
	}
	return key, nil
}

// An unacknowledged write may already be durable. Reading its revision again avoids overwriting
// progress another replica committed while this replica waited for the acknowledgement. A key that
// holds no value is written through the guard (createIfAbsent): a value it finds is read again as a
// refused write's is, and a record the leader cannot read is an error.
func (s *Service) changeProgress(ctx context.Context, conn *bus.Client, sid, cid, pred, identity string, change func(listenerwire.CatchupPredecessorProgress) (listenerwire.CatchupPredecessorProgress, bool)) (bool, error) {
	var unconfirmed *listenerwire.CatchupPredecessorProgress
	for {
		key, err := s.readProgress(ctx, conn, sid, cid, pred, identity)
		if err != nil {
			return false, err
		}
		if unconfirmed != nil && key.value == *unconfirmed {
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
			attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
			defer cancel()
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
			unconfirmed = &next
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

func (s *Service) raiseSentThrough(ctx context.Context, conn *bus.Client, sid, cid, pred, identity string, seq uint64) error {
	_, err := s.changeProgress(ctx, conn, sid, cid, pred, identity, func(value listenerwire.CatchupPredecessorProgress) (listenerwire.CatchupPredecessorProgress, bool) {
		if value.SentThrough >= seq {
			return value, false
		}
		value.SentThrough = seq
		return value, true
	})
	return err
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
// its mailboxes the walk reads from its progress on.
type predecessor struct {
	row      ChainRow
	progress progressKey
	floors   *mergedView
	links    *mailboxChain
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
// successor inherits from, nil for one the builder frames, and whether the predecessor check told a
// retention gap before it that is the successor's (successorsGap).
type inheritedRecord struct {
	msg      bus.SubjectMessage
	eligible bool
	refused  error
	wait     error
	gap      bool
}

// nextCopies reads the next record of p's mailboxes from from at the leader on in.conn, checks the
// predecessor it names (chainStep), and answers each record that delivers at or below the captured
// tail, those a re-read healed first, with whether the successor inherits it (inheritedCopy), up
// to one the frame builder refuses; none where no record remains through the tail.
func (s *Service) nextCopies(ctx context.Context, in *inheritance, p *predecessor, from uint64) ([]inheritedRecord, error) {
	if from > in.tail {
		return nil, nil
	}
	msg, err := in.conn.NextBySubject(ctx, native.MailboxStream, native.SessionMailboxPrefix+p.row.Predecessor+".*", from)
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
		gap := false
		if p.links.tells(record) {
			var gapErr error
			if gap, gapErr = s.successorsGap(ctx, p, record.msg, record.missing); gapErr != nil {
				return nil, gapErr
			}
		}
		if err != nil {
			if errors.Is(err, errVisibilityWait) {
				if wait := (*copyWaitError)(nil); errors.As(err, &wait) {
					wait.key = copyKey{mailbox: record.msg.Subject, identity: in.identity, seq: record.msg.Sequence}
				}
				records = append(records, inheritedRecord{msg: record.msg, wait: err, gap: gap})
				break
			}
			return nil, err
		}
		records = append(records, inheritedRecord{msg: record.msg, eligible: eligible, refused: refused, gap: gap})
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

// owedGaps holds, by mailbox subject, a retention gap of the successor's that a predecessor's check
// told before a record that cannot carry it, a marker or a record that frames as no data copy: the
// mailbox's next copy carries it.
type owedGaps map[string]bool

// due reports whether a retention gap of the successor's comes before record: its own, or one its
// mailbox owes.
func (o owedGaps) due(record inheritedRecord) bool {
	return record.gap || o[record.msg.Subject]
}

// carry reports whether a retention gap of the successor's comes before record, due, and whether
// record carries it as a gap item in its place, item, which a data copy not for the successor does;
// a copy for the successor carries it on its own frame. A due gap that record cannot carry stays
// owed to its mailbox's next copy.
func (o owedGaps) carry(in *inheritance, record inheritedRecord) (due, item bool) {
	if due = o.due(record); !due {
		return false, false
	}
	item = !record.eligible && copyRecord(in, record.msg)
	if record.eligible || item {
		delete(o, record.msg.Subject)
	} else {
		o[record.msg.Subject] = true
	}
	return true, item
}

func (s *Service) applyProgress(ctx context.Context, sid, cid string, report native.ProgressReport) error {
	if len(report) == 0 {
		return nil
	}
	taken, err := s.captureTail(ctx, s.store)
	if err != nil {
		return err
	}
	chain, err := s.readChain(ctx, sid)
	if err != nil {
		return err
	}
	return s.storeProgress(ctx, s.store, sid, cid, taken.identity, chain, report)
}
