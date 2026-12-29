package cistore

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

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
