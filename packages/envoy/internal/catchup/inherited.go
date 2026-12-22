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
	if s.storeRequest(ctx, queueSubject(sid, cid), sid+"."+cid+"."+request.Request, data) {
		return listenerwire.CatchupInheritedAnswer{}, false
	}
	return refuse(unavailableRefusal())
}

type inheritedEntry struct {
	session string
	last    uint64
	copies  []bus.SubjectMessage
}

func (s *Service) inherited(ctx context.Context, readBound time.Time, queued listenerwire.CatchupQueuedRequest) (native.InheritedReadAnswer, error) {
	sid, cid := queued.SessionID, queued.ContextID
	request := native.InheritedReadRequest(*queued.Inherited)
	live, err := native.SessionLiveSubject(sid, cid)
	if err != nil {
		return native.InheritedReadAnswer{}, err
	}
	scope, err := s.scopeOf(ctx, sid, cid)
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
		entries, err := s.selectInherited(readCtx, in, rows)
		cancel()
		if err != nil {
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
		for _, entry := range entries[:covered] {
			if entry.last == 0 {
				continue
			}
			if err := s.raiseSentThrough(ctx, s.store, sid, cid, entry.session, taken.identity, entry.last); err != nil {
				return native.InheritedReadAnswer{}, fmt.Errorf("raise the sent_through of %s before its frames: %w", entry.session, err)
			}
		}
		total := 0
		for _, entry := range entries[:covered] {
			total += len(entry.copies)
		}
		copies := make([]*bus.SubjectMessage, 0, total)
		for i := range entries[:covered] {
			for j := range entries[i].copies {
				copies = append(copies, &entries[i].copies[j])
			}
		}
		// Native frames require LastSequence < Sequence, even across predecessor mailboxes.
		slices.SortFunc(copies, func(a, b *bus.SubjectMessage) int { return cmp.Compare(a.Sequence, b.Sequence) })
		last := uint64(0)
		for _, msg := range copies {
			headers, err := native.BuildServiceFrame(native.ServiceFrame{
				Kind:         native.FrameKindCatchup,
				Stored:       native.StoredCopy{Subject: msg.Subject, Sequence: msg.Sequence, StoredAt: msg.Time, Headers: msg.Header},
				ReadStreamID: taken.identity, RequestID: request.Request, LastSequence: last,
			})
			if err != nil {
				return native.InheritedReadAnswer{}, err
			}
			if err := s.store.Send(bus.SubjectWrite{Subject: live, Header: headers.Map(), Data: msg.Data}); err != nil {
				return native.InheritedReadAnswer{}, fmt.Errorf("publish the frame of %d on %s: %w", msg.Sequence, live, err)
			}
			last = msg.Sequence
			s.hooks.framePublished(ctx, queued, msg.Sequence)
		}
		return answer, nil
	}
}

func (s *Service) selectInherited(ctx context.Context, in *inheritance, rows []ChainRow) ([]inheritedEntry, error) {
	s.mu.Lock()
	pageBytes := s.pageBytes
	s.mu.Unlock()
	var entries []inheritedEntry
	var bytes int64
	selected := false
	for _, row := range rows {
		entry := inheritedEntry{session: row.Predecessor}
		ended := false
		if row.State != PredecessorLive {
			p, err := s.predecessorOf(ctx, in, row)
			if err != nil {
				return s.boundEnded(ctx, entries, err)
			}
			for from := p.progress.value.Progress + 1; ; {
				msg, held, eligible, err := s.nextCopy(ctx, in, p, from)
				if err != nil {
					if entries, err = s.boundEnded(ctx, entries, err); err != nil {
						return nil, err
					}
					ended = true
					break
				}
				if !held {
					break
				}
				from = msg.Sequence + 1
				if !eligible {
					continue
				}
				headers, err := native.BuildServiceFrame(native.ServiceFrame{
					Kind:         native.FrameKindCatchup,
					Stored:       native.StoredCopy{Subject: msg.Subject, Sequence: msg.Sequence, StoredAt: msg.Time, Headers: msg.Header},
					ReadStreamID: in.identity,
					RequestID:    in.requestID,
					// The page's frames are chained in stream order only after selection; the sequence
					// just below this copy's is the longest Nats-Last-Sequence its frame can carry.
					LastSequence: msg.Sequence - 1,
				})
				if err != nil {
					return nil, fmt.Errorf("build the frame of %d: %w", msg.Sequence, err)
				}
				size := frameBytes(headers, msg.Data)
				if selected && bytes+size > pageBytes {
					ended = true
					break
				}
				entry.copies = append(entry.copies, msg)
				entry.last, selected = msg.Sequence, true
				bytes += size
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
	return entries, nil
}

func (s *Service) boundEnded(ctx context.Context, entries []inheritedEntry, err error) ([]inheritedEntry, error) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && len(entries) > 0 {
		return entries, nil
	}
	return nil, err
}
