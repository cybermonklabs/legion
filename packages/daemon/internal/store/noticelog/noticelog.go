package noticelog

import (
	"context"
	"encoding/json"
	"log/slog"
)

const queuedLine = "outbox notice queued"

const noticeKind = "notice"

var wait func(ctx context.Context, write func(log *slog.Logger))

func Install(w func(ctx context.Context, write func(log *slog.Logger))) {
	wait = w
}

func Queued(ctx context.Context, row int64, outboxKind, issue string, payload []byte) {
	if outboxKind != noticeKind {
		return
	}
	if wait == nil {
		panic("noticelog.Queued: internal/store is not linked, so no commit can be waited for")
	}
	var notice struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(payload, &notice); err != nil {
		wait(ctx, func(log *slog.Logger) {
			log.Info(queuedLine, "row", row, "issue", issue, "error", err)
		})
		return
	}
	kind := notice.Kind
	wait(ctx, func(log *slog.Logger) {
		log.Info(queuedLine, "row", row, "kind", kind, "issue", issue)
	})
}
