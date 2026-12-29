package cistore

import (
	"context"
	"errors"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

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
