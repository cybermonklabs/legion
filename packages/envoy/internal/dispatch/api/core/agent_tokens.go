package core

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// personalTokenActor resolves a personal token, and answers the zero actor for a token neither
// agent_tokens nor agent_read_tokens holds. A row of agent_read_tokens is a read-only credential
// (model.Credential.ReadOnly), which the read-only gate holds to the read class: its scopes are the
// person scope where the row holds it, and never read, which marks the credential and is no scope a
// route can require. A row of agent_tokens carries its list of projects (model.Credential.Projects),
// which decides what the token reads (access.Resolve); a read-only token lists none. A revoked
// token is 401 TOKEN_REVOKED, and one at or past its expires_at 401 TOKEN_EXPIRED, naming the
// expiry; revocation is read first, so a revoked token keeps its own answer once it has expired too.
//
// The answer comes from the process's identity cache (Deps.IdentityCache) while it holds one for
// the token, with no statement, and otherwise from one lookup (lookUpPersonalToken), which every
// request that misses on the token while it runs shares (identity.Cache.JoinToken). Either way
// the credential names the same token, scopes and expiry. The expiry is the database's: the token
// is expired where its lookup read it so, and from the moment the time the database said was left
// runs out on the cache's clock (KeptToken.ExpiresBy), so a request that joined a lookup that
// began before the expiry and answered after it is refused too.
//
// A harness run's bearer (RunGrantBearerPrefix) is no personal token: it is refused 401 here, before
// any lookup, since only POST /api/v2/mcp takes it, and that route reads it before any of this.
func (s *Server) personalTokenActor(ctx context.Context, plaintext string) (model.Actor, error) {
	if strings.HasPrefix(plaintext, RunGrantBearerPrefix) {
		return model.Actor{}, Errorf(apicode.Unauthorized, RunGrantOffItsRoute)
	}
	if s.Deps.Store == nil {
		return model.Actor{}, nil
	}
	hash := sha256.Sum256([]byte(plaintext))
	token, held := s.Deps.IdentityCache.Token(hash)
	if !held {
		var found bool
		var err error
		if token, found, err = s.Deps.IdentityCache.JoinToken(ctx, hash, s.lookUpPersonalToken); err != nil || !found {
			return model.Actor{}, err
		}
	}
	if err := tokenEnded(token.Revoked, token.Expired || s.Deps.IdentityCache.Reached(token.ExpiresBy), token.ExpiresAt); err != nil {
		return model.Actor{}, err
	}
	// The token's own row says what it may do, and it names the credential that acted: the
	// person's token, not the person at a browser. Its expiry rides on the credential to every
	// answer the request gets (nameTokenExpiry). The scopes and the list are the cache entry's,
	// which no reader of a credential writes to.
	owner := token.Owner
	return model.Actor{Kind: "session", Owner: &owner, Credential: PersonalTokenCredential(token)}, nil
}

// lookUpPersonalToken reads the token whose SHA-256 is hash from agent_tokens and
// agent_read_tokens in one statement, and keeps the answer in the process's identity cache from
// read, the moment its join began (identity.Cache.JoinToken); found is false for a token neither
// table holds, which is not kept, so random bearers cannot fill the cache. The database judges the
// expiry and answers the time left to it, so two processes on hosts whose clocks differ refuse a
// token from the same moment, and a kept answer never outlives it: a live token's entry stands for
// that time, cut to identity.IdentityCacheTTL. A revoked or expired token's stands
// IdentityCacheTTL, since neither changes back. The answer's expiry on the cache's clock
// (KeptToken.ExpiresBy) counts that time from when the statement goes out on the connection the
// lookup has taken, since the database measures it from the statement's start: counted from read,
// a wait for a connection would refuse the token that long before its expiry.
//
// The statement also says whether the token's use is due: none written yet, or the last more than a
// minute ago. Only then, and only where this process has not taken the token's use within
// identity.TokenUseInterval (identity.Cache.TakeTokenUse), does the process write it
// (agentTokenUse), before it keeps the answer. So a busy agent costs its row one write a minute
// rather than one a request: each refill of the entry reads last_used_at again, which keeps that
// bound across refills, a burst of first requests shares one lookup, and lookups that a drop of
// the cache keeps apart, which may each read the use as due, send it once between them. A write
// that fails keeps its take, since the bound is on what the process sends: last_used_at, which is
// never fresher than a minute, then lags by at most one minute more.
func (s *Server) lookUpPersonalToken(ctx context.Context, hash [sha256.Size]byte, read identity.Read) (identity.KeptToken, bool, error) {
	conn, err := s.Deps.Store.Pool.AcquireJudged(ctx)
	if err != nil {
		return identity.KeptToken{}, false, fmt.Errorf("take a connection to look up agent token: %w", err)
	}
	defer conn.Release()
	sent := s.Deps.IdentityCache.Now()
	var token identity.KeptToken
	var left time.Duration
	var useDue bool
	err = conn.QueryRow(ctx, `
		select id::text, name, owner, scopes, projects, revoked_at is not null, expires_at, expires_at - now(),
		       last_used_at is null or last_used_at < now() - interval '1 minute', false
		from agent_tokens
		where token_hash = $1
		union all
		select id::text, name, owner, scopes, null::text[], revoked_at is not null, expires_at, expires_at - now(),
		       last_used_at is null or last_used_at < now() - interval '1 minute', true
		from agent_read_tokens
		where token_hash = $1
	`, hash[:]).Scan(&token.ID, &token.Name, &token.Owner, &token.Scopes, &token.Projects, &token.Revoked, &token.ExpiresAt, &left, &useDue, &token.ReadOnly)
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.KeptToken{}, false, nil
	}
	if err != nil {
		return identity.KeptToken{}, false, fmt.Errorf("look up agent token: %w", err)
	}
	token.Expired = left <= 0
	if !sent.IsZero() {
		token.ExpiresBy = sent.Add(left)
	}
	if token.ReadOnly {
		token.Scopes = slices.DeleteFunc(token.Scopes, func(scope string) bool { return scope == model.ScopeRead })
	}
	stands := identity.IdentityCacheTTL
	if !token.Revoked && !token.Expired {
		stands = left
		if useDue && s.Deps.IdentityCache.TakeTokenUse(hash) {
			// Each statement names its table in its own text (agentTokenUse). It runs on the
			// lookup's own connection: one more taken from the pool while this one is held could
			// wait on a pool that such held connections fill.
			recordUse := `update agent_tokens ` + agentTokenUse
			if token.ReadOnly {
				recordUse = `update agent_read_tokens ` + agentTokenUse
			}
			if _, err := conn.Exec(ctx, recordUse, hash[:]); err != nil {
				return identity.KeptToken{}, false, fmt.Errorf("record agent token use: %w", err)
			}
		}
	}
	s.Deps.IdentityCache.KeepToken(hash, token, read, stands)
	return token, true, nil
}
