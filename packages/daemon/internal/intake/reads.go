package intake

import (
	"context"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
)

type Reader interface {
	ReadFact(ctx context.Context, pool store.TxPool, fact Fact) context.Context
}

func readFact(ctx context.Context, pool store.TxPool, fact Fact, handlers []Handler) context.Context {
	for _, handler := range handlers {
		if reader, ok := handler.(Reader); ok {
			ctx = reader.ReadFact(ctx, pool, fact)
		}
	}
	return ctx
}

type readFirstKey struct{}

func ReadFirst(ctx context.Context, pool store.TxPool, fact Fact, handlers ...Handler) context.Context {
	if pg.CommitScoped(ctx) {
		return ctx
	}
	return context.WithValue(readFact(ctx, pool, storetext.Strings(fact), handlers), readFirstKey{}, true)
}

func readAlready(ctx context.Context) bool {
	read, _ := ctx.Value(readFirstKey{}).(bool)
	return read
}
