package cistore

import (
	"context"
	"errors"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

// MarkHeld writes revision, read in the stream stream (VerifyRequests), as the VerifyHeldRev of
// head's record and the writer's moment as its VerifyHeldAt: the caller held its answer to the
// verify request it read at that revision, having read the head from GitHub whole, written what
// it read and found a check suite GitHub still runs. It authorizes nothing: the listener waiting
// on the request reads it only to tell a request Dispatch holds from one it has not answered, and
// logs no ERROR of a request Dispatch holds (checkVerify).
//
// It refuses (errStreamChanged) when the bucket is held in another stream than stream, as
// MarkVerified does, and it writes stream as the record's VerifyHeldStream. Within one stream, a
// hold of a revision below the record's VerifyHeldRev writes nothing, so a hold of an earlier
// request never moves the hold of a newer one; a hold the record carries of another stream, as
// where the bucket was created again between the stream check and the write, does not compare,
// and this one replaces it whatever its revision. A record the bucket no longer holds is not made
// again for it. Like RetireVerify it is one compare-and-swap of the record as read (casHead),
// outside the batched observation writes and their bounds (write): a hold never drops a record's
// statuses or marks it Overflowed. It moves no Generation, LastEventAt or snapshot, and answers
// whether it changed the record.
func (w *Writer) MarkHeld(ctx context.Context, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	kv := w.store.kv()
	if _, err := w.checkStream(ctx, kv, stream); err != nil {
		return false, err
	}
	at := w.store.clock.Now().UnixMilli()
	_, _, marked, err := w.casHead(ctx, kv, head, func(st *State) (bool, error) {
		if st.VerifyHeldStream == stream && (revision < st.VerifyHeldRev || (revision == st.VerifyHeldRev && at == st.VerifyHeldAt)) {
			return false, nil
		}
		st.VerifyHeldRev, st.VerifyHeldStream, st.VerifyHeldAt = revision, stream, at
		return true, nil
	})
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	return marked, err
}

// waitStream is the identity of the stream the bucket is held in (streamIdentity), read within
// ctx and RecordWait on the store's clock, for a wait to count Dispatch's holds of its request by
// (verifyWait.stream). A read that fails logs a WARN and answers zero, a stream no hold is of.
func (z *summarizer) waitStream(ctx context.Context, logger *logging.Logger, head contracts.CIHead) int64 {
	read, cancel := z.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	stream, err := streamIdentity(read, z.store.kv())
	if err != nil {
		logger.Warn("checks verify stream not read",
			slog.String("sha", head.SHA), slog.String("number", head.Number), slog.String("error", err.Error()))
		return 0
	}
	return stream
}
