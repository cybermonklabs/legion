package catchup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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
// its stream metadata, its last sequence L, and the service's clock read just before them.
type capture struct {
	identity string
	tail     uint64
	at       time.Time
	metadata map[string]string
}

// captureTail reads the service's clock, then ENVOY_MAILBOXES' state on conn
// (bus.Client.StreamStatus), which the stream's leader answers with its metadata and its state in
// one answer, so the identity and the tail are of one moment of the stream and no stored copy's
// header enters either. The identity is the metadata's consumernames.StreamIdentityMetadataKey; a
// stream that names none is refused, since no frame may go out without one.
func (s *Service) captureTail(ctx context.Context, conn *bus.Client) (capture, error) {
	at := s.now()
	status, err := conn.StreamStatus(ctx, native.MailboxStream, "")
	if err != nil {
		return capture{}, fmt.Errorf("read the stream information of %s: %w", native.MailboxStream, err)
	}
	if !native.ValidStreamID(status.ID) {
		return capture{}, fmt.Errorf("%s names no stream identity under its metadata key %s: %q", native.MailboxStream, consumernames.StreamIdentityMetadataKey, status.ID)
	}
	return capture{identity: status.ID, tail: status.LastSequence, at: at, metadata: status.Metadata}, nil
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
	msg, err := conn.LastBySubject(ctx, stream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		status, statusErr := conn.StreamStatus(ctx, stream, subject)
		if answer := s.hooks.evidenceStatus; statusErr == nil && answer != nil {
			status, statusErr = answer(ctx, subject, status)
		}
		if statusErr != nil {
			return bus.SubjectMessage{}, keyFound, fmt.Errorf("read the index of %s in %s after its read answered no message: %w", subject, stream, statusErr)
		}
		if _, listed := status.Subjects[subject]; !listed {
			return bus.SubjectMessage{}, keyUnlisted, nil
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
			if f.view, err = s.mergedView(ctx, queued.SessionID, queued.ContextID, taken.identity); err != nil {
				return listenerwire.CatchupFramesResult{}, err
			}
			s.mu.Lock()
			f.pageBytes = s.pageBytes
			s.mu.Unlock()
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
		s.hooks.tailCaptured(ctx, queued, taken.tail)
		if replaced {
			f.start, f.replaced = 0, true
		} else if s.retentionDue(taken.at, position.AccountedAt) {
			accounted := position.AccountedSeq
			f.retentionAbove = &accounted
		}
		sent, again, err := s.sendUnderIdentity(ctx, f, opened)
		if again {
			continue
		}
		if err != nil {
			return listenerwire.CatchupFramesResult{}, err
		}
		result := listenerwire.CatchupFramesResult{
			MailboxStreamID: taken.identity,
			TailSeq:         taken.tail,
			TailAt:          taken.at,
			LastFrameSeq:    sent.last,
			BoundEnded:      sent.boundEnded || sent.pageEnded,
		}
		switch {
		case replaced:
			result.Gap = &native.CatchupGap{Kind: native.GapKindStreamReplaced, FirstSeq: cmp.Or(sent.first, taken.tail+1)}
		case (f.retentionAbove != nil && sent.retentionFirst == 0 || sent.gapOwed) && !result.BoundEnded:
			// The read reached its tail and returned no copy above accounted_seq, or none after a
			// record whose missing predecessor it told as gone, whose frame would carry the gap, so
			// its answer does. A read that ended at its bound, or on its page's byte budget, first
			// reports nothing here: the read the library asks for next carries the gap on its own
			// first such copy, or in its answer.
			result.Gap = &native.CatchupGap{Kind: native.GapKindRetention, FirstSeq: taken.tail + 1}
		}
		return result, nil
	}
}

// sendUnderIdentity sends f's frames (sendFrames), puts the reader they opened in opened, and then
// reads ENVOY_MAILBOXES' identity again (identityChanged), after frames that reached the tail, their
// bound or a failure alike. again reports a changed identity: the frames went out under one the
// stream no longer names, so the read starts again from a new capture, whatever its frames met.
// Otherwise err is the frames' error, else the recapture's.
func (s *Service) sendUnderIdentity(ctx context.Context, f framing, opened *[]*bus.Reader) (sent framed, again bool, err error) {
	sent, err = s.sendFrames(ctx, f)
	if sent.reader != nil {
		*opened = append(*opened, sent.reader)
	}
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
	// view is a merged read's view, which decides which items the read sends; nil for an
	// own-mailbox read, which sends every item.
	view *mergedView
	// pageBytes is a merged read's page byte budget, the bytes of the frames one read sends
	// (Settings.PageBytes, or the default Start takes); 0 for an own-mailbox read, which has none.
	pageBytes int64
}

// framed is what sendFrames sent.
type framed struct {
	// first and last are the mailbox sequences of the read's first and last frames; first is 0 and
	// last the start cursor when it sent none.
	first, last uint64
	// retentionFirst is the sequence of the frame that carried the read's retention gap, the first
	// copy sent above framing.retentionAbove; 0 for none.
	retentionFirst uint64
	// gapOwed says the predecessor check told a retention gap before a record whose frame has not
	// carried it, a marker, an item the view excludes or a term marker: the next copy sent carries
	// it, or the read's answer where none follows.
	gapOwed bool
	// bytes is what the frames sent take on the wire (frameBytes).
	bytes int64
	// boundEnded says the read ended at its bound D before its tail, and pageEnded that a merged
	// read ended before its tail at an item in its view whose frame would carry its page past the
	// byte budget, which it did not send.
	boundEnded, pageEnded bool
	// reader is the reader the read opened, nil for none, which sendUnderIdentity hands its
	// caller to delete.
	reader *bus.Reader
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
// restarts after the last item it answered. Each item the reader delivers, one past the tail
// included, has the predecessor it names checked (chainStep) before anything of it is sent: the
// items a re-read heals go first, a term marker gives no frame, and a retention gap told before
// an item goes on the next copy sent (gapOwed).
func (s *Service) sendFrames(ctx context.Context, f framing) (framed, error) {
	out := framed{last: f.start}
	if f.start >= f.tail {
		return out, nil
	}
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-s.recaptureReserve()))
		defer cancel()
	}
	newest, err := s.store.LastBySubject(ctx, native.MailboxStream, f.filter)
	if errors.Is(err, bus.ErrNoMessage) {
		status, statusErr := s.store.StreamStatus(ctx, native.MailboxStream, f.filter)
		if answer := s.hooks.evidenceStatus; statusErr == nil && answer != nil {
			status, statusErr = answer(ctx, f.filter, status)
		}
		if statusErr == nil && status.ID == f.identity && (status.FirstSequence > f.tail || status.LastSequence >= f.tail && status.Subjects != nil && len(status.Subjects) == 0) {
			return out, nil
		}
		err = errors.Join(err, statusErr)
	}
	if err != nil {
		return s.endedOr(ctx, out, fmt.Errorf("read the newest item of %s in %s: %w", f.filter, native.MailboxStream, err))
	}
	end := min(newest.Sequence, f.tail)
	if end <= f.start {
		return out, nil
	}
	reader, err := s.store.OpenReader(ctx, native.MailboxStream, f.filter, f.start+1,
		bus.WithReaderIdle(s.settings.ReadBound+readerIdleMargin), bus.WithReaderName(readerPrefix))
	if err != nil {
		return s.endedOr(ctx, out, fmt.Errorf("make a reader of %s from %d: %w", f.filter, f.start+1, err))
	}
	out.reader = reader
	chain := newMailboxChain(f.identity, f.start, f.replaced)
	for {
		if ctx.Err() != nil {
			return s.endedOr(ctx, out, ctx.Err())
		}
		batch, _, err := reader.Next(ctx, readBatch)
		if err != nil {
			return s.endedOr(ctx, out, fmt.Errorf("pull the reader of %s: %w", f.filter, err))
		}
		for _, msg := range batch {
			if ctx.Err() != nil {
				return s.endedOr(ctx, out, ctx.Err())
			}
			step, err := s.chainStep(ctx, s.store, chain, msg)
			if err != nil {
				return s.endedOr(ctx, out, err)
			}
			for _, record := range step.deliveries(msg) {
				if record.msg.Sequence > f.tail {
					return out, nil
				}
				out.gapOwed = out.gapOwed || record.gap
				if !record.frame {
					continue
				}
				if err := s.sendItem(ctx, f, &out, record.msg); err != nil {
					return s.endedOr(ctx, out, err)
				}
				if out.pageEnded {
					return out, nil
				}
			}
			if msg.Sequence >= end {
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

// endedOr is out with boundEnded when ctx has reached its deadline, the frames' bound; any other end
// of the read is err.
func (s *Service) endedOr(ctx context.Context, out framed, err error) (framed, error) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		out.boundEnded = true
		return out, nil
	}
	return out, err
}

// closeReaders closes each of readers, which deletes its consumer, each under a bound of its own,
// so a read that ended at its bound still deletes them, and one delete that the server does not
// answer leaves the others theirs. A delete that fails is logged; the server removes the reader once
// no pull has reached it for the read bound D and readerIdleMargin (bus.WithReaderIdle).
func (s *Service) closeReaders(ctx context.Context, readers []*bus.Reader) {
	for _, reader := range readers {
		deleteCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestWait)
		err := reader.Close(deleteCtx)
		cancel()
		if err != nil {
			s.logger.Warn("catch-up could not delete a reader", "stream", native.MailboxStream, "error", err)
		}
	}
}

// sendItem publishes msg, an item the reader read, as a catch-up frame on f.live when it is in the
// read's view, built by the contracts' frame builder (native.BuildServiceFrame): the copy's mailbox
// subject, sequence and stored time, Envoy-Frame catchup with the request id, the identity the read
// captured, never the stored copy's own header, and as Nats-Last-Sequence the previous frame of the
// request, out.last, which is the start cursor for its first, whatever mailbox either is in. A
// replay's frame carries listenerwire.CatchupReplayHeader beside those, naming the operator. An
// own-mailbox read sends every item. A merged read reads the frame back with the contracts' frame
// decoder (native.DecodeFrame), whose copy names its origin, source and Envoy-Session-Contexts
// stamp, and sends it only when its view admits it (admits); once a frame is sent, it sends none
// whose frame would carry the page's frames past its byte budget, and ends its page there, with
// out.pageEnded. The first copy a read that reports a retention gap returns above accounted_seq
// (framing.retentionAbove), and the first copy sent once the predecessor check has told a gap
// (out.gapOwed), carries the gap on its frame (native.ServiceFrame.RetentionGap), so the library
// reports the gap before it hands that copy to its host; a marker or a gap item carries none, and
// the gap waits for the next copy the read returns, as it does past an item the view excludes. A
// stored item the builder refuses cannot be sent: an item of the context's own mailbox above the
// context's position ends the read before it (refusedItem), and one at or below it, which the
// context handled, is passed; another mailbox's is in no view, and its own context's reads end at
// it. Each frame is handed to the storage client's connection (bus.Client.Send) with no flush of
// its own: the run flushes once before its answer.
func (s *Service) sendItem(ctx context.Context, f framing, out *framed, msg bus.SubjectMessage) error {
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
		if f.view != nil && msg.Subject != f.view.mailbox || seq <= f.handled {
			return nil
		}
		return s.refusedItem(msg, err)
	}
	watermarkGap := f.retentionAbove != nil && out.retentionFirst == 0 && seq > *f.retentionAbove
	gapDue := watermarkGap || out.gapOwed
	var frame native.Frame
	if f.view != nil || gapDue {
		if frame, err = native.DecodeFrame(headers.Map(), msg.Data); err != nil {
			return fmt.Errorf("read back the frame of %d: %w", seq, err)
		}
	}
	if f.view != nil {
		admitted, err := s.admits(ctx, f.view, frame)
		if err != nil || !admitted {
			return err
		}
	}
	gap := gapDue && frame.Item.Type == native.ItemTypeCopy
	if gap {
		built.RetentionGap = true
		if headers, err = native.BuildServiceFrame(built); err != nil {
			return fmt.Errorf("build the frame of %d with the read's retention gap: %w", seq, err)
		}
	}
	fields := headers.Map()
	if f.replay != "" {
		fields[listenerwire.CatchupReplayHeader] = []string{f.replay}
	}
	size := int64(0)
	if f.view != nil {
		size = frameBytes(headers, msg.Data)
		if out.first != 0 && out.bytes+size > f.pageBytes {
			out.pageEnded = true
			return nil
		}
	}
	if err := s.store.Send(bus.SubjectWrite{Subject: f.live, Header: fields, Data: msg.Data}); err != nil {
		return fmt.Errorf("publish the frame of %d on %s: %w", seq, f.live, err)
	}
	if out.first == 0 {
		out.first = seq
	}
	if gap {
		if watermarkGap {
			out.retentionFirst = seq
		}
		out.gapOwed = false
	}
	out.last = seq
	out.bytes += size
	s.hooks.framePublished(ctx, f.request, seq)
	return nil
}

// refusedItem ends a read before msg, an item in the range the read serves of the context's own
// mailbox, or of a predecessor's in an inherited read, that the contracts' frame builder refuses,
// which no frame can carry: the frames before it go out, the read answers unavailable with its
// retry interval, and no frame or answer passes the item, which a later build that frames its kind
// delivers. The item counts mailbox persisting, so the alert on the first persisting miss fires,
// and the log names its sequence, its stream and the headers that make the builder refuse it, so
// the runbook tells a kind this build does not frame from a damaged record.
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
