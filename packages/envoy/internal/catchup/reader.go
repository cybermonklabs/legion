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

// captureTail reads the service's clock, then ENVOY_MAILBOXES' state (bus.Client.StreamStatus),
// which the stream's leader answers with its metadata and its state in one answer, so the identity
// and the tail are of one moment of the stream and no stored copy's header enters either. The
// identity is the metadata's consumernames.StreamIdentityMetadataKey; a stream that names none is
// refused, since no frame may go out without one.
func (s *Service) captureTail(ctx context.Context) (capture, error) {
	at := s.now()
	status, err := s.store.StreamStatus(ctx, native.MailboxStream, "")
	if err != nil {
		return capture{}, fmt.Errorf("read the stream information of %s: %w", native.MailboxStream, err)
	}
	if !native.ValidStreamID(status.ID) {
		return capture{}, fmt.Errorf("%s names no stream identity under its metadata key %s: %q", native.MailboxStream, consumernames.StreamIdentityMetadataKey, status.ID)
	}
	return capture{identity: status.ID, tail: status.LastSequence, at: at, metadata: status.Metadata}, nil
}

// position is the context's native position (native.NativePositionKey of sid and ctx) as the
// leader of the positions bucket's stream holds it, and false when the key holds none (keyValue).
// A value that does not decode as a native position holds no watermark the service can trust, so
// it reads as none too, and is logged.
func (s *Service) position(ctx context.Context, sid, cid string) (native.NativePosition, bool, error) {
	subject, err := native.NativePositionKeySubject(sid, cid)
	if err != nil {
		return native.NativePosition{}, false, err
	}
	msg, held, err := s.keyValue(ctx, positionsStream, subject)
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
// stream's leader holds it (bus.Client.LastBySubject), and false when the key holds none: no
// write, a delete or a purge.
func (s *Service) keyValue(ctx context.Context, stream, subject string) (bus.SubjectMessage, bool, error) {
	msg, err := s.store.LastBySubject(ctx, stream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return bus.SubjectMessage{}, false, nil
	}
	if err != nil {
		return bus.SubjectMessage{}, false, err
	}
	if op := headerValue(msg.Header, kvOperationHeader); op == kvDeleted || op == kvPurged {
		return bus.SubjectMessage{}, false, nil
	}
	return msg, true, nil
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
	return !at.Add(s.settings.ReadBound).Before(accountedAt.Add(s.retentionTTL - 2*s.settings.ClockSkew))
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
// such copy. A merged read takes no watermark from a position that names another identity. A read
// whose identity changes while it runs, seen once it has read to its tail or when its reads fail,
// starts again from a new capture. ctx carries the read bound D: a read that reaches it ends, and
// its result says so, as it does for a merged read whose page ended on its byte budget.
func (s *Service) read(ctx context.Context, queued listenerwire.CatchupQueuedRequest) (listenerwire.CatchupFramesResult, error) {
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
		taken, err := s.captureTail(ctx)
		if err != nil {
			return listenerwire.CatchupFramesResult{}, err
		}
		position, held, err := s.position(ctx, queued.SessionID, queued.ContextID)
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
		s.hooks.tailCaptured(ctx, queued, taken.tail)
		if replaced {
			f.start = 0
		} else if s.retentionDue(taken.at, position.AccountedAt) {
			accounted := position.AccountedSeq
			f.retentionAbove = &accounted
		}
		sent, err := s.sendFrames(ctx, f)
		if err != nil {
			if ctx.Err() == nil && s.identityChanged(ctx, taken.identity) {
				continue
			}
			return listenerwire.CatchupFramesResult{}, err
		}
		if !sent.boundEnded && s.identityChanged(ctx, taken.identity) {
			continue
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
		case f.retentionAbove != nil && sent.retentionFirst == 0 && !result.BoundEnded:
			// The read reached its tail and returned no copy above accounted_seq, whose frame would
			// carry the gap, so its answer does. A read that ended at its bound, or on its page's
			// byte budget, first reports nothing here: the read the library asks for next carries
			// the gap on its own first copy above accounted_seq, or in its answer.
			result.Gap = &native.CatchupGap{Kind: native.GapKindRetention, FirstSeq: taken.tail + 1}
		}
		return result, nil
	}
}

// identityChanged reports whether ENVOY_MAILBOXES names another identity now than identity. A
// capture that fails reports no change.
func (s *Service) identityChanged(ctx context.Context, identity string) bool {
	now, err := s.captureTail(ctx)
	return err == nil && now.identity != identity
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
	// bytes is what the frames sent take on the wire (frameBytes).
	bytes int64
	// boundEnded says the read ended at its bound D before its tail, and pageEnded that a merged
	// read ended before its tail at an item in its view whose frame would carry its page past the
	// byte budget, which it did not send.
	boundEnded, pageEnded bool
}

// sendFrames reads f.filter from just after f.start to f.tail through one short-lived ordered read
// of ENVOY_MAILBOXES (bus.Client.OpenReader), made after the capture and closed as the read ends
// (a reader), and sends each item it reads that is in its view as a catch-up frame on f.live,
// through the storage client (sendItem); an item a merged read's view excludes is passed over, so
// the read goes on past it to the tail. The reader takes no acknowledgement and keeps no state on
// disk. Its read ends at the first item above the tail, once the reader reports nothing more
// pending and the stream's leader confirms no matching item remains up to the tail
// (sendLeaderTail), or, for a merged read, at the item in its view that its page's byte budget
// holds back; a pull that takes none while the reader still holds some is made again, so a read
// never ends before its tail by a pull that came back empty. A delivery the reader lost never
// skips an item: the reader reads again from just after the last
// item it answered (bus.Reader.Next). At ctx's deadline the read ends with boundEnded; at ctx's
// other end it fails.
func (s *Service) sendFrames(ctx context.Context, f framing) (framed, error) {
	out := framed{last: f.start}
	if f.start >= f.tail {
		return out, nil
	}
	reader, err := s.store.OpenReader(ctx, native.MailboxStream, f.filter, f.start+1,
		bus.WithReaderIdle(s.settings.ReadBound+readerIdleMargin), bus.WithReaderName(readerPrefix))
	if err != nil {
		return s.endedOr(ctx, out, fmt.Errorf("make a reader of %s from %d: %w", f.filter, f.start+1, err))
	}
	defer s.closeReader(ctx, reader)
	seen := f.start
	for {
		if ctx.Err() != nil {
			return s.endedOr(ctx, out, ctx.Err())
		}
		batch, pending, err := reader.Next(ctx, readBatch)
		if err != nil {
			return s.endedOr(ctx, out, fmt.Errorf("pull the reader of %s: %w", f.filter, err))
		}
		for _, msg := range batch {
			if msg.Sequence > f.tail {
				return out, nil
			}
			if ctx.Err() != nil {
				return s.endedOr(ctx, out, ctx.Err())
			}
			if err := s.sendItem(ctx, f, &out, msg); err != nil {
				return s.endedOr(ctx, out, err)
			}
			if out.pageEnded {
				return out, nil
			}
			seen = msg.Sequence
		}
		if pending == 0 {
			return s.sendLeaderTail(ctx, f, out, seen)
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

// sendLeaderTail finishes (seen, f.tail] under f.filter at ENVOY_MAILBOXES' leader once the
// reader reports nothing pending. A reader's consumer holds one replica, so JetStream can place it
// on a follower whose copy has not yet applied every message the leader acknowledged up to f.tail;
// leader-routed NextBySubject reads deliver any item the follower lacked in stream order and prove
// none remain before the read reports its tail reached.
func (s *Service) sendLeaderTail(ctx context.Context, f framing, out framed, seen uint64) (framed, error) {
	for next := seen + 1; next <= f.tail; {
		if ctx.Err() != nil {
			return s.endedOr(ctx, out, ctx.Err())
		}
		msg, err := s.store.NextBySubject(ctx, native.MailboxStream, f.filter, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return out, nil
		}
		if err != nil {
			return s.endedOr(ctx, out, fmt.Errorf("read %s of %s from %d at its leader: %w", f.filter, native.MailboxStream, next, err))
		}
		if msg.Sequence > f.tail {
			return out, nil
		}
		if ctx.Err() != nil {
			return s.endedOr(ctx, out, ctx.Err())
		}
		if err := s.sendItem(ctx, f, &out, msg); err != nil {
			return s.endedOr(ctx, out, err)
		}
		if out.pageEnded {
			return out, nil
		}
		next = msg.Sequence + 1
	}
	return out, nil
}

// endedOr is out with boundEnded when ctx has reached its deadline, the read bound D; any other
// end of the read is err.
func (s *Service) endedOr(ctx context.Context, out framed, err error) (framed, error) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		out.boundEnded = true
		return out, nil
	}
	return out, err
}

// closeReader closes reader, which deletes its consumer, under a bound of its own, so a read that
// ended at its bound still deletes it. A delete that fails is logged; the server removes the reader
// once no pull has reached it for the read bound D and readerIdleMargin (bus.WithReaderIdle).
func (s *Service) closeReader(ctx context.Context, reader *bus.Reader) {
	deleteCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestWait)
	defer cancel()
	if err := reader.Close(deleteCtx); err != nil {
		s.logger.Warn("catch-up could not delete a reader", "stream", native.MailboxStream, "error", err)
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
// (framing.retentionAbove) carries the gap on its frame (native.ServiceFrame.RetentionGap), so the
// library reports the gap before it hands that copy to its host; a marker or a gap item above it
// carries none, and the gap waits for the next copy the read returns, as it does past an item the
// view excludes. A stored item the builder refuses cannot be sent: an item of the context's own
// mailbox is logged and counted, and the next frame chains from the last one sent; another
// mailbox's is in no view, and its own context's reads count it. Each frame is handed to the
// storage client's connection (bus.Client.Send) with no flush of its own: the run flushes once
// before its answer.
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
		if f.view != nil && msg.Subject != f.view.mailbox {
			return nil
		}
		s.copiesRefused.Inc()
		s.logger.Error("catch-up could not send a stored item its frame builder refuses", "subject", msg.Subject, "seq", seq, "error", err)
		return nil
	}
	gapDue := f.retentionAbove != nil && out.retentionFirst == 0 && seq > *f.retentionAbove
	var frame native.Frame
	if f.view != nil || gapDue {
		if frame, err = native.DecodeFrame(headers.Map()); err != nil {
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
		out.retentionFirst = seq
	}
	out.last = seq
	out.bytes += size
	s.hooks.framePublished(ctx, f.request, seq)
	return nil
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
	return native.DecodeFrame(headers.Map())
}
