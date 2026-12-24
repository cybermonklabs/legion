package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
)

func OutlivingAsk(deps *Deps) auth.OutlivingAsk {
	if deps.Store == nil || deps.Store.Pool == nil {
		return nil
	}
	return cipher.OutlivingAsk(deps.Store.Pool, deps.AgentSecrets)
}

func PassOutlivingAsk(deps *Deps) auth.PassOutlivingAsk {
	if deps.Store == nil || deps.Store.Pool == nil {
		return nil
	}
	return cipher.PassOutlivingAsk(deps.Store.Pool, deps.AgentSecrets)
}

func SignInOutlivingAsk(deps *Deps) auth.SignInOutlivingAsk {
	if deps.Store == nil || deps.Store.Pool == nil {
		return nil
	}
	client := deps.AgentSecrets
	return func(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
		return cipher.Outliving(ctx, tx, client, email)
	}
}
