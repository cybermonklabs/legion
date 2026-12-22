package intake

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type architectSessionKey struct{}

type architectSession struct {
	claim   claim.Token
	session string
}

func WithArchitectSession(ctx context.Context, architect claim.Token, session string) context.Context {
	if session == "" {
		return ctx
	}
	return context.WithValue(ctx, architectSessionKey{}, architectSession{claim: architect, session: session})
}

// A replacement architect can have the same claim token, issue generation and open step.
func ArchitectSessionRefusal(ctx context.Context, records record.Store, tx pgx.Tx, architect claim.Token) (*Refusal, error) {
	bound, ok := ctx.Value(architectSessionKey{}).(architectSession)
	if !ok {
		return nil, nil
	}
	session, _, err := records.ClaimSession(ctx, tx, architect)
	if err != nil || bound.claim == architect && bound.session == session {
		return nil, err
	}
	return &Refusal{Status: http.StatusForbidden, Code: "GRANT_REVOKED", Message: "grant no longer belongs to an authenticated claim"}, nil
}
