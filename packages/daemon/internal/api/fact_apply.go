package api

import (
	"context"
	"net/http"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type requesterKey struct{}

type requester struct {
	mu    sync.Mutex
	claim claim.Token
}

func noteRequesters(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requesterKey{}, &requester{})))
	})
}

func noteRequester(ctx context.Context, token claim.Token) {
	if held, ok := ctx.Value(requesterKey{}).(*requester); ok {
		held.mu.Lock()
		defer held.mu.Unlock()
		held.claim = token
	}
}

func requesterOf(ctx context.Context) claim.Token {
	held, ok := ctx.Value(requesterKey{}).(*requester)
	if !ok {
		return ""
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	return held.claim
}

func (s *server) apply(ctx context.Context, source, eventID string, fact intake.Fact, ahead ...intake.Handler) (intake.Result, error) {
	s.waitForRequester(ctx, fact)
	return s.applyThrough(ctx, source, eventID, fact, ahead...)
}

func (s *server) waitForRequester(ctx context.Context, fact intake.Fact) {
	token := requesterOf(ctx)
	if token == "" || s.awaitStream == nil || s.pool == nil {
		return
	}
	var runs bool
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, named := intake.IssueOf(fact); named {
			runs, err = record.RunsAStepOn(ctx, tx, string(token), issue)
		} else {
			runs, err = record.RunsAStep(ctx, tx, string(token))
		}
		return err
	})
	if err != nil {
		s.log.Warn("api: could not read whether the requester runs a step the fact may end; waiting for its stream", "claim", token, "error", err)
	}
	if runs || err != nil {
		s.awaitStream(ctx, token)
	}
}

func (s *server) readOnce(ctx context.Context, fact intake.Fact) context.Context {
	s.waitForRequester(ctx, fact)
	return intake.ReadFirst(ctx, s.pool, fact, s.handlers...)
}

func (s *server) applyThrough(ctx context.Context, source, eventID string, fact intake.Fact, ahead ...intake.Handler) (intake.Result, error) {
	return applyCompletionFact(ctx, s.pool, s.handlers, source, eventID, fact, ahead...)
}

func applyCompletionFact(ctx context.Context, pool store.TxPool, handlers []intake.Handler, source, eventID string, fact intake.Fact, ahead ...intake.Handler) (intake.Result, error) {
	if len(ahead) == 0 {
		return intake.ApplyFact(ctx, pool, source, eventID, fact, handlers...)
	}
	return intake.ApplyFact(ctx, pool, source, eventID, fact, ahead[0], &handlerChain{handlers: handlers})
}

type handlerChain struct {
	handlers []intake.Handler
	settle   func(context.Context, pgx.Tx) error
}

func (c *handlerChain) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	return intake.ApplyHandlers(ctx, tx, fact, c.handlers)
}

func (c *handlerChain) OpenFact(ctx context.Context) context.Context {
	ctx, c.settle = intake.OpenSettlers(ctx, c.handlers...)
	return ctx
}

func (c *handlerChain) SettleFact(ctx context.Context, tx pgx.Tx) error {
	if c.settle == nil {
		return nil
	}
	return c.settle(ctx, tx)
}

func (c *handlerChain) ReadFact(ctx context.Context, pool store.TxPool, fact intake.Fact) context.Context {
	for _, handler := range c.handlers {
		if reader, ok := handler.(intake.Reader); ok {
			ctx = reader.ReadFact(ctx, pool, fact)
		}
	}
	return ctx
}
