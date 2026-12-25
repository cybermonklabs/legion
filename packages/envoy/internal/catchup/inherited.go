package catchup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *Service) serveInherited(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupInheritedRequest) (listenerwire.CatchupInheritedAnswer, bool) {
	receivedAt := s.now()
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupInheritedAnswer, bool) {
		return listenerwire.CatchupInheritedAnswer{RequestID: request.Request, Refusal: refusal}, true
	}
	sid, cid, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbInherited)
	if !ok {
		return refuse(badRequest())
	}
	storeCtx, cancel := context.WithTimeout(ctx, requestWait)
	err := s.applyProgress(storeCtx, sid, cid, request.Progress)
	cancel()
	if err != nil {
		return refuse(s.readRefusal(err, req.Subject(), request.Request))
	}
	data, err := listenerwire.EncodeCatchup(listenerwire.CatchupQueuedRequest{
		SessionID:    sid,
		ContextID:    cid,
		Inherited:    &listenerwire.CatchupInheritedRequest{Request: request.Request, Progress: native.ProgressReport{}, From: request.From},
		ReplySubject: req.Reply(),
		ReceivedAt:   receivedAt,
	})
	if err != nil {
		s.logger.Warn("catch-up refused a request whose reply subject a queued request cannot hold", "subject", req.Subject(), "request_id", request.Request, "error", err)
		return refuse(badRequest())
	}
	if s.queueRequest(ctx, sid, cid, request.Request, data) {
		return listenerwire.CatchupInheritedAnswer{}, false
	}
	return refuse(unavailableRefusal())
}

// inheritedEntry is what an inherited read selected of one predecessor's mailboxes: the copies it
// sends, the last of them, the copies whose frames carry a retention gap that the predecessor
// check told before them, the copies not for the successor in whose place a retention gap item
// goes, which tells such a gap, the missing sequence of the gap each of those tells, the gaps the
// page passes untold (telling), and what the read sends of these mailboxes, which holds each copy
// the selection passed over that the successor could still inherit. walk is progress, the
// successor's stored progress through the predecessor as last read, after the first walked copies
// at selection (fitting), and after the frames sent so far at the sends (place).
type inheritedEntry struct {
	session  string
	last     uint64
	copies   []bus.SubjectMessage
	sizes    []int64
	gaps     map[uint64]bool
	items    map[uint64]bool
	missing  map[uint64]uint64
	untold   []untoldGap
	progress listenerwire.CatchupPredecessorProgress
	sends    predecessorSends
	walk     unsentWalk
	walked   int
}

// untoldGap is a retention gap of the missing sequence missing that the copy at seq would have told.
type untoldGap struct {
	seq, missing uint64
}

func (e *inheritedEntry) add(msg bus.SubjectMessage, size int64, item, gap bool, missing uint64) {
	i, _ := slices.BinarySearchFunc(e.copies, msg.Sequence, func(c bus.SubjectMessage, seq uint64) int { return cmp.Compare(c.Sequence, seq) })
	e.copies = slices.Insert(e.copies, i, msg)
	if i < e.walked {
		e.walked = 0
	}
	e.sizes = slices.Insert(e.sizes, i, size)
	switch {
	case item:
		if e.items == nil {
			e.items = map[uint64]bool{}
		}
		e.items[msg.Sequence] = true
	case gap:
		if e.gaps == nil {
			e.gaps = map[uint64]bool{}
		}
		e.gaps[msg.Sequence] = true
	}
	if item || gap {
		if e.missing == nil {
			e.missing = map[uint64]uint64{}
		}
		e.missing[msg.Sequence] = missing
	}
	e.last = e.copies[len(e.copies)-1].Sequence
}

// passOver records the selection's record at seq, a copy the successor could still inherit, as one
// the read does not send.
func (e *inheritedEntry) passOver(seq uint64) {
	e.sends.decided(seq, true)
	if e.walked > 0 && seq < e.copies[e.walked-1].Sequence {
		e.walked = 0
	}
}

func (e *inheritedEntry) drop() int64 {
	n := len(e.copies) - 1
	seq, size := e.copies[n].Sequence, e.sizes[n]
	delete(e.gaps, seq)
	delete(e.items, seq)
	delete(e.missing, seq)
	e.copies, e.sizes = e.copies[:n], e.sizes[:n]
	e.last = 0
	if n > 0 {
		e.last = e.copies[n-1].Sequence
	}
	return size
}

// fitting is how many of the entry's first n copies the stored progress has room for with none of
// its ranges merged: the read sends each of them and passes over the unsent copies between them. The
// first always counts, since the read merges ranges for it where it must (place).
func (e *inheritedEntry) fitting(n int) int {
	if e.walked == 0 || e.walked > n {
		e.walk, e.walked = newUnsentWalk(e.progress), 0
	}
	for ; e.walked < n; e.walked++ {
		seq := e.copies[e.walked].Sequence
		e.walk.follow(seq, e.items[seq], e.sends.unsent)
		if e.walked > 0 && len(e.walk.value.Unsent) > listenerwire.CatchupPredecessorProgressUnsentMax {
			fits := e.walked
			e.walked = 0
			return fits
		}
	}
	return n
}

// fits reports whether the stored progress has room for the entry's first n copies with its ranges
// merged where that frees a place.
func (e *inheritedEntry) fits(n int) bool {
	sends := predecessorSends{through: e.copies[n-1].Sequence, unsent: e.sends.unsent, merges: true}
	for _, msg := range e.copies[:n] {
		if !e.items[msg.Sequence] {
			sends.sent = append(sends.sent, msg.Sequence)
		}
	}
	return sends.fit(e.progress)
}

// trim drops the entry's copies above through, those from the first that the stored progress has no
// room for (fitting), and, past the page's first copy, those past the page's bytes, or, where a copy
// it would drop tells a retention gap, the copies telling chooses. It answers the page's bytes and
// copies after it, and whether the page ends: a copy dropped, or its bytes past the page's.
func (e *inheritedEntry) trim(bytes, pageBytes int64, taken int, through uint64) (int64, int, bool) {
	n := len(e.copies)
	hard := n
	for hard > 0 && e.copies[hard-1].Sequence > through {
		hard--
	}
	keep := e.fitting(hard)
	size, count := bytes, taken
	for _, dropped := range e.sizes[keep:] {
		size -= dropped
		count--
	}
	for ; keep > 0 && size > pageBytes && count > 1; count-- {
		keep--
		size -= e.sizes[keep]
	}
	if keep < n && len(e.missing) > 0 {
		keep = e.telling(keep, hard)
	}
	for len(e.copies) > keep {
		bytes -= e.drop()
		taken--
	}
	return bytes, taken, keep < n || bytes > pageBytes
}

// telling is how many of the entry's copies a page that would end after the first cut of them keeps,
// so that no copy it drops tells a gap whose missing sequence it passes: the successor's progress
// past that sequence would never have the gap told again. It ends sooner, below every such sequence,
// and where that leaves none of the first cut, it goes on, up to the first hard of them, to the
// fewest that pass none, past the page's bytes, and with stored ranges merged where the progress
// has no room for them otherwise. The selection reads no further once the page's bytes are past its
// budget, so what is past them is one copy, or, where a re-read recovered copies below the gap's,
// at most the copies of that one re-read. Where merges make no room either the unsent ranges' bound
// wins: the page ends after cut, and the gaps it passes go untold.
func (e *inheritedEntry) telling(cut, hard int) int {
	lowest := make([]uint64, len(e.copies)+1)
	for i := len(e.copies) - 1; i >= 0; i-- {
		lowest[i] = lowest[i+1]
		if m, told := e.missing[e.copies[i].Sequence]; told && (lowest[i] == 0 || m < lowest[i]) {
			lowest[i] = m
		}
	}
	tells := func(k int) bool { return lowest[k] == 0 || e.copies[k-1].Sequence < lowest[k] }
	for k := cut; k > 0; k-- {
		if tells(k) {
			return k
		}
	}
	for k := cut + 1; cut > 0 && k <= hard; k++ {
		if !e.fits(k) {
			for _, msg := range e.copies[cut:] {
				if m, told := e.missing[msg.Sequence]; told && m <= e.copies[cut-1].Sequence {
					e.untold = append(e.untold, untoldGap{seq: msg.Sequence, missing: m})
				}
			}
			return cut
		}
		if tells(k) {
			return k
		}
	}
	return 0
}

func (e *inheritedEntry) cutAbove(seq uint64) {
	if e.last > seq {
		e.trim(0, 0, 0, seq)
	}
}

// owes reports whether a copy of the entry at or above seq tells a gap whose missing sequence the
// frames sent so far passed, so a page that ended before seq would lose the gap.
func (e *inheritedEntry) owes(seq uint64) bool {
	for at, missing := range e.missing {
		if at >= seq && missing <= e.sends.through {
			return true
		}
	}
	return false
}

// place is the walk after the entry's next frame, of seq, a gap item where item holds, whether the
// raise merges stored ranges for the read's frames once it goes out, and whether it goes out: the
// page ends before a frame that the progress has no room for, but for the predecessor's first frame
// and for one before which the page cannot end (owes) it merges ranges, and those go out where
// merges make room.
func (e *inheritedEntry) place(seq uint64, item bool) (walk unsentWalk, merges, ok bool) {
	walk = newUnsentWalk(e.walk.value)
	walk.open = e.walk.open
	walk.follow(seq, item, e.sends.unsent)
	if len(walk.value.Unsent) <= listenerwire.CatchupPredecessorProgressUnsentMax {
		return walk, e.sends.merges, true
	}
	if e.sends.through != 0 && !e.owes(seq) {
		return walk, e.sends.merges, false
	}
	sends := predecessorSends{through: seq, sent: e.sends.sent, unsent: e.sends.unsent, merges: true}
	if !item {
		sends.sent = append(slices.Clip(e.sends.sent), seq)
	}
	return walk, true, sends.fit(e.progress)
}

type inheritedStop struct {
	row     int
	msg     bus.SubjectMessage
	refusal error
	wait    error
}

func (s *Service) inherited(ctx context.Context, readBound time.Time, queued listenerwire.CatchupQueuedRequest) (native.InheritedReadAnswer, error) {
	sid, cid := queued.SessionID, queued.ContextID
	request := native.InheritedReadRequest(*queued.Inherited)
	live, err := native.SessionLiveSubject(sid, cid)
	if err != nil {
		return native.InheritedReadAnswer{}, err
	}
	conn, err := s.pinned()
	if err != nil {
		return native.InheritedReadAnswer{}, err
	}
	_, scope, err := s.scopeOn(ctx, conn, sid, cid)
	if err != nil {
		return native.InheritedReadAnswer{}, err
	}
	for {
		taken, err := s.captureTail(ctx, s.store)
		if err != nil {
			return native.InheritedReadAnswer{}, err
		}
		chain, err := s.readChain(ctx, sid)
		if err != nil {
			return native.InheritedReadAnswer{}, err
		}
		start := 0
		if request.From != "" {
			if start = slices.IndexFunc(chain, func(row ChainRow) bool { return row.Predecessor == request.From }); start < 0 {
				return native.InheritedReadAnswer{}, refusedWith(listenerwire.CatchupRefusalBadRequest)
			}
		}
		rows := chain[start:]
		s.hooks.tailCaptured(ctx, queued, taken.tail)
		in := &inheritance{sid: sid, cid: cid, identity: taken.identity, tail: taken.tail, requestID: request.Request, scope: scope, conn: s.store}
		readCtx, cancel := context.WithDeadline(ctx, readBound)
		entries, stop, err := s.selectInherited(readCtx, in, rows)
		cancel()
		if err != nil {
			s.logCopyWait(sid, cid, "inherited", err)
			return native.InheritedReadAnswer{}, err
		}
		changed, err := s.identityChanged(ctx, taken.identity)
		if err != nil {
			return native.InheritedReadAnswer{}, err
		}
		if changed {
			continue
		}
		listed := make([]native.PredecessorSeq, len(rows))
		for i, row := range rows {
			listed[i] = native.PredecessorSeq{Session: row.Predecessor}
			if i < len(entries) {
				listed[i].LastSeq = entries[i].last
			}
		}
		answer, err := native.BuildInheritedReadAnswer(request.Request, listed, s.sourceLimit)
		if err != nil {
			return native.InheritedReadAnswer{}, err
		}
		var ended error
		switch {
		case stop == nil || stop.row >= len(answer.Covered):
		case stop.wait != nil:
			s.logCopyWait(sid, cid, "inherited", stop.wait)
			ended = stop.wait
		default:
			ended = s.refusedItem(stop.msg, stop.refusal)
		}
		if ended != nil {
			for i := range entries {
				entries[i].cutAbove(stop.msg.Sequence)
			}
		}
		covered := min(len(answer.Covered), len(entries))
		answer.Covered, answer.Next = listed[:covered], ""
		if covered < len(rows) {
			answer.Next = rows[covered].Predecessor
		}
		total := 0
		for _, entry := range entries[:covered] {
			total += len(entry.copies)
		}
		copies := make([]*bus.SubjectMessage, 0, total)
		gaps, items := map[uint64]bool{}, map[uint64]bool{}
		mailboxes := map[string]*predecessor{}
		for _, row := range rows[:covered] {
			p, err := s.predecessorOf(ctx, in, row)
			if err != nil {
				return native.InheritedReadAnswer{}, err
			}
			mailboxes[row.Predecessor] = p
		}
		for i := range listed {
			listed[i].LastSeq = 0
		}
		if _, err := s.copyView(ctx, in.conn); err != nil {
			return native.InheritedReadAnswer{}, err
		}
		selected := make(map[string]*inheritedEntry, covered)
		for i := range entries[:covered] {
			entry := &entries[i]
			selected[entry.session] = entry
			entry.progress = mailboxes[entry.session].progress.value
			entry.walk = newUnsentWalk(entry.progress)
			for j := range entries[i].copies {
				copies = append(copies, &entries[i].copies[j])
			}
			for seq := range entries[i].gaps {
				gaps[seq] = true
			}
			for seq := range entries[i].items {
				items[seq] = true
			}
		}
		// Native frames require LastSequence < Sequence, even across predecessor mailboxes.
		slices.SortFunc(copies, func(a, b *bus.SubjectMessage) int { return cmp.Compare(a.Sequence, b.Sequence) })
		var sendErr error
		last := uint64(0)
		for _, msg := range copies {
			frame, err := storedFrame(*msg, taken.identity, request.Request)
			if err != nil {
				sendErr = err
				break
			}
			p := mailboxes[frame.MailboxSession]
			if p == nil {
				sendErr = fmt.Errorf("no predecessor for %s", msg.Subject)
				break
			}
			entry := selected[p.row.Predecessor]
			var item, merges, full bool
			var walk unsentWalk
			verdict, err := s.sendCopy(ctx, bus.SubjectWrite{Subject: live, Data: msg.Data}, func(view passView) (bus.SubjectWrite, copyVerdict, error) {
				full = false
				inherit, err := s.inheritedCopyAt(ctx, in, p, *msg, frame, &view)
				if err != nil {
					return bus.SubjectWrite{}, copyWait, err
				}
				entry.sends.decided(msg.Sequence, inherit == inheritLater)
				item = (items[msg.Sequence] || gaps[msg.Sequence]) && inherit != inheritNow
				if inherit != inheritNow && !item {
					return bus.SubjectWrite{}, copyWithhold, nil
				}
				var fits bool
				if walk, merges, fits = entry.place(msg.Sequence, item); !fits {
					full = true
					return bus.SubjectWrite{}, copyWithhold, nil
				}
				headers, err := native.BuildServiceFrame(native.ServiceFrame{
					Kind: native.FrameKindCatchup, Stored: native.StoredCopy{Subject: msg.Subject, Sequence: msg.Sequence, StoredAt: msg.Time, Headers: msg.Header},
					ReadStreamID: taken.identity, RequestID: request.Request, LastSequence: last,
					RetentionGap: (gaps[msg.Sequence] || items[msg.Sequence]) && !item, RetentionGapItem: item,
				})
				if err != nil {
					return bus.SubjectWrite{}, copyWait, err
				}
				write := bus.SubjectWrite{Subject: live, Header: headers.Map(), Data: msg.Data}
				if item {
					write.Data = nil
				}
				return write, copySend, nil
			})
			if err != nil {
				if wait := (*copyWaitError)(nil); errors.As(err, &wait) {
					wait.key = copyKey{mailbox: frame.Subject, identity: taken.identity, seq: msg.Sequence}
				}
				s.logCopyWait(sid, cid, "inherited", err)
				sendErr = err
				break
			}
			if full {
				for i := range entries[:covered] {
					if entries[i].owes(msg.Sequence) {
						sendErr = fmt.Errorf("the page ends before %d, for which %s's progress has no room, and a copy after it tells a retention gap of %s that the page passed", msg.Sequence, p.row.Predecessor, entries[i].session)
						break
					}
				}
				break
			}
			if verdict != copySend {
				continue
			}
			entry.walk, entry.sends.merges = walk, merges
			entry.sends.framed(msg.Sequence, item)
			for i := range listed[:covered] {
				if listed[i].Session == p.row.Predecessor {
					listed[i].LastSeq = msg.Sequence
				}
			}
			last = msg.Sequence
			s.visibilityWaits.forgetThrough(sid, cid, taken.identity, msg.Subject, 0, msg.Sequence)
			if gaps[msg.Sequence] || items[msg.Sequence] {
				s.countReadMiss(ReadMissMailbox, ReadMissTold)
			}
			s.hooks.framePublished(ctx, queued, msg.Sequence)
		}
		for _, sent := range listed[:covered] {
			if sent.LastSeq != 0 {
				if err := s.raiseSentThrough(ctx, conn, sid, cid, sent.Session, taken.identity, &selected[sent.Session].sends); err != nil {
					return native.InheritedReadAnswer{}, err
				}
			}
		}
		if sendErr != nil {
			return native.InheritedReadAnswer{}, sendErr
		}
		if ended != nil {
			return native.InheritedReadAnswer{}, ended
		}
		for _, entry := range entries[:covered] {
			for _, gap := range entry.untold {
				if gap.missing <= entry.sends.through {
					s.logger.Warn("catch-up passed a retention gap untold: the unsent ranges of a predecessor's progress have no room for the frame that tells it",
						"session", sid, "context", cid, "predecessor", entry.session, "seq", gap.seq, "missing", gap.missing)
				}
			}
		}
		return answer, nil
	}
}

// selectInherited selects the copies of rows' predecessors an inherited read sends, within the
// page's byte budget, the room of each predecessor's progress for unsent ranges and the read's bound.
// It takes each batch of records a read of a predecessor's mailboxes delivers whole, the records a
// re-read recovered among them, before it drops the highest copies the page cannot hold (trim), so
// the page stops at the first copy in stream order that does not fit and passes over no copy below
// it, and it reads no further once the page's bytes are past its budget. A retention gap the
// predecessor check tells goes on the frame of the copy it comes before where that copy is for the
// successor, and as a retention gap item with no body in the place of a copy that is not, which the
// read's answer passes; before a marker it waits for the next copy of the marker's mailbox, which a
// term marker's term writes next. An item the frame builder refuses, or a copy whose decision waits,
// ends the selection before it, and stop names it.
func (s *Service) selectInherited(ctx context.Context, in *inheritance, rows []ChainRow) (entries []inheritedEntry, stop *inheritedStop, err error) {
	s.mu.Lock()
	pageBytes := s.pageBytes
	s.mu.Unlock()
	var bytes int64
	taken := 0
	for i, row := range rows {
		entry := inheritedEntry{session: row.Predecessor}
		ended := false
		if row.State != PredecessorLive {
			p, err := s.predecessorOf(ctx, in, row)
			if err != nil {
				entries, err = s.boundEnded(ctx, entries, err)
				return entries, nil, err
			}
			s.visibilityWaits.forgetInherited(in.sid, in.cid, in.identity, row.Predecessor, p.progress.value.Progress)
			entry.progress = p.progress.value
			owed := owedGaps{}
			for from := p.progress.value.Progress + 1; !ended; {
				records, err := s.nextCopies(ctx, in, p, from)
				if err != nil {
					if entries, err = s.boundEnded(ctx, entries, err); err != nil {
						return nil, nil, err
					}
					ended = true
					break
				}
				if len(records) == 0 {
					break
				}
				from = records[len(records)-1].msg.Sequence + 1
				for _, record := range records {
					if record.wait != nil {
						entry.trim(bytes, pageBytes, taken, record.msg.Sequence)
						entries = append(entries, entry)
						return entries, &inheritedStop{row: i, msg: record.msg, wait: record.wait}, nil
					}
					if record.refused != nil {
						bytes, taken, _ = entry.trim(bytes, pageBytes, taken, record.msg.Sequence)
						stop, ended = &inheritedStop{row: i, msg: record.msg, refusal: record.refused}, true
						break
					}
					missing, item := owed.carry(in, record)
					due := missing != 0
					if record.inherit == inheritLater {
						entry.passOver(record.msg.Sequence)
					}
					if record.inherit != inheritNow && !item {
						continue
					}
					msg := record.msg
					headers, err := native.BuildServiceFrame(native.ServiceFrame{
						Kind:         native.FrameKindCatchup,
						Stored:       native.StoredCopy{Subject: msg.Subject, Sequence: msg.Sequence, StoredAt: msg.Time, Headers: msg.Header},
						ReadStreamID: in.identity,
						RequestID:    in.requestID,
						// The page's frames are chained in stream order only after selection; the
						// sequence just below this copy's is the longest Nats-Last-Sequence its frame
						// can carry.
						LastSequence:     msg.Sequence - 1,
						RetentionGap:     due && !item,
						RetentionGapItem: item,
					})
					if err != nil {
						return nil, nil, fmt.Errorf("build the frame of %d: %w", msg.Sequence, err)
					}
					size := frameBytes(headers, msg.Data)
					entry.add(msg, size, item, due && !item, missing)
					bytes += size
					taken++
				}
				var full bool
				bytes, taken, full = entry.trim(bytes, pageBytes, taken, math.MaxUint64)
				ended = ended || full
			}
		}
		if ended && len(entry.copies) == 0 {
			break
		}
		entries = append(entries, entry)
		if ended {
			break
		}
	}
	return entries, stop, nil
}

func (s *Service) boundEnded(ctx context.Context, entries []inheritedEntry, err error) ([]inheritedEntry, error) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && len(entries) > 0 {
		return entries, nil
	}
	return nil, err
}
