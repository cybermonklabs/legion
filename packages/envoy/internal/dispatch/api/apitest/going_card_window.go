//go:build testhooks

package apitest

import (
	"context"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type HeldCardModelCall struct {
	Words string
	Ctx   context.Context
	Reply chan struct{}
}

// heldWindowAnswerer answers each card once its call's reply is sent. With holding set it holds a
// transaction of that pool on the card's context until then; deaf, it waits for the reply even
// after the card is stopped.
type HeldWindowAnswerer struct {
	Entered chan HeldCardModelCall
	Holding *store.Pool
	Deaf    bool
}

func (a *HeldWindowAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	release := func() {}
	if a.Holding != nil {
		tx, err := a.Holding.Begin(ctx)
		if err != nil {
			return err
		}
		release = func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }
	}
	call := HeldCardModelCall{Words: request.Words, Ctx: ctx, Reply: make(chan struct{})}
	a.Entered <- call
	stopped := ctx.Done()
	if a.Deaf {
		stopped = nil
	}
	select {
	case <-stopped:
		release()
		return ctx.Err()
	case <-call.Reply:
		release()
		if err := emit(going.Text("The ferry left.")); err != nil {
			return err
		}
		return emit(going.End(3, 0))
	}
}
