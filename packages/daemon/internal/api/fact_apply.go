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
// where a route names one, in the fact's own transaction. It is the package's one call of
// intake.ApplyFact, so every fact a route applies passes it. A handler a route names that runs the
// server's handlers itself, after work of its own in the fact's transaction (chaining: the
// completion route's judgedRecord and joinGate), is handed them and applies alone, answering also
// as the ReviewResolver among them (resolvingChaining), which ApplyFact finds only on a handler it
// is given: a pull request the fact records replays the reviews kept for it through that resolver.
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
	if token := requesterOf(ctx); token != "" && s.awaitStream != nil && s.pool != nil {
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
	if len(ahead) == 0 {
		return intake.ApplyFact(ctx, s.pool, source, eventID, fact, s.handlers...)
	}
	if c, chains := ahead[0].(chaining); chains {
		c.chain(&handlerChain{handlers: s.handlers})
		if resolver := reviewResolverAmong(s.handlers); resolver != nil {
			return intake.ApplyFact(ctx, s.pool, source, eventID, fact, resolvingChaining{chaining: c, ReviewResolver: resolver})
		}
		return intake.ApplyFact(ctx, s.pool, source, eventID, fact, c)
	}
	return intake.ApplyFact(ctx, s.pool, source, eventID, fact, ahead[0], &handlerChain{handlers: s.handlers})
}

// chaining is a handler that runs the server's handlers itself, after work of its own in the
// fact's transaction, and is their Reader, their Settler and their Keeper as handlerChain is
// (judgedRecord and joinGate, which embed the chain they are handed): apply hands it the chain and
// applies it alone.
type chaining interface {
	intake.Handler
	intake.Reader
	intake.Settler
	intake.Keeper
	chain(*handlerChain)
}

// resolvingChaining is a chaining handler that also answers as the ReviewResolver among the
// server's handlers (intake.ReviewResolver), so apply gives ApplyFact one handler that carries it.
type resolvingChaining struct {
	chaining
	intake.ReviewResolver
}

// reviewResolverAmong is the ReviewResolver among handlers, as intake.ApplyFact finds it; nil for
// none.
func reviewResolverAmong(handlers []intake.Handler) intake.ReviewResolver {
	for _, handler := range handlers {
		if resolver, ok := handler.(intake.ReviewResolver); ok {
			return resolver
		}
	}
	return nil
}

// handlerChain applies the server's handlers as one handler (intake.ApplyHandlers), so a handler a
// route names runs ahead of them in a list of two that no append builds: the daemon's walk of what
// each handler reads (textcheck/claimwalk) follows a slice literal and a struct field, and no
// append. It carries every hook intake.ApplyFact gives a handler that a single handler can carry
// to the handlers it holds, in their order, so each runs as it does when they apply alone: it is
// their Reader (ReadFact, before the fact's transaction: the workflow's read of an agent's calls
// among them), their Settler (intake.OpenSettlers) and their Keeper (KeptFact). The ReviewResolver,
// which one handler answers as, is carried by resolvingChaining.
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

func (c *handlerChain) KeptFact(ctx context.Context, tx pgx.Tx, fact intake.Fact) error {
	for _, handler := range c.handlers {
		if keeper, ok := handler.(intake.Keeper); ok {
			if err := keeper.KeptFact(ctx, tx, fact); err != nil {
				return err
			}
		}
	}
	return nil
}
