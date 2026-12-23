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

// requesterKey is the context key of a request's requester (noteRequesters).
type requesterKey struct{}

// requester is the claim whose grant a request redeemed (redeem), "" while it has redeemed none.
// A controller's grant, an operator's bearer and a claim's own secret note none.
type requester struct {
	mu    sync.Mutex
	claim claim.Token
}

// noteRequesters gives every request a requester its grant check notes (redeem) and apply reads,
// in this one place because every route passes it, as trackTransactions marks every request for
// the pool.
func noteRequesters(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requesterKey{}, &requester{})))
	})
}

// noteRequester notes token as the claim whose grant the request of ctx redeemed.
func noteRequester(ctx context.Context, token claim.Token) {
	if held, ok := ctx.Value(requesterKey{}).(*requester); ok {
		held.mu.Lock()
		defer held.mu.Unlock()
		held.claim = token
	}
}

// requesterOf is the claim whose grant the request of ctx redeemed, "" for none.
func requesterOf(ctx context.Context) claim.Token {
	held, ok := ctx.Value(requesterKey{}).(*requester)
	if !ok {
		return ""
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	return held.claim
}

// apply applies fact under source and eventID through the handlers (intake.ApplyFact), ahead first
// where a route names one, in the fact's own transaction. It and applyThrough, which a route that
// applies one fact twice calls after readOnce, hold the package's one call of intake.ApplyFact, so
// every fact a route applies passes the wait below.
//
// An agent's answer and its request reach the daemon apart, and the record of a step names the
// model of the answer the agent's machine has handled (workflow's endStep), so a fact of an
// agent's own request that ends the agent's own step must wait for the agent's stream first. A
// fact ends a step only of an issue it names, and the step is the agent's own only where the
// record names the agent the agent of that run. So before the fact's transaction apply waits for
// the requester's stream (Options.AwaitStream) where the record names the requester the agent of
// a run that is not ended on the issue the fact names (record.RunsAStepOn), or on any issue for a
// fact that names no one issue (intake.IssueOf). A request no claim's grant made has no requester
// and waits for nothing. A read of the record that fails waits, as a run named would: the wait
// costs at most its bound, and the fact applies either way.
func (s *server) apply(ctx context.Context, source, eventID string, fact intake.Fact, ahead ...intake.Handler) (intake.Result, error) {
	s.waitForRequester(ctx, fact)
	return s.applyThrough(ctx, source, eventID, fact, ahead...)
}

// waitForRequester is apply's wait for the requester's stream before fact applies.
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

// readOnce is apply's wait for the requester's stream, then the handlers' reads before fact's
// transaction (intake.ReadFirst), made once for a route that applies fact twice: each applyThrough
// on the ctx it answers waits for nothing and reads nothing again, so a read that waits out its
// bound, an agent's that answers no read among them, waits once.
func (s *server) readOnce(ctx context.Context, fact intake.Fact) context.Context {
	s.waitForRequester(ctx, fact)
	return intake.ReadFirst(ctx, s.pool, fact, s.handlers...)
}

// applyThrough is apply after its wait: fact through the handlers, ahead first where a route names
// one, in the fact's own transaction.
func (s *server) applyThrough(ctx context.Context, source, eventID string, fact intake.Fact, ahead ...intake.Handler) (intake.Result, error) {
	if len(ahead) == 0 {
		return intake.ApplyFact(ctx, s.pool, source, eventID, fact, s.handlers...)
	}
	return intake.ApplyFact(ctx, s.pool, source, eventID, fact, ahead[0], &handlerChain{handlers: s.handlers})
}

// handlerChain applies the server's handlers as one handler (intake.ApplyHandlers), so a handler a
// route names runs ahead of them in a list of two that no append builds: the daemon's walk of what
// each handler reads (textcheck/claimwalk) follows a slice literal and a struct field, and no
// append. It carries every hook intake.ApplyFact gives a handler to the handlers it holds, in their
// order, so each runs as it does when they apply alone: it is their Reader (ReadFact, before the
// fact's transaction: the workflow's read of an agent's calls among them) and their Settler
// (intake.OpenSettlers).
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
