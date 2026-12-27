package catchup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	// readerPrefix begins the name of every reader, the short-lived consumer one read of
	// ENVOY_MAILBOXES makes, so an operator listing the stream's consumers tells them apart.
	readerPrefix = "envoy-catchup-read-"
	// readBatch is how many messages one pull of a reader takes: a copy holds up to a source's
	// size, so a batch stays well inside a subscription's pending limit.
	readBatch = 16
	// readerIdleMargin is how long past the read bound D the server keeps a reader no pull reaches:
	// a replica deletes its reader as its read ends, so only a replica that stopped before it could
	// leaves one for the server to remove.
	readerIdleMargin = time.Minute
	// positionsStream and transfersStream are the streams of the positions bucket and of
	// envoy_transfers, whose leaders answer the read of a context's position key and of a
	// session's transfer key.
	positionsStream = "KV_" + native.PositionsBucket
	transfersStream = "KV_" + native.TransfersBucket
	// kvOperationHeader marks a delete or a purge of a key in a bucket's stream, with
	// kvDeleted or kvPurged as its value (nats.go@v1.55.0 kv.go).
	kvOperationHeader = "KV-Operation"
	kvDeleted         = "DEL"
	kvPurged          = "PURGE"
)

// capture is what a read captures together before it reads: the identity of ENVOY_MAILBOXES from
// its stream metadata, its first sequence and its last, L, and the service's clock read just before
// them.
type capture struct {
	identity string
	first    uint64
	tail     uint64
	at       time.Time
	metadata map[string]string
}

// earlier reports whether identity is one that ENVOY_MAILBOXES had before the one captured: a
// recovery record of the stream names it, as its restore's source or its result, whether or not the
// records still connect it to the captured one, as a restore from an older snapshot leaves them.
func (c capture) earlier(identity string) (bool, error) {
	if identity == "" || identity == c.identity {
		return false, nil
	}
	chain, err := listenerwire.DecodeRecoveryChain(native.MailboxStream, c.identity, c.metadata)
	if err != nil {
		return false, fmt.Errorf("read the recovery records of %s: %w", native.MailboxStream, err)
	}
	return slices.ContainsFunc(chain.Links(), func(link listenerwire.RecoveryLink) bool { return link.From == identity || link.To == identity }), nil
}

// captureTail reads the service's clock, then ENVOY_MAILBOXES' state on conn
// (bus.Client.StreamStatus), which the stream's leader answers with its metadata and its state in
// one answer, so the identity and the tail are of one moment of the stream and no stored copy's
// header enters either. The identity is the metadata's consumernames.StreamIdentityMetadataKey; a
// stream that names none is refused, since no frame may go out without one.
func (s *Service) captureTail(ctx context.Context, conn *bus.Client) (capture, error) {
	at := s.now()
	status, err := s.readStreamStatus(ctx, conn, native.MailboxStream)
	if err != nil {
		return capture{}, fmt.Errorf("read the stream information of %s: %w", native.MailboxStream, err)
	}
	if !native.ValidStreamID(status.ID) {
		return capture{}, fmt.Errorf("%s names no stream identity under its metadata key %s: %q", native.MailboxStream, consumernames.StreamIdentityMetadataKey, status.ID)
	}
	return capture{identity: status.ID, first: status.FirstSequence, tail: status.LastSequence, at: at, metadata: status.Metadata}, nil
}

// position is the context's native position (native.NativePositionKey of sid and ctx) as the
// leader of the positions bucket's stream holds it, read on conn, and false when the key holds none
// (keyValue). A value that does not decode as a native position holds no watermark the service can
// trust, so it reads as none too, and is logged.
func (s *Service) position(ctx context.Context, conn *bus.Client, sid, cid string) (native.NativePosition, bool, error) {
	subject, err := native.NativePositionKeySubject(sid, cid)
	if err != nil {
		return native.NativePosition{}, false, err
	}
	msg, held, err := s.keyValue(ctx, conn, positionsStream, subject)
	if err != nil || !held {
		return native.NativePosition{}, false, err
	}
	position, err := native.DecodeNativePosition(msg.Data)
	if err != nil {
		s.logger.Warn("catch-up read a position key that holds no native position, and takes it as no watermark", "subject", subject, "error", err)
		return native.NativePosition{}, false, nil
	}
	return position, true, nil
}

// keyValue is the newest value of a key, whose subject in its bucket's stream is subject, as that
// stream's leader holds it, read on conn (readKey), and false when the key holds none: a delete or
// a purge, or a "no message" the leader's index does not list, which each caller takes as absent
// because its answer then only errs toward telling more.
func (s *Service) keyValue(ctx context.Context, conn *bus.Client, stream, subject string) (bus.SubjectMessage, bool, error) {
	msg, read, err := s.readKey(ctx, conn, stream, subject, ReadMissKey)
	if err != nil || read != keyFound {
		return bus.SubjectMessage{}, false, err
	}
	return msg, true, nil
}

// keyRead is what readKey found of a key or a single subject.
type keyRead int

const (
	// keyFound is a message that is no delete or purge marker.
	keyFound keyRead = iota
	// keyMarker is a delete or purge marker.
	keyMarker
	// keyUnlisted is "no message" on a subject the leader's index then listed no message under.
	// That is no proof of absence either (nats-io/nats-server#9072), so a caller takes it as
	// absent only where that errs toward telling more.
	keyUnlisted
)

// readKey reads the newest message of subject in stream at the stream's leader on conn
// (bus.Client.LastBySubject), for reader. "No message" proves nothing alone: nats-server v2.15.4
// answers it for a record whose block it cannot load and from a leader that lost its quorum. So on
// "no message" it reads the leader's index of subject (bus.Client.StreamStatus), which never reads
// the cache: a subject the index does not list is keyUnlisted, and a listed one was missed and is
// read once more, a message then counted healed and a second "no message" counted persisting and
// answered errReadMissPersisting, which every endpoint answers unavailable with its retry interval.
// No branch reads the server's version, so the second read stays after an upstream fix.
func (s *Service) readKey(ctx context.Context, conn *bus.Client, stream, subject string, reader ReadMissReader) (bus.SubjectMessage, keyRead, error) {
	return s.readKeyListed(ctx, conn, stream, subject, reader, false)
}

func (s *Service) readKeyListed(ctx context.Context, conn *bus.Client, stream, subject string, reader ReadMissReader, listed bool) (bus.SubjectMessage, keyRead, error) {
	return s.readKeyIndex(ctx, conn, stream, subject, reader, listed, nil)
}

func (s *Service) readKeyIndex(ctx context.Context, conn *bus.Client, stream, subject string, reader ReadMissReader, listed bool, index *bus.StreamStatus) (bus.SubjectMessage, keyRead, error) {
	msg, err := conn.LastBySubject(ctx, stream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		if !listed {
			status, statusErr := conn.StreamStatus(ctx, stream, subject)
			if answer := s.hooks.evidenceStatus; statusErr == nil && answer != nil {
				status, statusErr = answer(ctx, subject, status)
			}
			if statusErr != nil {
				return bus.SubjectMessage{}, keyFound, fmt.Errorf("read the index of %s in %s after its read answered no message: %w", subject, stream, statusErr)
			}
			if _, indexed := status.Subjects[subject]; !indexed {
				if index != nil {
					*index = status
				}
				return bus.SubjectMessage{}, keyUnlisted, nil
			}
		}
		msg, err = conn.LastBySubject(ctx, stream, subject)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			s.countReadMiss(reader, ReadMissPersisting)
			return bus.SubjectMessage{}, keyFound, fmt.Errorf("%s in %s: %w", subject, stream, errReadMissPersisting)
		case err == nil:
			s.countReadMiss(reader, ReadMissHealed)
		}
	}
	if err != nil {
		return bus.SubjectMessage{}, keyFound, err
	}
	if markerMessage(msg) {
		return msg, keyMarker, nil
	}
	return msg, keyFound, nil
}

// headerValue is the first value header holds under name, exactly as named, and "" for none.
func headerValue(header map[string][]string, name string) string {
	if values := header[name]; len(values) > 0 {
		return values[0]
	}
	return ""
}

// retentionDue reports whether a read whose service time is at is to report a retention gap under
// the watermark taken at accountedAt: when at + D >= accountedAt + TTL - 2S, or when there is no
// watermark at all. A copy stored after the watermark's tail was stored by a server whose clock
// then read at least accountedAt - S, and expires only once some server's clock, at most the
// service's plus S, passes its stored time plus TTL, so no such copy expires before service time
// accountedAt + TTL - 2S; a read that ends by then, D after it starts, has lost none. The rule
// reads no stored time and not the stream's first sequence.
func (s *Service) retentionDue(at, accountedAt time.Time) bool {
	if accountedAt.IsZero() {
		return true
	}
	return !at.Add(s.settings.ReadBound).Before(accountedAt.Add(s.retentionTTL - 2*s.retentionSkew))
}

// read reads for queued to a captured tail and sends each item in its view as a frame
// (sendFrames): for an own-mailbox read, every item of the context's own mailbox after its
// mailbox_seq; for a merged read, every item of every session mailbox of the session after its
// read_seq that the context's merged view admits (mergedView), through one reader of all of them.
// It captures the identity, the tail and the service's time together (captureTail), then reads the
// context's position key for its watermark (position) and, for a merged read, the view.
// stream_replaced comes before every numeric comparison: an own-mailbox read whose position names
// another identity than the one captured, and a merged read whose request names another, start from
// the stream's first copy, report a stream_replaced gap, and take no retention decision under the
// old identity. Otherwise a retention gap is due by the watermark (retentionDue) before the first
// copy the read returns above accounted_seq, and that copy's frame carries it (sendItem), its
// first_seq the copy's own sequence; only a read that returns no such copy carries the gap in its
// answer, with first_seq L + 1. The decision reads nothing a frame left behind, so after a frame
// lost from a read the library asks again and the next read carries the gap again on its own first
// such copy. A merged read takes no watermark from a position that names another identity. Its
// frames and the recapture of the identity after them are sendUnderIdentity's: an attempt whose
// identity changed starts again from a new capture, and one whose recapture fails fails. ctx
// carries the read bound D: a read that reaches it ends, and its result says so, as it does for a
// merged read whose page ended on its byte budget. Each attempt's reader goes to opened, for the
// caller to delete once it has taken the moment the reads ended: a delete is no read, so none
// waits within D.
func (s *Service) read(ctx context.Context, queued listenerwire.CatchupQueuedRequest, opened *[]*bus.Reader) (listenerwire.CatchupFramesResult, error) {
	live, err := native.SessionLiveSubject(queued.SessionID, queued.ContextID)
	if err != nil {
		return listenerwire.CatchupFramesResult{}, err
	}
	merged := queued.Request.MailboxSeq == nil
	filter := native.SessionMailboxPrefix + queued.SessionID + ".*"
	if !merged {
		if filter, err = native.SessionMailboxSubject(queued.SessionID, queued.ContextID); err != nil {
			return listenerwire.CatchupFramesResult{}, err
		}
	}
	recaptured := false
	for {
		taken, err := s.captureTail(ctx, s.store)
		if err != nil {
			return listenerwire.CatchupFramesResult{}, err
		}
		position, held, err := s.position(ctx, s.store, queued.SessionID, queued.ContextID)
		if err != nil {
			return listenerwire.CatchupFramesResult{}, fmt.Errorf("read the context's position: %w", err)
		}
		f := framing{request: queued, filter: filter, live: live, identity: taken.identity, tail: taken.tail}
		var replaced bool
		if merged {
			f.start = *queued.Request.ReadSeq
			replaced = queued.Request.MailboxStreamID != taken.identity
			if held && position.MailboxStreamID != taken.identity {
				position = native.NativePosition{}
			}
		} else {
			f.start = *queued.Request.MailboxSeq
			replaced = held && position.MailboxStreamID != taken.identity
		}
		if held && position.MailboxStreamID == taken.identity {
			f.handled = position.MailboxSeq
		}
		if replaced {
			f.start, f.replaced = 0, true
		} else if s.retentionDue(taken.at, position.AccountedAt) {
			accounted := position.AccountedSeq
			f.retentionAbove = &accounted
		}
		if f.start > taken.tail {
			if recaptured {
				return listenerwire.CatchupFramesResult{}, fmt.Errorf("captured mailbox tail %d remains below read start %d", taken.tail, f.start)
			}
			recaptured = true
			continue
		}
		if merged {
			if f.view, err = s.mergedView(ctx, queued.SessionID, queued.ContextID, taken.identity); err != nil {
				return listenerwire.CatchupFramesResult{}, err
			}
			s.mu.Lock()
			f.pageBytes = s.pageBytes
			s.mu.Unlock()
		}
		s.hooks.tailCaptured(ctx, queued, taken.tail)
		sent, again, err := s.sendUnderIdentity(ctx, f, opened)
		if again {
			continue
		}
		if err != nil {
			return listenerwire.CatchupFramesResult{}, err
		}
		result := listenerwire.CatchupFramesResult{
			MailboxStreamID: taken.identity,
			TailSeq:         sent.tail,
			TailAt:          taken.at,
			LastFrameSeq:    sent.last,
			BoundEnded:      sent.boundEnded || sent.pageEnded,
		}
		switch {
		case replaced:
			result.Gap = &native.CatchupGap{Kind: native.GapKindStreamReplaced, FirstSeq: cmp.Or(sent.first, taken.tail+1)}
		case (f.retentionAbove != nil && sent.retentionFirst == 0 || len(sent.owed) > 0) && !result.BoundEnded:
			result.Gap = &native.CatchupGap{Kind: native.GapKindRetention, FirstSeq: taken.tail + 1}
			for range sent.owed {
				s.countReadMiss(ReadMissMailbox, ReadMissTold)
			}
		}
		return result, nil
	}
}

// sendUnderIdentity sends f's frames (sendFrames), puts the readers they opened in opened, and then
// reads ENVOY_MAILBOXES' identity again (identityChanged), after frames that reached the tail, their
// bound or a failure alike. again reports a changed identity: the frames went out under one the
// stream no longer names, so the read starts again from a new capture, whatever its frames met.
// Otherwise err is the frames' error, else the recapture's.
func (s *Service) sendUnderIdentity(ctx context.Context, f framing, opened *[]*bus.Reader) (sent framed, again bool, err error) {
	sent, err = s.sendFrames(ctx, f)
	*opened = append(*opened, sent.readers...)
	changed, recaptured := s.identityChanged(ctx, f.identity)
	if changed {
		return sent, true, nil
	}
	if err == nil {
		err = recaptured
	}
	return sent, false, err
}

// identityChanged reports whether ENVOY_MAILBOXES names another identity now than identity, the
// one a read captured and its frames named. A recapture that fails is its error: no read then
// confirms the identity those frames went out under.
func (s *Service) identityChanged(ctx context.Context, identity string) (bool, error) {
	now, err := s.captureTail(ctx, s.store)
	if err != nil {
		return false, fmt.Errorf("read the identity of %s again: %w", native.MailboxStream, err)
	}
	return now.identity != identity, nil
}

// recaptureReserve is the part of the read bound D a read keeps after its frames for its
// identityChanged recapture, and for a start again where that finds the identity changed, so a read
// that reaches its frames' bound still checks its identity within D.
func (s *Service) recaptureReserve() time.Duration {
	return min(s.settings.ReadBound/4, requestWait)
}

// framing is what one read's frames are sent from.
type framing struct {
	// request is the read the frames answer: a queued catch-up request, or the operator's replay
	// as the own-mailbox read from its sequence it is. Each frame names its request id.
	request listenerwire.CatchupQueuedRequest
	// filter is the reader's filter: the context's own mailbox subject for an own-mailbox read,
	// every session mailbox of the session for a merged read; live is the live subject derived
	// from the request, where every frame goes.
	filter, live string
	// replay is the operator identity of a replay, which each of its frames names in
	// listenerwire.CatchupReplayHeader; empty for a catch-up read.
	replay string
	// identity is the identity the read captured, which every frame names.
	identity string
	// start is the read's start cursor, the first frame's chain predecessor; tail is the captured
	// tail L, past which nothing is read.
	start, tail uint64
	// handled is the last copy of its own mailbox the context handled under the read's identity,
	// its position's mailbox_seq, 0 for none: the read serves the own mailbox above it, so an own
	// item at or below it that the frame builder refuses is passed with no count.
	handled uint64
	// replaced says the read follows stream_replaced: it starts at the stream's first copy, and
	// the predecessor check discards the earlier identity's cursor with it (mailboxChain).
	replaced bool
	// retentionAbove is accounted_seq when the read reports a retention gap, nil when it reports
	// none: the gap goes before the first copy the read returns above it, on that copy's frame.
	retentionAbove *uint64
	view           *mergedView
	// pageBytes is a merged read's page byte budget, the bytes of the frames one read sends
	// (Settings.PageBytes, or the default Start takes); 0 for an own-mailbox read, which has none.
	pageBytes int64
}

// framed is what sendFrames sent.
type framed struct {
	scope          *contextScope
	visibilityRead bool
	// first and last are the mailbox sequences of the read's first and last frames; first is 0 and
	// last the start cursor when it sent none.
	first, last uint64
	tail        uint64
	// retentionFirst is the sequence of the frame that carried the read's retention gap, the first
	// copy sent above framing.retentionAbove; 0 for none.
	retentionFirst uint64
	// owed holds each item before which the predecessor check told a retention gap that no frame
	// has carried yet, a marker, an item the view excludes or a term marker: the next copy sent at
	// or above the item carries it, or the read's answer where none follows.
	owed []uint64
	// bytes is what the frames sent take on the wire (frameBytes).
	bytes int64
	// boundEnded says the read ended at its bound D before its tail, and pageEnded that a merged
	// read ended before its tail on its page's byte budget: at an item in its view whose frame
	// would carry its page past the budget, which it did not send, or after a window of records
	// whose frames would fill the page (sendFrames); or that a read after stream_replaced ended
	// before an item that could not carry a retention gap it tells.
	boundEnded, pageEnded bool
	// readers are the readers the read opened, which sendUnderIdentity hands its caller to delete:
	// one, and another for each whose pull no server answered.
	readers []*bus.Reader
}

// sendFrames sends f's items through one reader of f.filter alone, up to the captured tail and
// within D less recaptureReserve. A consumer's pending count can lag the stream, so only the
// reader's own deliveries prove where it stands: the filter's newest item, read at the stream's
// leader after the capture, bounds the read, which ends once the reader has delivered that item,
// or past the tail where that item is above it. So no item of another subject is read, however
// many lie between the start and the tail. A filter whose newest item reads "no message" holds
// nothing to read only where the stream's index of the filter, read under the captured identity,
// lists no subject once the stream holds the tail, or the stream begins past the tail; that proves
// no matching item remains, not why it left. A lost delivery never skips an item: the reader
// restarts after the last item it answered, and a reader a pull ended because no server answered it
// whole (bus.ErrPullUnanswered), as when its consumer's server dies, is replaced by one from just
// after that item, under the same chain and window. Each item the reader delivers, one past the tail
// included, has the predecessor it names checked (chainStep) before anything of it is sent: the
// records it delivers go out in sequence order, a term marker gives no frame, and a retention gap
// told before an item goes on the next copy sent at or above that item (owed). After
// stream_replaced, which covers a gap before every frame of the read, a gap the read tells goes on
// the frame of the first item it sends at or above the missing predecessor, which must be the gap's
// own item or, for an item of a window that sent no frame, a copy above it; the read ends before
// any other.
func (s *Service) sendFrames(ctx context.Context, f framing) (framed, error) {
	out := framed{last: f.start, tail: f.start}
	mailbox := f.filter
	if f.view != nil {
		mailbox = ""
	}
	if f.replay == "" {
		s.visibilityWaits.forgetThrough(f.request.SessionID, f.request.ContextID, f.identity, mailbox, f.start, 0)
	}
	if f.start >= f.tail {
		return out, nil
	}
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-s.recaptureReserve()))
		defer cancel()
	}
	end, err := s.mailboxEnd(ctx, s.store, f.identity, f.filter, f.tail)
	if err != nil {
		return s.endedOr(ctx, out, err)
	}
	out.tail = max(out.tail, end)
	if end <= f.start {
		return out, nil
	}
	next := f.start + 1
	open := func() (*bus.Reader, error) {
		reader, err := s.store.OpenReader(ctx, native.MailboxStream, f.filter, next,
			bus.WithReaderIdle(s.settings.ReadBound+readerIdleMargin), bus.WithReaderName(readerPrefix), bus.WithoutEmptyPullCount())
		if reader != nil {
			out.readers = append(out.readers, reader)
		}
		if err != nil {
			return nil, fmt.Errorf("make a reader of %s from %d: %w", f.filter, next, err)
		}
		return reader, nil
	}
	reader, err := open()
	if err != nil {
		return s.endedOr(ctx, out, err)
	}
	chain := newMailboxChain(f.identity, f.start, f.replaced)
	var window, pending, told []chainRecord
	var windowBytes int64
	send := func(through uint64) error {
		defer func() { window, windowBytes = window[:0], 0 }()
		decided := false
		for i, record := range window {
			seq := record.msg.Sequence
			if seq > through {
				return nil
			}
			switch {
			case !record.expired:
			case f.replay != "":
			case !f.replaced:
				out.owed = append(out.owed, seq)
			case out.first == 0:
				pending = append(pending, record)
			case !decided && record.missing.seq > out.first:
				told = append(told, record)
			}
			carry := false
			for _, t := range told {
				if seq > t.missing.seq {
					if seq < t.msg.Sequence {
						out.pageEnded = true
						return nil
					}
					carry = true
				}
			}
			first := out.first
			if err := s.sendItem(ctx, f, &out, record.msg, carry); err != nil || out.pageEnded {
				return err
			}
			if carry && out.last == seq {
				told = slices.DeleteFunc(told, func(t chainRecord) bool {
					if t.msg.Sequence > seq {
						return false
					}
					s.countReadMiss(ReadMissMailbox, ReadMissTold)
					return true
				})
			}
			if f.replaced && first == 0 && out.first != 0 {
				for _, kept := range append(pending, window[i+1:]...) {
					if kept.expired && kept.missing.seq > out.first {
						told = append(told, kept)
					}
				}
				pending, decided = nil, true
			}
		}
		return nil
	}
	for {
		if ctx.Err() != nil {
			return s.endedOr(ctx, out, ctx.Err())
		}
		batch, _, err := reader.Next(ctx, readBatch)
		if errors.Is(err, bus.ErrPullUnanswered) {
			if reader, err = open(); err != nil {
				return s.endedOr(ctx, out, err)
			}
			continue
		}
		if err != nil {
			return s.endedOr(ctx, out, fmt.Errorf("pull the reader of %s: %w", f.filter, err))
		}
		if len(batch) > 0 {
			next = batch[len(batch)-1].Sequence + 1
		}
		for _, msg := range batch {
			if ctx.Err() != nil {
				return s.endedOr(ctx, out, ctx.Err())
			}
			checked := chain.lastOn(msg.Subject)
			step, err := s.chainStep(ctx, s.store, chain, msg)
			if err != nil {
				if sendErr := send(checked); sendErr != nil || out.pageEnded {
					return s.endedOr(ctx, out, sendErr)
				}
				return s.endedOr(ctx, out, err)
			}
			done := msg.Sequence >= end
			for _, record := range step.deliveries(msg) {
				if record.msg.Sequence > f.tail {
					done = true
					break
				}
				out.tail = max(out.tail, record.msg.Sequence)
				i, _ := slices.BinarySearchFunc(window, record.msg.Sequence, func(r chainRecord, seq uint64) int { return cmp.Compare(r.msg.Sequence, seq) })
				window = slices.Insert(window, i, record)
				if f.view != nil {
					windowBytes += pageSize(f, record.msg)
				}
			}
			full := f.view != nil && windowBytes > f.pageBytes
			if f.view != nil && !done && !full {
				continue
			}
			if err := send(f.tail); err != nil {
				return s.endedOr(ctx, out, err)
			}
			switch {
			case done || out.pageEnded:
				out.pageEnded = out.pageEnded || len(told) > 0
				return out, nil
			case full && out.first != 0:
				out.pageEnded = true
				return out, nil
			}
		}
		if len(batch) == 0 {
			pause := time.NewTimer(retryPause)
			select {
			case <-pause.C:
			case <-ctx.Done():
				pause.Stop()
			}
		}
	}
}

// mailboxEnd is where a read of filter's items in ENVOY_MAILBOXES through the captured tail ends: the
// sequence of the newest item, read at the stream's leader on conn after the capture, or the tail
// where that item is above it, and 0 where the filter holds nothing to read, as sendFrames proves
// it. A newest item that reads "no message" while the index lists one is read once more: an item at
// or below tail that the second read finds counts as a healed miss of reader mailbox, and one still
// missed is bus.ErrUnreadableSubject, counted as a persisting miss of reader mailbox.
func (s *Service) mailboxEnd(ctx context.Context, conn *bus.Client, identity, filter string, tail uint64) (uint64, error) {
	failed := func(err error) (uint64, error) {
		return 0, fmt.Errorf("read the newest item of %s in %s: %w", filter, native.MailboxStream, err)
	}
	for attempt := range 2 {
		newest, err := conn.LastBySubject(ctx, native.MailboxStream, filter)
		if err == nil {
			if attempt > 0 && newest.Sequence <= tail {
				s.countReadMiss(ReadMissMailbox, ReadMissHealed)
			}
			return min(newest.Sequence, tail), nil
		}
		if !errors.Is(err, bus.ErrNoMessage) {
			return failed(err)
		}
		status, statusErr := conn.StreamStatus(ctx, native.MailboxStream, filter)
		if answer := s.hooks.evidenceStatus; statusErr == nil && answer != nil {
			status, statusErr = answer(ctx, filter, status)
		}
		switch {
		case statusErr != nil || status.ID != identity || status.FirstSequence <= tail && (status.LastSequence < tail || status.Subjects == nil):
			return failed(errors.Join(err, statusErr))
		case status.FirstSequence > tail || len(status.Subjects) == 0:
			return 0, nil
		}
	}
	return failed(s.persistingMiss(ReadMissMailbox, &bus.UnreadableSubjectError{Stream: native.MailboxStream, Subject: filter}))
}

// endedOr is out with boundEnded when ctx has reached its deadline, the frames' bound; any other end
// of the read is err.
func (s *Service) endedOr(ctx context.Context, out framed, err error) (framed, error) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		out.boundEnded = true
		return out, nil
	}
	return out, err
}

// closeReaders closes each of readers, which deletes every consumer it asked for, together and under
// a bound of their own that nothing asks again within, so a read that ended at its bound still
// deletes them, and a delete that no server answers takes no time of another's. A delete that fails
// is logged; the server removes the reader once no pull has reached it for the read bound D and
// readerIdleMargin (bus.WithReaderIdle).
func (s *Service) closeReaders(ctx context.Context, readers []*bus.Reader) {
	deleteCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestWait)
	defer cancel()
	var closes sync.WaitGroup
	for _, reader := range readers {
		closes.Go(func() {
			if err := reader.Close(deleteCtx); err != nil {
				s.logger.Warn("catch-up could not delete a reader", "stream", native.MailboxStream, "error", err)
			}
		})
	}
	closes.Wait()
}

func (s *Service) sendItem(ctx context.Context, f framing, out *framed, msg bus.SubjectMessage, carry bool) error {
	seq := msg.Sequence
	built := native.ServiceFrame{
		Kind: native.FrameKindCatchup,
		Stored: native.StoredCopy{
			Subject:  msg.Subject,
			Sequence: seq,
			StoredAt: msg.Time,
			Headers:  msg.Header,
		},
		ReadStreamID: f.identity,
		RequestID:    f.request.Request.RequestID,
		LastSequence: out.last,
	}
	headers, err := native.BuildServiceFrame(built)
	if err != nil {
		unread := seq > f.handled
		if f.view != nil && msg.Subject != f.view.mailbox {
			var floorErr error
			if unread, floorErr = s.unreadSibling(ctx, f.view, msg); floorErr != nil {
				return floorErr
			}
		}
		if !unread {
			out.pageEnded = carry
			return nil
		}
		return s.refusedItem(msg, err)
	}
	frame, err := native.DecodeFrame(headers.Map(), msg.Data)
	if err != nil {
		return fmt.Errorf("read back the frame of %d: %w", seq, err)
	}
	if frame.Item.Type == native.ItemTypeMarker && frame.Item.Marker == native.MarkerTerm {
		out.pageEnded = carry
		return nil
	}
	watermarkGap := f.retentionAbove != nil && out.retentionFirst == 0 && seq > *f.retentionAbove
	gapDue := watermarkGap || carry || slices.ContainsFunc(out.owed, func(item uint64) bool { return item <= seq })
	if frame.Item.Type == native.ItemTypeCopy && !out.visibilityRead {
		if _, err := s.copyView(ctx, s.store); err != nil {
			return err
		}
		out.visibilityRead = true
	}
	if f.view == nil && frame.Item.Type == native.ItemTypeCopy && out.scope == nil {
		_, value, err := s.scopeOf(ctx, f.request.SessionID, f.request.ContextID)
		if err != nil {
			return err
		}
		out.scope = &value
	}
	var size int64
	var gap, stopped bool
	data := frameBody(msg)
	verdict, err := s.sendCopy(ctx, bus.SubjectWrite{Subject: f.live, Header: headers.Map(), Data: data}, func(view passView) (bus.SubjectWrite, copyVerdict, error) {
		stopped = false
		withheld := false
		if f.view != nil {
			admitted, err := s.admitsAt(ctx, f.view, frame, msg.Data, &view)
			if err != nil {
				return bus.SubjectWrite{}, copyWait, err
			}
			if !admitted {
				stopped = carry
				return bus.SubjectWrite{}, copyWithhold, nil
			}
		} else if frame.Item.Type == native.ItemTypeCopy {
			verdict, err := s.ownCopyVerdict(ctx, s.store, view, *out.scope, frame, msg.Data)
			if err != nil {
				return bus.SubjectWrite{}, copyWait, err
			}
			if verdict == copyWithhold {
				if f.replay != "" {
					return bus.SubjectWrite{}, copyWithhold, nil
				}
				withheld = true
			}
		}
		current := built
		current.Withheld = withheld
		gap = gapDue && frame.Item.Type == native.ItemTypeCopy && !withheld
		if carry && !gap {
			stopped = true
			return bus.SubjectWrite{}, copyWithhold, nil
		}
		current.RetentionGap = gap
		prepared, err := native.BuildServiceFrame(current)
		if err != nil {
			return bus.SubjectWrite{}, copyWait, err
		}
		write := bus.SubjectWrite{Subject: f.live, Header: prepared.Map(), Data: data}
		if withheld {
			write.Data = nil
		}
		if f.replay != "" {
			write.Header[listenerwire.CatchupReplayHeader] = []string{f.replay}
		}
		size = 0
		if f.view != nil {
			size = frameBytes(prepared, write.Data)
			if out.first != 0 && out.bytes+size > f.pageBytes {
				out.pageEnded = true
				return bus.SubjectWrite{}, copyWithhold, nil
			}
		}
		return write, copySend, nil
	})
	if err != nil {
		read := "own"
		if f.view != nil {
			read = "merged"
		}
		if wait := (*copyWaitError)(nil); errors.As(err, &wait) {
			wait.key = copyKey{mailbox: frame.Subject, identity: f.identity, seq: seq}
		}
		s.logCopyWait(f.request.SessionID, f.request.ContextID, read, err)
		return err
	}
	if stopped {
		out.pageEnded = true
		return nil
	}
	if verdict == copyWithhold && !out.pageEnded && f.replay == "" {
		s.visibilityWaits.forgetThrough(f.request.SessionID, f.request.ContextID, f.identity, frame.Subject, 0, seq)
	}
	if verdict != copySend {
		return nil
	}
	if out.first == 0 {
		out.first = seq
	}
	if gap {
		if watermarkGap {
			out.retentionFirst = seq
		}
		out.owed = slices.DeleteFunc(out.owed, func(item uint64) bool {
			if item > seq {
				return false
			}
			s.countReadMiss(ReadMissMailbox, ReadMissTold)
			return true
		})
	}
	out.last = seq
	if f.replay == "" {
		s.visibilityWaits.forgetThrough(f.request.SessionID, f.request.ContextID, f.identity, frame.Subject, 0, seq)
	}
	out.bytes += size
	s.hooks.framePublished(ctx, f.request, seq)
	return nil
}

func (s *Service) unreadSibling(ctx context.Context, v *mergedView, msg bus.SubjectMessage) (bool, error) {
	if markers := msg.Header[native.HeaderMarker]; len(markers) > 0 && !slices.Contains(markers, native.MarkerGap) {
		return false, nil
	}
	owner, ok := strings.CutPrefix(msg.Subject, native.SessionMailboxPrefix+v.sid+".")
	if !ok {
		return false, fmt.Errorf("a merged read of session %s read %s, which is no mailbox of the session", v.sid, msg.Subject)
	}
	if _, err := native.NativePositionKey(v.sid, owner); err != nil {
		return true, nil
	}
	floor, err := s.floor(ctx, v, owner)
	return err == nil && msg.Sequence > floor, err
}

// refusedItem ends a read before msg, an item that the contracts' frame builder refuses, which no
// frame can carry: the frames before it go out, the read answers unavailable with its retry
// interval, and no frame or answer passes the item, which a later build that frames its kind
// delivers. The item counts mailbox persisting with no second read, so the alert on the first
// persisting miss fires, and the log names its sequence, its stream and the headers that make the
// builder refuse it, so the runbook tells a kind this build does not frame from a damaged record.
func (s *Service) refusedItem(msg bus.SubjectMessage, refusal error) error {
	s.copiesRefused.Inc()
	s.countReadMiss(ReadMissMailbox, ReadMissPersisting)
	s.logger.Error("catch-up ends a read before a stored item its frame builder refuses", "stream", native.MailboxStream, "subject", msg.Subject, "seq", msg.Sequence, "headers", msg.Header, "error", refusal)
	return fmt.Errorf("the frame builder refuses the item %d of %s in %s: %w", msg.Sequence, msg.Subject, native.MailboxStream, refusal)
}

// The framing of a NATS header block, which frameBytes counts: a preamble, a line of a name, a
// separator and a value for each header, each line ended, and an empty line.
const (
	headerBlockPreamble  = "NATS/1.0\r\n"
	headerBlockSeparator = ": "
	headerBlockLineEnd   = "\r\n"
)

// frameBytes is what a frame of headers and data takes on the wire: its header block, as NATS
// encodes one (native.EncodeHeaderBlock writes the same block), and its body. It is counted, not
// encoded.
func frameBytes(headers native.Headers, data []byte) int64 {
	size := len(headerBlockPreamble) + len(headerBlockLineEnd) + len(data)
	for _, field := range headers {
		size += len(field.Name) + len(headerBlockSeparator) + len(field.Value) + len(headerBlockLineEnd)
	}
	return int64(size)
}

func pageSize(f framing, msg bus.SubjectMessage) int64 {
	headers, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:         native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: msg.Subject, Sequence: msg.Sequence, StoredAt: msg.Time, Headers: msg.Header},
		ReadStreamID: f.identity,
		RequestID:    f.request.Request.RequestID,
		LastSequence: msg.Sequence - 1,
	})
	if err != nil {
		return 0
	}
	return frameBytes(headers, frameBody(msg))
}

func frameBody(msg bus.SubjectMessage) []byte {
	if headerValue(msg.Header, native.HeaderMarker) == native.MarkerGap {
		return nil
	}
	return msg.Data
}

// storedFrame is msg, an item ENVOY_MAILBOXES holds as a leader-routed read answered it, as a
// catch-up frame of request requestID under identity carries it: built by the contracts' frame
// builder (native.BuildServiceFrame) and read back with their frame decoder (native.DecodeFrame),
// so its item, a copy with its digest, origin, source and stamp, a marker or a gap, is the one a
// frame of it names. An item the builder refuses, which no frame carries, is its error.
func storedFrame(msg bus.SubjectMessage, identity, requestID string) (native.Frame, error) {
	headers, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:         native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: msg.Subject, Sequence: msg.Sequence, StoredAt: msg.Time, Headers: msg.Header},
		ReadStreamID: identity,
		RequestID:    requestID,
	})
	if err != nil {
		return native.Frame{}, err
	}
	return native.DecodeFrame(headers.Map(), msg.Data)
}
