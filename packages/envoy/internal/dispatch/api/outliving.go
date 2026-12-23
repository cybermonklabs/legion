package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
)

// OutlivingAsk is the question whether a person has access that outlives their browser session
// (cipher.Outliving), asked of deps' database and broker client, for the router's sign-out: the
// module order lets the router reach internal/dispatch/cipher only through this package. With no
// database it is nil, which asks nothing.
func OutlivingAsk(deps *Deps) auth.OutlivingAsk {
	if deps.Store == nil || deps.Store.Pool == nil {
		return nil
	}
	return cipher.OutlivingAsk(deps.Store.Pool, deps.AgentSecrets)
}

// PassOutlivingAsk supplies the same access check for the membership pass,
// with separate budgets for its token read and broker call.
func PassOutlivingAsk(deps *Deps) auth.PassOutlivingAsk {
	if deps.Store == nil || deps.Store.Pool == nil {
		return nil
	}
	return cipher.PassOutlivingAsk(deps.Store.Pool, deps.AgentSecrets)
}

// SignInOutlivingAsk reads the same access as sign-out using the sign-in transaction.
func SignInOutlivingAsk(deps *Deps) auth.SignInOutlivingAsk {
	if deps.Store == nil || deps.Store.Pool == nil {
		return nil
	}
	client := deps.AgentSecrets
	return func(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
		return cipher.Outliving(ctx, tx, client, email)
	}
}
