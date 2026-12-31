package core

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

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/fold"
)

// Each statement of the mint and of a token's last use names its table in its own text and takes
// what follows the table from one of these. A read-only token's mint takes no list, so each
// table has its own; a token's last use is one text for the two tables:
//
//   - agentTokenInsert and agentReadTokenInsert are the mint of a body that names no expires_at:
//     its columns, their values and the row it answers (createAgentTokenFrom). They name no
//     expires_at either, so the column's default, 90 days after the mint, decides it (migration
//     20261222114300_agent_token_expiry).
//   - agentTokenInsertNamingExpiry and agentReadTokenInsertNamingExpiry are the mint of a body that
//     names one (the last parameter). The statement holds the bound itself: it inserts nothing,
//     and answers no row, for a time that is not after the database's now() or that is more than
//     366 days after it, so the database's one clock judges the time whichever process mints. 366
//     days to the microsecond is inside the bound. Its values are a select, whose parameters take
//     no type from the columns, so each is cast.
//   - agentTokenUse is a token's last use, written at most once a minute, and never to a token
//     past its expiry (lookUpPersonalToken). Its minute, and the select's that says the use is
//     due, are identity.TokenUseInterval, the minute in which each process sends a token's use at
//     most once (identity.Cache.TakeTokenUse): change the three together.
const (
	agentTokenUse = `set last_used_at = now()
		where token_hash = $1
		  and revoked_at is null
		  and expires_at > now()
		  and (last_used_at is null or last_used_at < now() - interval '1 minute')`
)

type CreateAgentTokenResponse struct {
	model.AgentToken
	Token string `json:"token"`
}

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
func (s *Server) personalTokenActor(ctx context.Context, plaintext string) (model.Actor, error) {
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
	standing, err := s.PersonHold(ctx, token.Person, token.Hold)
	if err != nil {
		return model.Actor{}, err
	}
	if standing.Held {
		return model.Actor{}, PersonHeldRefusal(token.Person, standing)
	}
	take := func() bool { return s.Deps.IdentityCache.TakeTokenUse(hash) }
	if err := token.Use.Record(ctx, take, func(ctx context.Context) error {
		// Each statement names its table in its own text (agentTokenUse).
		recordUse := `update agent_tokens ` + agentTokenUse
		if token.ReadOnly {
			recordUse = `update agent_read_tokens ` + agentTokenUse
		}
		_, err := s.Deps.Store.Pool.Exec(ctx, recordUse, hash[:])
		return err
	}); err != nil {
		return model.Actor{}, fmt.Errorf("record agent token use: %w", err)
	}
	// The token's own row says what it may do, and it names the credential that acted: the
	// person's token, not the person at a browser. Its expiry rides on the credential to every
	// answer the request gets (nameTokenExpiry). The scopes and the list are the cache entry's,
	// which no reader of a credential writes to.
	owner := token.Owner
	return model.Actor{Kind: "session", Owner: &owner, Credential: personalTokenCredential(token)}, nil
}

func tokenEnded(revoked, expired bool, expiresAt time.Time) error {
	switch {
	case revoked:
		return Errorf(apicode.TokenRevoked, "agent token has been revoked")
	case expired:
		return Errorf(apicode.TokenExpired,
			"agent token expired at %s; its owner mints a new one in Settings", expiresAt.Format(time.RFC3339Nano))
	}
	return nil
}

func personalTokenStands(ctx context.Context, q Queryer, plaintext string) error {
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
		return Errorf(apicode.Unauthorized, "invalid bearer token")
	}
	if err != nil {
		return fmt.Errorf("read the agent token of a write that commits: %w", err)
	}
	return tokenEnded(revoked, expired, expiresAt)
}

func personalTokenCredential(token identity.KeptToken) *model.Credential {
	return &model.Credential{
		Scopes: token.Scopes, TokenID: token.ID, TokenName: token.Name, TokenExpiresAt: token.ExpiresAt, ReadOnly: token.ReadOnly,
		Projects: token.Projects,
	}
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
// minute ago. Only then does the process write it (agentTokenUse), once the first request that takes
// the answer passes the hold check (personalTokenActor), and only where this process has not taken
// the token's use within identity.TokenUseInterval (identity.Cache.TakeTokenUse, taken after the
// hold check through identity.TokenUse.Record). So a busy agent costs its row one write a minute
// rather than one a request: each refill of the entry reads last_used_at again, which keeps that
// bound across refills, a burst of first requests shares one lookup, and lookups that a drop of
// the cache keeps apart, which may each read the use as due, send it once between them. A write
// that fails keeps its take, since the bound is on what the process sends: last_used_at, which is
// never fresher than a minute, then lags by at most one minute more.
func (s *Server) lookUpPersonalToken(ctx context.Context, hash [sha256.Size]byte, read identity.Read) (identity.KeptToken, bool, error) {
	conn, err := s.Deps.Store.Pool.Acquire(ctx)
	if err != nil {
		return identity.KeptToken{}, false, fmt.Errorf("take a connection to look up agent token: %w", err)
	}
	defer conn.Release()
	sent := s.Deps.IdentityCache.Now()
	var token identity.KeptToken
	var left time.Duration
	var useDue bool
	err = conn.QueryRow(ctx, `
		select token.id::text, token.name, token.owner, token.scopes, token.projects,
		       token.revoked_at is not null, token.expires_at, token.expires_at - now(),
		       token.last_used_at is null or token.last_used_at < now() - interval '1 minute',
		       token.read_only, coalesce(people.email, ''), `+PersonRowColumns+`
		from (
			select id, name, owner, scopes, projects, revoked_at, expires_at, last_used_at, false as read_only
			from agent_tokens where token_hash = $1
			union all
			select id, name, owner, scopes, null::text[], revoked_at, expires_at, last_used_at, true
			from agent_read_tokens where token_hash = $1
		) as token
		left join people on people.email = `+fold.LoginSQL("token.owner"), hash[:]).
		Scan(&token.ID, &token.Name, &token.Owner, &token.Scopes, &token.Projects, &token.Revoked, &token.ExpiresAt, &left, &useDue,
			&token.ReadOnly, &token.Person, &token.Hold.Held, &token.Hold.EarlierAccount, &token.Hold.TokenStored, &token.Hold.ConfirmedAge, &token.Hold.ReadAt)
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
		if useDue {
			token.Use = new(identity.TokenUse)
		}
	}
	s.Deps.IdentityCache.KeepToken(hash, token, read, stands)
	return token, true, nil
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
	credential := ResolvedCredential(r.Context())
	if credential == nil || credential.TokenExpiresAt.IsZero() {
		return ""
	}
	expires := credential.TokenExpiresAt.Format(time.RFC3339Nano)
	w.Header().Set(TokenExpiresHeader, expires)
	return expires
}

// nameTokenExpiry is SetTokenExpiryHeader for a mount behind which r may upgrade to a socket: the
// writer it answers writes the header into that socket's 101 too (docs.WithUpgradeHeader).
func nameTokenExpiry(w http.ResponseWriter, r *http.Request) http.ResponseWriter {
	expires := SetTokenExpiryHeader(w, r)
	if expires == "" {
		return w
	}
	return docs.WithUpgradeHeader(w, r, TokenExpiresHeader, expires)
}
