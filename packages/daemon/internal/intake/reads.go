package intake

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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

type ReadsNeeded struct {
	Keys []record.LaunchKey
	read func(ctx context.Context, keys []record.LaunchKey) context.Context
}

func NeedReads(keys []record.LaunchKey, read func(ctx context.Context, keys []record.LaunchKey) context.Context) *ReadsNeeded {
	return &ReadsNeeded{Keys: keys, read: read}
}

func (e *ReadsNeeded) Error() string {
	return fmt.Sprintf("a step of the fact needs the reads of launches %v, which the fact skipped while their agents were starting", e.Keys)
}
