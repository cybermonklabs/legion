package catchup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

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
}

// captureTail reads the service's clock, then ENVOY_MAILBOXES' stream information, which the
// stream's leader answers with its metadata and its state in one answer, so the identity and the
// tail are of one moment of the stream and no stored copy's header enters either. The identity is
// the metadata's consumernames.StreamIdentityMetadataKey; a stream that names none is refused,
// since no frame may go out without one.
func (s *Service) captureTail(ctx context.Context) (capture, error) {
	at := s.now()
	info, err := s.mailboxes.Info(ctx)
	if err != nil {
		return capture{}, fmt.Errorf("read the stream information of %s: %w", native.MailboxStream, err)
	}
	identity := info.Config.Metadata[consumernames.StreamIdentityMetadataKey]
	if !native.ValidStreamID(identity) {
		return capture{}, fmt.Errorf("%s names no stream identity under its metadata key %s: %q", native.MailboxStream, consumernames.StreamIdentityMetadataKey, identity)
	}
	return capture{identity: identity, tail: info.State.LastSeq, at: at}, nil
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
// stream's leader holds it, and false when the key holds none: no write, a delete or a purge.
func (s *Service) keyValue(ctx context.Context, stream, subject string) (*jetstream.RawStreamMsg, bool, error) {
	msg, err := bus.LastBySubject(ctx, s.js, stream, subject)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if op := msg.Header.Get(kvOperationHeader); op == kvDeleted || op == kvPurged {
		return nil, false, nil
	}
	return msg, true, nil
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
// item the read returns above accounted_seq, with first_seq that item's sequence or, when it returns
// none, L + 1; a merged read takes no watermark from a position that names another identity. A read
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
		case f.retentionAbove != nil && sent.retentionFirst != 0:
			// The gap belongs on the frame of this first item above accounted_seq. Native's frame
			// builder carries no gap yet, so until it does the answer carries it, with first_seq
			// that item's sequence.
			result.Gap = &native.CatchupGap{Kind: native.GapKindRetention, FirstSeq: sent.retentionFirst}
		case f.retentionAbove != nil && !result.BoundEnded:
			// The read reached its tail and returned no item above accounted_seq. A read that ended
			// at its bound, or on its page's byte budget, first reports nothing here: the read the
			// library asks for next reports the gap before its own first item above accounted_seq.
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
	// none: the gap goes before the first item the read returns above it.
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
	// retentionFirst is the first frame above framing.retentionAbove, 0 for none.
	retentionFirst uint64
	// bytes is what the frames sent take on the wire (frameBytes).
	bytes int64
	// boundEnded says the read ended at its bound D before its tail, and pageEnded that a merged
	// read ended before its tail at an item in its view whose frame would carry its page past the
	// byte budget, which it did not send.
	boundEnded, pageEnded bool
}

// sendFrames reads f.filter from just after f.start to f.tail through one short-lived ordered
// consumer of ENVOY_MAILBOXES, made after the capture and deleted as the read ends (a reader), and
// publishes each item it reads that is in its view as a catch-up frame on f.live, on the storage
// connection (sendItem); an item a merged read's view excludes is passed over, so the read goes on
// past it to the tail. The reader takes no acknowledgement and keeps no state on disk. Its read
// ends at the first item above the tail, at the item after which the reader holds no more, when a
// pull takes none and the reader then holds none, or, for a merged read, at the item in its view
// that its page's byte budget holds back; a pull that takes none while the reader still holds some
// is made again, so a read never ends before its tail by a pull that came back empty. A delivery
// the reader lost, seen as a gap in the consumer's own sequence, makes it read again from just
// after the last item it read, through a new reader. At ctx's deadline the read ends with
// boundEnded; at ctx's other end it fails.
func (s *Service) sendFrames(ctx context.Context, f framing) (framed, error) {
	out := framed{last: f.start}
	if f.start >= f.tail {
		return out, nil
	}
	reader, err := s.openReader(ctx, f.filter, f.start+1)
	if err != nil {
		return s.endedOr(ctx, out, err)
	}
	defer func() { s.closeReader(ctx, reader) }()
	read := f.start
	delivery := uint64(1)
	pending := reader.CachedInfo().NumPending
	for pending > 0 {
		if ctx.Err() != nil {
			return s.endedOr(ctx, out, ctx.Err())
		}
		batch, err := reader.FetchNoWait(readBatch)
		if err != nil {
			return s.endedOr(ctx, out, fmt.Errorf("pull the reader of %s: %w", f.filter, err))
		}
		took, done, lost := 0, false, false
		for msg := range batch.Messages() {
			if done || lost {
				continue
			}
			took++
			meta, err := msg.Metadata()
			if err != nil {
				return out, fmt.Errorf("read a delivery's metadata: %w", err)
			}
			if meta.Sequence.Consumer != delivery {
				lost = true
				continue
			}
			delivery++
			if meta.Sequence.Stream > f.tail {
				done = true
				continue
			}
			if ctx.Err() != nil {
				return s.endedOr(ctx, out, ctx.Err())
			}
			if err := s.sendItem(ctx, f, &out, msg, meta); err != nil {
				return s.endedOr(ctx, out, err)
			}
			if out.pageEnded {
				done = true
				continue
			}
			read = meta.Sequence.Stream
			pending = meta.NumPending
			done = pending == 0
		}
		if err := batch.Error(); err != nil {
			return s.endedOr(ctx, out, fmt.Errorf("pull the reader of %s: %w", f.filter, err))
		}
		switch {
		case done:
			return out, nil
		case lost:
			s.closeReader(ctx, reader)
			if reader, err = s.openReader(ctx, f.filter, read+1); err != nil {
				return s.endedOr(ctx, out, err)
			}
			delivery = 1
			pending = reader.CachedInfo().NumPending
		case took == 0:
			info, err := reader.Info(ctx)
			if err != nil {
				return s.endedOr(ctx, out, fmt.Errorf("read the reader of %s: %w", f.filter, err))
			}
			pending = info.NumPending
			if pending > 0 {
				pause := time.NewTimer(retryPause)
				select {
				case <-pause.C:
				case <-ctx.Done():
					pause.Stop()
				}
			}
		}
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

// openReader makes a reader of filter from sequence from: a consumer of ENVOY_MAILBOXES filtered on
// filter, a context's own mailbox or every session mailbox of a session, in memory with one
// replica, delivering in stream order and taking no acknowledgement, which the server also removes
// once no pull has reached it for the read bound D and readerIdleMargin.
func (s *Service) openReader(ctx context.Context, filter string, from uint64) (jetstream.Consumer, error) {
	reader, err := s.js.CreateConsumer(ctx, native.MailboxStream, jetstream.ConsumerConfig{
		Name:              readerPrefix + nuid.Next(),
		DeliverPolicy:     jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:       from,
		AckPolicy:         jetstream.AckNonePolicy,
		FilterSubject:     filter,
		MemoryStorage:     true,
		Replicas:          1,
		InactiveThreshold: s.settings.ReadBound + readerIdleMargin,
	})
	if err != nil {
		return nil, fmt.Errorf("make a reader of %s from %d: %w", filter, from, err)
	}
	return reader, nil
}

// closeReader deletes reader, under a bound of its own, so a read that ended at its bound still
// deletes it. A delete that fails is logged; the server removes the reader once it is idle.
func (s *Service) closeReader(ctx context.Context, reader jetstream.Consumer) {
	deleteCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestWait)
	defer cancel()
	name := reader.CachedInfo().Name
	if err := s.js.DeleteConsumer(deleteCtx, native.MailboxStream, name); err != nil {
		s.logger.Warn("catch-up could not delete a reader", "stream", native.MailboxStream, "reader", name, "error", err)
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
// out.pageEnded. A stored item the builder refuses cannot be sent: an item of the context's own
// mailbox is logged and counted, and the next frame chains from the last one sent; another
// mailbox's is in no view, and its own context's reads count it.
func (s *Service) sendItem(ctx context.Context, f framing, out *framed, msg jetstream.Msg, meta *jetstream.MsgMetadata) error {
	seq := meta.Sequence.Stream
	headers, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind: native.FrameKindCatchup,
		Stored: native.StoredCopy{
			Subject:  msg.Subject(),
			Sequence: seq,
			StoredAt: meta.Timestamp,
			Headers:  msg.Headers(),
		},
		ReadStreamID: f.identity,
		RequestID:    f.request.Request.RequestID,
		LastSequence: out.last,
	})
	if err != nil {
		if f.view != nil && msg.Subject() != f.view.mailbox {
			return nil
		}
		s.copiesRefused.Inc()
		s.logger.Error("catch-up could not send a stored item its frame builder refuses", "subject", msg.Subject(), "seq", seq, "error", err)
		return nil
	}
	fields := headers.Map()
	if f.replay != "" {
		fields[listenerwire.CatchupReplayHeader] = []string{f.replay}
	}
	size := int64(0)
	if f.view != nil {
		frame, err := native.DecodeFrame(fields)
		if err != nil {
			return fmt.Errorf("read back the frame of %d: %w", seq, err)
		}
		in, err := s.admits(ctx, f.view, frame)
		if err != nil || !in {
			return err
		}
		size = frameBytes(headers, msg.Data())
		if out.first != 0 && out.bytes+size > f.pageBytes {
			out.pageEnded = true
			return nil
		}
	}
	if err := s.store.PublishMsg(&nats.Msg{Subject: f.live, Header: nats.Header(fields), Data: msg.Data()}); err != nil {
		return fmt.Errorf("publish the frame of %d on %s: %w", seq, f.live, err)
	}
	if out.first == 0 {
		out.first = seq
	}
	// The first item the read returns above accounted_seq is the one a retention gap goes before.
	// The gap belongs in this item's frame, which native.ServiceFrame cannot carry yet; read puts it
	// in the answer instead, with first_seq this item's sequence.
	if f.retentionAbove != nil && out.retentionFirst == 0 && seq > *f.retentionAbove {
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
func storedFrame(msg *jetstream.RawStreamMsg, identity, requestID string) (native.Frame, error) {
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
