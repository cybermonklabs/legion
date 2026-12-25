package intake

import (
	"context"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

type Reader interface {
	ReadFact(ctx context.Context, pool store.TxPool, fact Fact) context.Context
}

type PreflightReader interface {
	ReadPreflight(ctx context.Context, pool store.TxPool, fact Fact) context.Context
}

func readPreflight(ctx context.Context, pool store.TxPool, fact Fact, handlers []Handler) context.Context {
	for _, handler := range handlers {
		switch reader := handler.(type) {
		case PreflightReader:
			ctx = reader.ReadPreflight(ctx, pool, fact)
		case Reader:
			ctx = reader.ReadFact(ctx, pool, fact)
		}
	}
	return ctx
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
	return context.WithValue(readPreflight(ctx, pool, storetext.Strings(fact), handlers), readFirstKey{}, true)
}

func readAlready(ctx context.Context) bool {
	read, _ := ctx.Value(readFirstKey{}).(bool)
	return read
}

type SettlementRead func(context.Context, store.TxPool) (context.Context, func())

func (SettlementRead) Error() string { return "the fact needs a read before it commits" }

type SettlementReader interface {
	ReadFromSettlement(context.Context) SettlementRead
}

func ReadFromSettlement(ctx context.Context, handlers ...Handler) SettlementRead {
	var reads []SettlementRead
	for _, handler := range handlers {
		if reader, ok := handler.(SettlementReader); ok {
			if read := reader.ReadFromSettlement(ctx); read != nil {
				reads = append(reads, read)
			}
		}
	}
	if len(reads) == 0 {
		return nil
	}
	return func(ctx context.Context, pool store.TxPool) (context.Context, func()) {
		var stops []func()
		for _, read := range reads {
			var stop func()
			ctx, stop = read(ctx, pool)
			if stop != nil {
				stops = append(stops, stop)
			}
		}
		return ctx, func() {
			for _, stop := range slices.Backward(stops) {
				stop()
			}
		}
	}
}
