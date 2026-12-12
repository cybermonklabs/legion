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
	// positionsStream is the stream of the positions bucket, whose leader answers the read of a
	// context's position key.
	positionsStream = "KV_" + native.PositionsBucket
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
// leader of the positions bucket's stream holds it, and false when the key holds none: no write,
// a delete or a purge. A value that does not decode as a native position holds no watermark the
// service can trust, so it reads as none too, and is logged.
func (s *Service) position(ctx context.Context, sid, cid string) (native.NativePosition, bool, error) {
	key, err := native.NativePositionKey(sid, cid)
	if err != nil {
		return native.NativePosition{}, false, err
	}
	msg, err := bus.LastBySubject(ctx, s.js, positionsStream, "$KV."+native.PositionsBucket+"."+key)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return native.NativePosition{}, false, nil
	}
	if err != nil {
		return native.NativePosition{}, false, err
	}
	if op := msg.Header.Get(kvOperationHeader); op == kvDeleted || op == kvPurged {
		return native.NativePosition{}, false, nil
	}
	position, err := native.DecodeNativePosition(msg.Data)
	if err != nil {
		s.logger.Warn("catch-up read a position key that holds no native position, and takes it as no watermark", "key", key, "error", err)
		return native.NativePosition{}, false, nil
	}
	return position, true, nil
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

// read reads the context's own mailbox for queued, from its mailbox_seq to a captured tail, and
// sends each copy as a frame (sendFrames). It captures the identity, the tail and the service's time
// together (captureTail), then reads the context's position key for its watermark (position).
// stream_replaced comes before every numeric comparison: a position that names another identity
// than the one captured makes the read start from the stream's first copy, report a stream_replaced
// gap, and take no retention decision under the old identity. Otherwise a retention gap is due by
// the watermark (retentionDue) before the first item the read returns above accounted_seq, with
// first_seq that item's sequence or, when it returns none, L + 1. A read whose identity changes
// while it runs, seen once it has read to its tail or when its reads fail, starts again from a new
// capture. ctx carries the read bound D: a read that reaches it ends, and its result says so.
func (s *Service) read(ctx context.Context, queued listenerwire.CatchupQueuedRequest) (listenerwire.CatchupFramesResult, error) {
	mailbox, err := native.SessionMailboxSubject(queued.SessionID, queued.ContextID)
	if err != nil {
		return listenerwire.CatchupFramesResult{}, err
	}
	live, err := native.SessionLiveSubject(queued.SessionID, queued.ContextID)
	if err != nil {
		return listenerwire.CatchupFramesResult{}, err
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
		s.hooks.tailCaptured(ctx, queued, taken.tail)
		f := framing{request: queued, mailbox: mailbox, live: live, identity: taken.identity, start: *queued.Request.MailboxSeq, tail: taken.tail}
		replaced := held && position.MailboxStreamID != taken.identity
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
			BoundEnded:      sent.boundEnded,
		}
		switch {
		case replaced:
			result.Gap = &native.CatchupGap{Kind: native.GapKindStreamReplaced, FirstSeq: cmp.Or(sent.first, taken.tail+1)}
		case f.retentionAbove != nil && sent.retentionFirst != 0:
			// The gap belongs on the frame of this first item above accounted_seq. Native's frame
			// builder carries no gap yet, so until it does the answer carries it, with first_seq
			// that item's sequence.
			result.Gap = &native.CatchupGap{Kind: native.GapKindRetention, FirstSeq: sent.retentionFirst}
		case f.retentionAbove != nil && !sent.boundEnded:
			// The read reached its tail and returned no item above accounted_seq. A read that ended
			// at its bound first reports nothing here: the read the library asks for next reports
			// the gap before its own first item above accounted_seq.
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
	request listenerwire.CatchupQueuedRequest
	// mailbox is the context's own mailbox subject, the reader's filter; live is the live subject
	// derived from the request subject, where every frame goes.
	mailbox, live string
	// identity is the identity the read captured, which every frame names.
	identity string
	// start is the read's start cursor, the first frame's chain predecessor; tail is the captured
	// tail L, past which nothing is read.
	start, tail uint64
	// retentionAbove is accounted_seq when the read reports a retention gap, nil when it reports
	// none: the gap goes before the first item the read returns above it.
	retentionAbove *uint64
}

// framed is what sendFrames sent.
type framed struct {
	// first and last are the mailbox sequences of the read's first and last frames; first is 0 and
	// last the start cursor when it sent none.
	first, last uint64
	// retentionFirst is the first frame above framing.retentionAbove, 0 for none.
	retentionFirst uint64
	// boundEnded says the read ended at its bound D before its tail.
	boundEnded bool
}

// sendFrames reads f.mailbox from just after f.start to f.tail through one short-lived ordered
// consumer of ENVOY_MAILBOXES, made after the capture and deleted as the read ends (a reader), and
// publishes each item it reads as a catch-up frame on f.live, on the storage connection
// (publishFrame). The reader takes no acknowledgement and keeps no state on disk. Its read ends at
// the first item above the tail, at the item after which the reader holds no more, or when a pull
// takes none and the reader then holds none; a pull that takes none while the reader still holds
// some is made again, so a read never ends before its tail by a pull that came back empty. A
// delivery the reader lost, seen as a gap in the consumer's own sequence, makes it read again from
// just after the last item it read, through a new reader. At ctx's deadline the read ends with
// boundEnded; at ctx's other end it fails.
func (s *Service) sendFrames(ctx context.Context, f framing) (framed, error) {
	out := framed{last: f.start}
	if f.start >= f.tail {
		return out, nil
	}
	reader, err := s.openReader(ctx, f.mailbox, f.start+1)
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
			return s.endedOr(ctx, out, fmt.Errorf("pull the reader of %s: %w", f.mailbox, err))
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
			if err := s.publishFrame(ctx, f, &out, msg, meta); err != nil {
				return s.endedOr(ctx, out, err)
			}
			read = meta.Sequence.Stream
			pending = meta.NumPending
			done = pending == 0
		}
		if err := batch.Error(); err != nil {
			return s.endedOr(ctx, out, fmt.Errorf("pull the reader of %s: %w", f.mailbox, err))
		}
		switch {
		case done:
			return out, nil
		case lost:
			s.closeReader(ctx, reader)
			if reader, err = s.openReader(ctx, f.mailbox, read+1); err != nil {
				return s.endedOr(ctx, out, err)
			}
			delivery = 1
			pending = reader.CachedInfo().NumPending
		case took == 0:
			info, err := reader.Info(ctx)
			if err != nil {
				return s.endedOr(ctx, out, fmt.Errorf("read the reader of %s: %w", f.mailbox, err))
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

// openReader makes a reader of mailbox from sequence from: a consumer of ENVOY_MAILBOXES filtered on
// mailbox, in memory with one replica, delivering in stream order and taking no acknowledgement,
// which the server also removes once no pull has reached it for the read bound D and
// readerIdleMargin.
func (s *Service) openReader(ctx context.Context, mailbox string, from uint64) (jetstream.Consumer, error) {
	reader, err := s.js.CreateConsumer(ctx, native.MailboxStream, jetstream.ConsumerConfig{
		Name:              readerPrefix + nuid.Next(),
		DeliverPolicy:     jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:       from,
		AckPolicy:         jetstream.AckNonePolicy,
		FilterSubject:     mailbox,
		MemoryStorage:     true,
		Replicas:          1,
		InactiveThreshold: s.settings.ReadBound + readerIdleMargin,
	})
	if err != nil {
		return nil, fmt.Errorf("make a reader of %s from %d: %w", mailbox, from, err)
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

// publishFrame publishes msg, an item of the context's mailbox, as a catch-up frame on f.live,
// built by the contracts' frame builder (native.BuildServiceFrame): the copy's mailbox subject,
// sequence and stored time, Envoy-Frame catchup with the request id, the identity the read
// captured, never the stored copy's own header, and as Nats-Last-Sequence the previous frame of the
// request, out.last, which is the start cursor for its first. A stored item the builder refuses
// cannot be sent: it is logged and counted, and the next frame chains from the last one sent.
func (s *Service) publishFrame(ctx context.Context, f framing, out *framed, msg jetstream.Msg, meta *jetstream.MsgMetadata) error {
	seq := meta.Sequence.Stream
	// The first item the read returns above accounted_seq is the one a retention gap goes before.
	// The gap belongs in this item's frame, which native.ServiceFrame cannot carry yet; read puts it
	// in the answer instead, with first_seq this item's sequence.
	retentionHere := f.retentionAbove != nil && out.retentionFirst == 0 && seq > *f.retentionAbove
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
		s.copiesRefused.Inc()
		s.logger.Error("catch-up could not send a stored item its frame builder refuses", "subject", msg.Subject(), "seq", seq, "error", err)
		return nil
	}
	if err := s.store.PublishMsg(&nats.Msg{Subject: f.live, Header: nats.Header(headers.Map()), Data: msg.Data()}); err != nil {
		return fmt.Errorf("publish the frame of %d on %s: %w", seq, f.live, err)
	}
	if out.first == 0 {
		out.first = seq
	}
	if retentionHere {
		out.retentionFirst = seq
	}
	out.last = seq
	s.hooks.framePublished(ctx, f.request, seq)
	return nil
}
