package catchup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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
// check told before them, and the copies not for the successor in whose place a retention gap item
// goes, which tells such a gap.
type inheritedEntry struct {
	session string
	last    uint64
	copies  []bus.SubjectMessage
	gaps    map[uint64]bool
	items   map[uint64]bool
}

func (s *Service) inherited(ctx context.Context, readBound time.Time, queued listenerwire.CatchupQueuedRequest) (native.InheritedReadAnswer, error) {
	sid, cid := queued.SessionID, queued.ContextID
	request := native.InheritedReadRequest(*queued.Inherited)
	live, err := native.SessionLiveSubject(sid, cid)
	if err != nil {
		return native.InheritedReadAnswer{}, err
	}
	_, scope, err := s.scopeOf(ctx, sid, cid)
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
		entries, refused, err := s.selectInherited(readCtx, in, rows)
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
		for i := range entries[:covered] {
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
			verdict, err := s.sendCopy(ctx, bus.SubjectWrite{Subject: live, Data: msg.Data}, func(view passView) (bus.SubjectWrite, copyVerdict, error) {
				eligible, err := s.inheritedCopyAt(ctx, in, p, *msg, frame, &view)
				if err != nil {
					return bus.SubjectWrite{}, copyWait, err
				}
				item := (items[msg.Sequence] || gaps[msg.Sequence]) && !eligible
				if !eligible && !item {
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
			if verdict != copySend {
				continue
			}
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
				if err := s.raiseSentThrough(ctx, s.store, sid, cid, sent.Session, taken.identity, sent.LastSeq); err != nil {
					return native.InheritedReadAnswer{}, err
				}
			}
		}
		if sendErr != nil {
			return native.InheritedReadAnswer{}, sendErr
		}
		if refused != nil {
			return native.InheritedReadAnswer{}, refused
		}
		return answer, nil
	}
}

// selectInherited selects the copies of rows' predecessors an inherited read sends, within the
// page's byte budget and the read's bound. A retention gap the predecessor check tells goes on the
// frame of the copy it comes before where that copy is for the successor, and as a retention gap
// item with no body in the place of a copy that is not, which the read's answer passes; before a
// marker it waits for the next copy of the marker's mailbox, which a term marker's term writes
// next. An item the frame builder refuses ends the selection before it: the copies selected before
// it are sent, and refused, which refusedItem gave, is the read's answer.
func (s *Service) selectInherited(ctx context.Context, in *inheritance, rows []ChainRow) (entries []inheritedEntry, refused error, err error) {
	s.mu.Lock()
	pageBytes := s.pageBytes
	s.mu.Unlock()
	var bytes int64
	selected := false
	for _, row := range rows {
		entry := inheritedEntry{session: row.Predecessor}
		ended := false
		if row.State != PredecessorLive {
			p, err := s.predecessorOf(ctx, in, row)
			if err != nil {
				entries, err = s.boundEnded(ctx, entries, err)
				return entries, nil, err
			}
			s.visibilityWaits.forgetInherited(in.sid, in.cid, in.identity, row.Predecessor, p.progress.value.Progress)
			owed := map[string]bool{}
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
						s.logCopyWait(in.sid, in.cid, "inherited", record.wait)
						entries = append(entries, entry)
						return entries, record.wait, nil
					}
					if record.refused != nil {
						refused, ended = s.refusedItem(record.msg, record.refused), true
						break
					}
					msg := record.msg
					due := record.gap || owed[msg.Subject]
					item := due && !record.eligible && copyRecord(in, msg)
					if due && !record.eligible && !item {
						owed[msg.Subject] = true
						continue
					}
					if !record.eligible && !item {
						continue
					}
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
					if selected && bytes+size > pageBytes {
						ended = true
						break
					}
					entry.copies = append(entry.copies, msg)
					switch {
					case item:
						if entry.items == nil {
							entry.items = map[uint64]bool{}
						}
						entry.items[msg.Sequence] = true
					case due:
						if entry.gaps == nil {
							entry.gaps = map[uint64]bool{}
						}
						entry.gaps[msg.Sequence] = true
					}
					delete(owed, msg.Subject)
					entry.last, selected = msg.Sequence, true
					bytes += size
				}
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
	return entries, refused, nil
}

func (s *Service) boundEnded(ctx context.Context, entries []inheritedEntry, err error) ([]inheritedEntry, error) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && len(entries) > 0 {
		return entries, nil
	}
	return nil, err
}
