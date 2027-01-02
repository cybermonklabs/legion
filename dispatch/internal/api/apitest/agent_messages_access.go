//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

type HoldConversationStatement struct {
	Prefix string
	Before atomic.Pointer[func()]
}

func (h *HoldConversationStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, h.Prefix) {
		if before := h.Before.Swap(nil); before != nil {
			(*before)()
		}
	}
	return ctx
}

func (*HoldConversationStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
