package cistore

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

func (w *Writer) MarkHeld(ctx context.Context, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	return w.markVerifyHold(ctx, head, revision, stream, 0)
}

// MarkDeferred holds the verify answer at revision in stream until a GitHub rate limit ends,
// without claiming a whole read or authorizing a settlement. The same record and stream guards
// as MarkHeld apply. Within a revision and stream, a deferral keeps the later deadline; an equal
// or earlier deadline leaves the record untouched. Like MarkHeld, it answers whether it changed
// the record.
func (w *Writer) MarkDeferred(ctx context.Context, head contracts.CIHead, revision uint64, stream int64, until time.Time) (bool, error) {
	return w.markVerifyHold(ctx, head, revision, stream, until.UnixMilli())
}

func (w *Writer) markVerifyHold(ctx context.Context, head contracts.CIHead, revision uint64, stream, until int64) (bool, error) {
	kv := w.store.kv()
	if _, err := w.checkStream(ctx, kv, stream); err != nil {
		return false, err
	}
	at := w.store.clock.Now().UnixMilli()
	_, _, marked, err := w.casHead(ctx, kv, head, func(st *State) (bool, error) {
		if st.VerifyHeldStream == stream {
			if revision < st.VerifyHeldRev {
				return false, nil
			}
			if revision == st.VerifyHeldRev {
				if until != 0 && until <= st.VerifyDeferredUntil {
					return false, nil
				}
				if until == 0 && st.VerifyDeferredUntil == 0 && at == st.VerifyHeldAt {
					return false, nil
				}
			}
		}
		st.VerifyHeldRev, st.VerifyHeldStream, st.VerifyHeldAt = revision, stream, at
		st.VerifyDeferredUntil = until
		return true, nil
	})
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	return marked, err
}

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
