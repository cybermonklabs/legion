package intake

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type Settler interface {
	OpenFact(ctx context.Context) context.Context
	SettleFact(ctx context.Context, tx pgx.Tx) error
}

func OpenSettlers(ctx context.Context, handlers ...Handler) (context.Context, func(context.Context, pgx.Tx) error) {
	var settlers []Settler
	for _, handler := range handlers {
		if settler, ok := handler.(Settler); ok {
			ctx = settler.OpenFact(ctx)
			settlers = append(settlers, settler)
		}
	}
	return ctx, func(ctx context.Context, tx pgx.Tx) error {
		for _, settler := range settlers {
			if err := settler.SettleFact(ctx, tx); err != nil {
				return err
			}
		}
		return nil
	}
}

type CleanupWaiter interface {
	TreeCleanupConfirmed()
}

func TellCleanupConfirmed(handlers ...Handler) {
	for _, handler := range handlers {
		if waiter, ok := handler.(CleanupWaiter); ok {
			waiter.TreeCleanupConfirmed()
		}
	}
}
