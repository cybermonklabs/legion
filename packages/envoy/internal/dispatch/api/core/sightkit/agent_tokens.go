package sightkit

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// agentTokenUse is what follows the table in the statement of a token's last use, one text for the
// two tables of tokens. It writes a use at most once a minute, and never to a token past its
// expiry (lookUpPersonalToken). Its minute, and the select's that says the use is due, are
// identity.TokenUseInterval, the minute in which each process sends a token's use at most once
// (identity.Cache.TakeTokenUse): change the three together.
const AgentTokenUse = `set last_used_at = now()
		where token_hash = $1
		  and revoked_at is null
		  and expires_at > now()
		  and (last_used_at is null or last_used_at < now() - interval '1 minute')`

func TokenEnded(revoked, expired bool, expiresAt time.Time) error {
	switch {
	case revoked:
		return wirekit.Errorf(apicode.TokenRevoked, "agent token has been revoked")
	case expired:
		return wirekit.Errorf(apicode.TokenExpired,
			"agent token expired at %s; its owner mints a new one in Settings", expiresAt.Format(time.RFC3339Nano))
	}
	return nil
}

func PersonalTokenStands(ctx context.Context, q wirekit.Queryer, plaintext string) error {
	hash := sha256.Sum256([]byte(plaintext))
	var revoked, expired bool
	var expiresAt time.Time
	err := q.QueryRow(ctx, `
		select coalesce(revoked_at <> now(), false), expires_at <= clock_timestamp(), expires_at
		from agent_tokens
		where token_hash = $1
		union all
		select coalesce(revoked_at <> now(), false), expires_at <= clock_timestamp(), expires_at
		from agent_read_tokens
		where token_hash = $1
	`, hash[:]).Scan(&revoked, &expired, &expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return wirekit.Errorf(apicode.Unauthorized, "invalid bearer token")
	}
	if err != nil {
		return fmt.Errorf("read the agent token of a write that commits: %w", err)
	}
	return TokenEnded(revoked, expired, expiresAt)
}

func PersonalTokenCredential(token identity.KeptToken) *model.Credential {
	scopes := token.Scopes
	readOnly := slices.Contains(scopes, model.ScopeRead)
	if readOnly {
		scopes = slices.DeleteFunc(slices.Clone(scopes), func(scope string) bool { return scope == model.ScopeRead })
	}
	return &model.Credential{
		Scopes: scopes, TokenID: token.ID, TokenName: token.Name, TokenExpiresAt: token.ExpiresAt, ReadOnly: readOnly,
		Projects: token.Projects,
	}
}

// TokenExpiresHeader names, on each answer to a request a personal token makes, that token's
// expires_at as an RFC 3339 time in UTC with every fractional digit it has: the text the token
// lists answer for it (model.AgentToken.ExpiresAt). It is GitHub's answer,
// GitHub-Authentication-Token-Expiration, which a script reads to warn as the date nears: the
// holder learns when its token stops working from any answer, with no call of its own, and the
// dispatch command warns in the token's last 7 days (packages/envoy-client). No answer to any
// other credential carries it.
const TokenExpiresHeader = "Dispatch-Token-Expires"

// SetTokenExpiryHeader sets TokenExpiresHeader on w where the caller r carries resolved to a
// personal token (model.Credential.TokenExpiresAt), and answers the value it set. It sets nothing
// and answers "" for every other request: one that presents no personal token, and one whose token
// did not resolve (revoked, expired or unknown), for which resolvedCredential answers nil. Each
// place that resolves a personal token names its expiry once it has and before it answers anything,
// so a refusal there or by any layer behind carries the header as a success does.
func SetTokenExpiryHeader(w http.ResponseWriter, r *http.Request) string {
	credential := wirekit.ResolvedCredential(r.Context())
	if credential == nil || credential.TokenExpiresAt.IsZero() {
		return ""
	}
	expires := credential.TokenExpiresAt.Format(time.RFC3339Nano)
	w.Header().Set(TokenExpiresHeader, expires)
	return expires
}

// nameTokenExpiry is SetTokenExpiryHeader for a mount behind which r may upgrade to a socket: the
// writer it answers writes the header into that socket's 101 too (docs.WithUpgradeHeader).
func NameTokenExpiry(w http.ResponseWriter, r *http.Request) http.ResponseWriter {
	expires := SetTokenExpiryHeader(w, r)
	if expires == "" {
		return w
	}
	return docs.WithUpgradeHeader(w, r, TokenExpiresHeader, expires)
}
