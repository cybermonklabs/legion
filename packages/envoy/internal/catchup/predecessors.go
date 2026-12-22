package catchup

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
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

type predecessor struct {
	row      ChainRow
	progress progressKey
	floors   *mergedView
}

func (s *Service) predecessorOf(ctx context.Context, in *inheritance, row ChainRow) (*predecessor, error) {
	progress, err := s.readProgress(ctx, in.conn, in.sid, in.cid, row.Predecessor, in.identity)
	if err != nil {
		return nil, err
	}
	return &predecessor{row: row, progress: progress, floors: &mergedView{sid: row.Predecessor, identity: in.identity, floors: map[string]uint64{}, conn: in.conn}}, nil
}

func (s *Service) inheritable(ctx context.Context, in *inheritance, pred string, floors *mergedView, frame native.Frame) (bool, error) {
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
	return s.permitted(ctx, in.conn, &in.visibilities, in.scope, item.OriginProject, item.OriginSubject)
}

func (s *Service) nextCopy(ctx context.Context, in *inheritance, p *predecessor, from uint64) (bus.SubjectMessage, bool, bool, error) {
	if from > in.tail {
		return bus.SubjectMessage{}, false, false, nil
	}
	msg, err := in.conn.NextBySubject(ctx, native.MailboxStream, native.SessionMailboxPrefix+p.row.Predecessor+".*", from)
	if errors.Is(err, bus.ErrNoMessage) || err == nil && msg.Sequence > in.tail {
		return bus.SubjectMessage{}, false, false, nil
	}
	if err != nil {
		return bus.SubjectMessage{}, false, false, fmt.Errorf("read the mailboxes of %s from %d: %w", p.row.Predecessor, from, err)
	}
	if p.row.State == PredecessorLive || msg.Sequence <= p.progress.value.Progress || !msg.Time.Before(p.row.EffectiveEnd) {
		return msg, true, false, nil
	}
	frame, err := storedFrame(msg, in.identity, in.requestID)
	if err != nil {
		return msg, true, false, nil
	}
	eligible, err := s.inheritable(ctx, in, p.row.Predecessor, p.floors, frame)
	return msg, true, eligible, err
}

func (s *Service) predecessorMail(ctx context.Context, in *inheritance, chain []ChainRow) (bool, error) {
	for _, row := range chain {
		if row.State == PredecessorLive {
			continue
		}
		p, err := s.predecessorOf(ctx, in, row)
		if err != nil {
			return false, err
		}
		for from := p.progress.value.Progress + 1; ; {
			msg, held, eligible, err := s.nextCopy(ctx, in, p, from)
			if err != nil || eligible {
				return eligible, err
			}
			if !held {
				break
			}
			from = msg.Sequence + 1
		}
	}
	return false, nil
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
