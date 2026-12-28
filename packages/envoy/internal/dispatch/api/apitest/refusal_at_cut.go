package apitest

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type refusalPanics struct{ store.Conn }

func (c refusalPanics) CheckContext(ctx context.Context, method string) error {
	if err := c.Conn.CheckContext(ctx, method); err != nil {
		panic(err)
	}
	return nil
}

// PanicOnRefusalAtCut is a store decorator that panics where the store refuses a call at a cut, so
// a test whose request makes one fails even where the server would answer the refusal.
func PanicOnRefusalAtCut(inner store.Conn) store.Conn { return refusalPanics{Conn: inner} }
