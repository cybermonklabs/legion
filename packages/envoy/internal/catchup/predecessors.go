package catchup

import (
	"bytes"
	"cmp"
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
// revision, whether it holds no value (no message or a delete marker), the bytes it holds, the
// identity of ENVOY_MAILBOXES that those name, "" where they do not decode, and the value they are
// under the identity read, the zero value under another.
type progressKey struct {
	name    string
	subject string
	last    uint64
	empty   bool
	data    []byte
	under   string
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
	key := progressKey{name: name, subject: subject, last: msg.Sequence, data: msg.Data}
	if read == keyMarker {
		key.empty = true
		return key, nil
	}
	value, err := listenerwire.DecodeCatchup[listenerwire.CatchupPredecessorProgress](msg.Data)
	if err != nil {
		s.logger.Warn("catch-up read a predecessor progress that does not decode, and takes it as none", "subject", subject, "error", err)
		return key, nil
	}
	key.under = value.MailboxStreamID
	if key.under == identity {
		key.value = value
	}
	return key, nil
}

type progressChange struct {
	before, after listenerwire.CatchupPredecessorProgress
	unconfirmed   []byte
	expected      uint64
	stored        bool
}

func (s *Service) changeProgress(ctx context.Context, conn *bus.Client, sid, cid, pred, identity string, change func(listenerwire.CatchupPredecessorProgress) (listenerwire.CatchupPredecessorProgress, bool)) (progressChange, error) {
	return s.changeProgressObserved(ctx, conn, sid, cid, pred, identity, change, nil)
}

func (s *Service) changeProgressObserved(ctx context.Context, conn *bus.Client, sid, cid, pred, identity string, change func(listenerwire.CatchupPredecessorProgress) (listenerwire.CatchupPredecessorProgress, bool), superseded func(progressChange)) (progressChange, error) {
	var result progressChange
	for {
		key, err := s.readProgress(ctx, conn, sid, cid, pred, identity)
		if err != nil {
			return result, err
		}
		if result.unconfirmed != nil && bytes.Equal(key.data, result.unconfirmed) {
			result.stored, result.unconfirmed = true, nil
		}
		next, changed := change(key.value)
		if !changed {
			return result, nil
		}
		next.MailboxStreamID = identity
		data, err := listenerwire.EncodeCatchup(next)
		if err != nil {
			return result, fmt.Errorf("encode the predecessor progress %s: %w", key.subject, err)
		}
		same := bytes.Equal(key.data, data)
		err = s.writeProgress(ctx, conn, key, data)
		if errors.Is(err, bus.ErrUnacknowledged) {
			if same {
				return result, err
			}
			if result.unconfirmed != nil && result.expected != key.last && superseded != nil {
				superseded(result)
			}
			result = progressChange{before: key.value, after: next, unconfirmed: data, expected: key.last}
		}
		switch {
		case err == nil:
			if same && result.stored {
				return result, nil
			}
			if result.unconfirmed != nil && result.expected != key.last && superseded != nil {
				superseded(result)
			}
			return progressChange{before: key.value, after: next, stored: true}, nil
		case ctx.Err() != nil:
			return result, ctx.Err()
		case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectExists), errors.Is(err, bus.ErrUnacknowledged):
		default:
			return result, fmt.Errorf("write the predecessor progress %s: %w", key.subject, err)
		}
	}
}

// writeProgress writes data as the value of the progress key read as key, on the condition that the
// key has not changed since that read, through the guard (createIfAbsent) where it holds no value.
func (s *Service) writeProgress(ctx context.Context, conn *bus.Client, key progressKey, data []byte) error {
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
		ack, err := conn.UpdateKeyAck(attempt, native.PositionsBucket, key.name, data, expected)
		if err == nil && ack.Duplicate {
			return 0, bus.ErrUnacknowledged
		}
		return ack.Sequence, err
	}
	if key.empty {
		_, err := s.createIfAbsent(ctx, conn, positionsStream, key.subject, kindProgress, write)
		return err
	}
	_, err := write(ctx, key.last)
	return err
}

// progressStands reports whether the progress read as key is still the stored one, by a write
// conditional on the revision read: true once the write is acknowledged, and false where a newer
// revision refused it. A server that lost its quorum answers a read from an older record, but
// acknowledges no write. It writes the stored bytes again where they are a progress under taken's
// identity, and the empty progress where the key holds no value, one that does not decode or one
// under an earlier identity (capture.earlier), none of which says anything of a send under taken's.
// A value under any other identity stays as it is, since taken's may be the older reading: that is an
// error, and so is any other end of the write.
func (s *Service) progressStands(ctx context.Context, conn *bus.Client, taken capture, key progressKey) (bool, error) {
	data := key.data
	if key.under != taken.identity {
		if key.under != "" {
			earlier, err := taken.earlier(key.under)
			if err != nil {
				return false, err
			}
			if !earlier {
				return false, fmt.Errorf("the predecessor progress %s is under the identity %q of %s, which names %s and whose recovery records do not hold it", key.subject, key.under, native.MailboxStream, taken.identity)
			}
		}
		var err error
		if data, err = listenerwire.EncodeCatchup(listenerwire.CatchupPredecessorProgress{MailboxStreamID: taken.identity}); err != nil {
			return false, fmt.Errorf("encode the predecessor progress %s: %w", key.subject, err)
		}
	}
	switch err := s.writeProgress(ctx, conn, key, data); {
	case err == nil:
		return true, nil
	case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectExists):
		return false, nil
	default:
		return false, fmt.Errorf("write the predecessor progress %s again: %w", key.subject, err)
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
		changed, err := s.changeProgress(ctx, conn, sid, cid, entry.Session, identity, func(value listenerwire.CatchupPredecessorProgress) (listenerwire.CatchupPredecessorProgress, bool) {
			target := min(entry.LastSeq, value.SentThrough)
			if target <= value.Progress {
				return value, entry.LastSeq > value.SentThrough
			}
			value.Progress = target
			value.Unsent = unsentAbove(value.Unsent, target)
			return value, true
		})
		if changed.stored && changed.after.Progress > changed.before.Progress && entry.LastSeq > changed.after.SentThrough {
			s.logger.Warn("catch-up stored a predecessor progress report capped at the last sequence it sent", "session", sid, "context", cid, "predecessor", entry.Session, "reported", entry.LastSeq)
		}
		if err != nil {
			return err
		}
		progress, err := s.readProgress(ctx, conn, sid, cid, entry.Session, identity)
		if err != nil {
			return err
		}
		s.visibilityWaits.forgetInherited(sid, cid, identity, entry.Session, progress.value.Progress)
	}
	return nil
}

func (s *Service) raiseSentThrough(ctx context.Context, conn *bus.Client, sid, cid, pred, identity string, sends *predecessorSends) error {
	stored, err := s.changeProgressObserved(ctx, conn, sid, cid, pred, identity, func(value listenerwire.CatchupPredecessorProgress) (listenerwire.CatchupPredecessorProgress, bool) {
		next, _, changed := sends.raised(value)
		return next, changed
	}, func(previous progressChange) {
		s.logProgressMerges(sid, cid, pred, sends, previous)
	})
	s.logProgressMerges(sid, cid, pred, sends, stored)
	return err
}

func (s *Service) logProgressMerges(sid, cid, pred string, sends *predecessorSends, stored progressChange) {
	if !sends.merges || !stored.stored && stored.unconfirmed == nil {
		return
	}
	_, merges, _ := sends.raised(stored.before)
	message := "catch-up merged two unsent ranges of a predecessor's progress, so a refusal of a copy between them is answered copy_not_found"
	if !stored.stored {
		message = "catch-up may have merged two unsent ranges of a predecessor's progress, so a refusal of a copy between them may be answered copy_not_found"
	}
	for _, merge := range merges {
		s.logger.Warn(message,
			"session", sid, "context", cid, "predecessor", pred,
			"range_first", merge.low.First, "range_last", merge.high.Last, "between_first", merge.low.Last+1, "between_last", merge.high.First-1)
	}
}

// predecessorSends is what an inherited read sent N of one predecessor's mailboxes: through, its
// last frame, a copy or a gap item in a copy's place; sent, ascending, each copy it sent; unsent,
// ascending, each copy it read and did not send that N could still inherit (inheritLater), whether
// passed over at selection, withheld at its send or stood in for by a gap item; and merges, whether
// the read sent a frame that the progress it read had room for only with stored ranges merged.
type predecessorSends struct {
	through uint64
	sent    []uint64
	unsent  []uint64
	merges  bool
}

// framed records the read's frame of seq, a gap item where item holds. The read sends its frames in
// stream order, so sent stays ascending.
func (p *predecessorSends) framed(seq uint64, item bool) {
	if !item {
		p.sent = append(p.sent, seq)
	}
	p.through = seq
}

// decided records whether seq holds a copy N could still inherit that the read does not send.
func (p *predecessorSends) decided(seq uint64, unsent bool) {
	switch i, found := slices.BinarySearch(p.unsent, seq); {
	case unsent && !found:
		p.unsent = slices.Insert(p.unsent, i, seq)
	case !unsent && found:
		p.unsent = slices.Delete(p.unsent, i, i+1)
	}
}

// applied is value with the read's sends applied (unsentWalk), and whether they change it.
func (p *predecessorSends) applied(value listenerwire.CatchupPredecessorProgress) (listenerwire.CatchupPredecessorProgress, bool) {
	walk := newUnsentWalk(value)
	for _, seq := range p.sent {
		walk.follow(seq, false, p.unsent)
	}
	walk.follow(p.through, true, p.unsent)
	return walk.value, walk.value.SentThrough != value.SentThrough || !slices.Equal(walk.value.Unsent, value.Unsent)
}

// raised is value as the read's raise stores it, the merges it holds, and whether it differs from
// value: value with the read's sends applied, and, where that takes more ranges than a progress
// holds and the read merges, value's own ranges merged first (merged). Sends that no merge makes fit
// answer the value past the bound, which does not encode.
func (p *predecessorSends) raised(value listenerwire.CatchupPredecessorProgress) (listenerwire.CatchupPredecessorProgress, []rangeMerge, bool) {
	after, changed := p.applied(value)
	over := len(after.Unsent) - listenerwire.CatchupPredecessorProgressUnsentMax
	if over <= 0 || !p.merges {
		return after, nil, changed
	}
	unsent, merges := p.merged(value.Unsent, over)
	if len(merges) < over {
		return after, nil, changed
	}
	value.Unsent = unsent
	after, _ = p.applied(value)
	return after, merges, true
}

// fit reports whether a progress that holds value has room for the read's sends (raised).
func (p *predecessorSends) fit(value listenerwire.CatchupPredecessorProgress) bool {
	after, _, _ := p.raised(value)
	return len(after.Unsent) <= listenerwire.CatchupPredecessorProgressUnsentMax
}

// rangeMerge is one merge of two neighbouring unsent ranges, low and high, into a range that also
// holds the sequences between them.
type rangeMerge struct {
	low, high listenerwire.CatchupUnsentRange
}

// merged is ranges, a stored progress's, after up to n merges of two neighbours, the lowest first,
// and those merges. Two neighbours merge only where the read sent no copy from the last sequence of
// the one through the first of the other. With such a copy the sends, applied after the merge,
// split the range again and free no place; without one each merge leaves one range fewer.
func (p *predecessorSends) merged(ranges []listenerwire.CatchupUnsentRange, n int) ([]listenerwire.CatchupUnsentRange, []rangeMerge) {
	var merges []rangeMerge
	after := make([]listenerwire.CatchupUnsentRange, 0, len(ranges))
	for _, r := range ranges {
		if last := len(after) - 1; last >= 0 && len(merges) < n {
			if i, _ := slices.BinarySearch(p.sent, after[last].Last); i == len(p.sent) || p.sent[i] > r.First {
				merges = append(merges, rangeMerge{low: after[last], high: r})
				after[last].Last = r.Last
				continue
			}
		}
		after = append(after, r)
	}
	return after, merges
}

// unsentWalk is a predecessor progress as the frames of one page leave it, followed in stream order:
// value, whose unsent ranges may pass the bound a progress encodes, and open, above which the walk
// knows that the service sent no copy: the later of the last copy the page sent and sent_through as
// stored. The page may send again only some of the copies at or below that one, and N still holds the
// others, while every read that raised it sent nothing above it. A read that raises it later takes its
// own sends out of the ranges.
type unsentWalk struct {
	value listenerwire.CatchupPredecessorProgress
	open  uint64
}

func newUnsentWalk(value listenerwire.CatchupPredecessorProgress) unsentWalk {
	value.Unsent = slices.Clone(value.Unsent)
	return unsentWalk{value: value, open: value.SentThrough}
}

// follow takes the walk to the page's next frame, of seq, a gap item where item holds. A frame above
// sent_through raises it, and the copies of unsent between them, the frame's own included, join the
// ranges as one range, which starts right after open and may hold sequences of other records too, or
// as more of the last range where that one reaches open. So the ranges of two pages with no copy sent
// between them join. A copy sent leaves the range that holds it.
func (w *unsentWalk) follow(seq uint64, item bool, unsent []uint64) {
	if seq > w.value.SentThrough {
		first, _ := slices.BinarySearch(unsent, w.value.SentThrough+1)
		end, _ := slices.BinarySearch(unsent, seq+1)
		w.value.SentThrough = seq
		if first < end {
			if last := len(w.value.Unsent) - 1; last >= 0 && w.value.Unsent[last].Last >= w.open {
				w.value.Unsent[last].Last = unsent[end-1]
			} else {
				w.value.Unsent = append(w.value.Unsent, listenerwire.CatchupUnsentRange{First: w.open + 1, Last: unsent[end-1]})
			}
		}
	}
	if item {
		return
	}
	w.open = max(w.open, seq)
	i, _ := slices.BinarySearchFunc(w.value.Unsent, seq, func(r listenerwire.CatchupUnsentRange, seq uint64) int { return cmp.Compare(r.Last, seq) })
	if i == len(w.value.Unsent) || w.value.Unsent[i].First > seq {
		return
	}
	switch r := w.value.Unsent[i]; {
	case r.First == r.Last:
		w.value.Unsent = slices.Delete(w.value.Unsent, i, i+1)
	case r.First == seq:
		w.value.Unsent[i].First++
	case r.Last == seq:
		w.value.Unsent[i].Last--
	default:
		w.value.Unsent[i].Last = seq - 1
		w.value.Unsent = slices.Insert(w.value.Unsent, i+1, listenerwire.CatchupUnsentRange{First: seq + 1, Last: r.Last})
	}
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
		floors:   predecessorFloors(in.conn, in.identity, row.Predecessor),
		links:    newMailboxChain(in.identity, progress.value.Progress, false),
	}, nil
}

// predecessorFloors reads the floors of pred's own contexts under identity on conn, each once.
func predecessorFloors(conn *bus.Client, identity, pred string) *mergedView {
	return &mergedView{sid: pred, identity: identity, floors: map[string]uint64{}, conn: conn}
}

// inheritVerdict is what the successor inherits of a record of a predecessor's mailboxes.
// inheritLater is a copy that only the successor's scope, a project's visibility or the link's
// effective end, which the role service can move later, keeps back now.
type inheritVerdict int

const (
	inheritNever inheritVerdict = iota
	inheritLater
	inheritNow
	inheritGap
)

// inheritable is the verdict of msg, a record of p's mailboxes above the successor's progress through
// p, whose frame is frame, under applied, the applied copy a final decision reads, nil for the
// newest.
func (s *Service) inheritable(ctx context.Context, in *inheritance, p *predecessor, msg bus.SubjectMessage, frame native.Frame, applied *passView) (inheritVerdict, error) {
	if frame.Mailbox == native.MailboxKindSession && frame.MailboxSession == p.row.Predecessor && frame.Item.Type == native.ItemTypeGap && frame.Item.Gap != nil {
		floor, err := s.floor(ctx, p.floors, frame.MailboxContext)
		if err != nil || frame.Sequence <= floor {
			return inheritNever, err
		}
		return inheritGap, nil
	}
	direct, err := s.directMail(ctx, p.row.Predecessor, p.floors, frame)
	if err != nil || !direct {
		return inheritNever, err
	}
	if !beforeEnd(p, msg) {
		return inheritLater, nil
	}
	var taken bool
	item := frame.Item.Copy
	if _, _, _, _, mergeState := native.ParseMergeStateSubject(item.OriginSubject); mergeState {
		view, err := s.decisionView(ctx, in.conn, applied)
		if err != nil {
			return inheritNever, err
		}
		verdict, err := s.githubCopyVerdict(ctx, in.conn, view, in.scope, frame, msg.Data)
		if err != nil {
			return inheritNever, err
		}
		taken = verdict == copySend
	} else if taken, err = s.permitted(ctx, in.conn, &visibilities{view: applied}, in.scope, item.OriginProject, item.OriginSubject); err != nil {
		return inheritNever, err
	}
	if !taken {
		return inheritLater, nil
	}
	return inheritNow, nil
}

// directMail reports whether frame, a record of pred's mailboxes, is pred's direct mail above the
// floor of its context, which no change of a scope or of a visibility turns.
func (s *Service) directMail(ctx context.Context, pred string, floors *mergedView, frame native.Frame) (bool, error) {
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
	return err == nil && frame.Sequence > floor, err
}

// inheritedRecord is a record of a predecessor's mailboxes that an inherited read delivers: what the
// successor inherits of it, the frame builder's refusal of a record in the range the successor
// inherits from, nil for one the builder frames, whether the predecessor check told a retention gap
// before it that is the successor's (successorsGap), and that gap's missing sequence.
type inheritedRecord struct {
	msg     bus.SubjectMessage
	inherit inheritVerdict
	refused error
	wait    error
	gap     bool
	missing uint64
}

// nextCopies reads the next record of p's mailboxes from from at the leader on in.conn, checks the
// predecessor it names (chainStep), and answers each record that delivers at or below the captured
// tail, those a re-read healed first, with what the successor inherits of it (inheritedCopy), up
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
		inherit, refused, err := s.inheritedCopy(ctx, in, p, record.msg)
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
		records = append(records, inheritedRecord{msg: record.msg, inherit: inherit, refused: refused, gap: gap, missing: missing})
		if refused != nil {
			break
		}
	}
	return records, nil
}

// inheritedCopy is what the successor inherits of msg, a record of p's mailboxes: nothing at or below
// its progress through p, and inheritable's verdict above it. A record in the range the read serves
// that the frame builder refuses (storedFrame) is neither inherited nor passed over: refused is the
// builder's refusal, and the read ends before it. One at or below its context's floor, which the
// predecessor's context handled, is passed with no count.
func (s *Service) inheritedCopy(ctx context.Context, in *inheritance, p *predecessor, msg bus.SubjectMessage) (inherit inheritVerdict, refused error, err error) {
	if !aboveProgress(p, msg) {
		return inheritNever, nil, nil
	}
	frame, refused := storedFrame(msg, in.identity, in.requestID)
	if refused != nil {
		if !slices.Contains(msg.Header[native.HeaderMarker], native.MarkerGap) && !beforeEnd(p, msg) {
			return inheritNever, nil, nil
		}
		above, err := s.aboveFloor(ctx, p, msg.Subject, msg.Sequence)
		if err != nil || !above {
			return inheritNever, nil, err
		}
		return inheritNever, refused, nil
	}
	inherit, err = s.inheritable(ctx, in, p, msg, frame, nil)
	return inherit, nil, err
}

// aboveProgress reports whether p is not live and msg is above the successor's progress through p.
func aboveProgress(p *predecessor, msg bus.SubjectMessage) bool {
	return p.row.State != PredecessorLive && msg.Sequence > p.progress.value.Progress
}

// beforeEnd reports whether msg was stored before the effective end of the link to p.
func beforeEnd(p *predecessor, msg bus.SubjectMessage) bool {
	return msg.Time.Before(p.row.EffectiveEnd)
}

// inheritedCopyAt is inheritedCopy's verdict of msg, whose frame the builder already gave, under
// the applied copy that the final decision before its send reads.
func (s *Service) inheritedCopyAt(ctx context.Context, in *inheritance, p *predecessor, msg bus.SubjectMessage, frame native.Frame, applied *passView) (inheritVerdict, error) {
	if !aboveProgress(p, msg) {
		return inheritNever, nil
	}
	return s.inheritable(ctx, in, p, msg, frame, applied)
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
// of the marker's mailbox is stored.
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
				if record.inherit == inheritNow || record.inherit == inheritGap || record.refused != nil {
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
	item = record.inherit != inheritNow && record.inherit != inheritGap && copyRecord(in, record.msg)
	if record.inherit == inheritNow || item {
		delete(o, record.msg.Subject)
		return missing, item
	}
	o[record.msg.Subject] = missing
	return 0, false
}

func (s *Service) applyProgress(ctx context.Context, sid, cid string, report native.ProgressReport) error {
	if s.chain == nil {
		return errNoChainReader
	}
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
