package intake

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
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

type factReadKey struct{}

type factReadRequest struct {
	read func(context.Context) context.Context
}

func (*factReadRequest) Error() string { return "the fact needs a read before it commits" }

func DeferFactRead(ctx context.Context, read func(context.Context) context.Context) bool {
	request, _ := ctx.Value(factReadKey{}).(*factReadRequest)
	if request == nil {
		return false
	}
	if request.read == nil {
		request.read = read
	}
	return true
}

func readBeforeCommit(enabled bool, write func(context.Context, pgx.Tx) error) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		var request *factReadRequest
		if enabled {
			request = &factReadRequest{}
		}
		err := write(context.WithValue(ctx, factReadKey{}, request), tx)
		if err == nil && request != nil && request.read != nil && ctx.Err() == nil {
			return request
		}
		return err
	}
}
