package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const agentTokenPrefixLength = 8

// PersonalAgentTokenPrefix identifies a personal agent token in its plaintext form.
const PersonalAgentTokenPrefix = "dsp_"

// A person's personal tokens are kept in two tables. agent_tokens holds every token that may
// write. agent_read_tokens holds every read-only token: one that holds read (model.ScopeRead),
// alone or beside resource scopes. Dispatch admits it on the read class and on caller-introspection
// routes (refuseLimitedToken). A build before read-only tokens looks a bearer up in agent_tokens
// alone, so it finds no read-only token and answers it 401, rather than read its scopes and let
// it write (migration 20261120023712_agent_read_tokens). Both tables carry the same columns, and
// agentTokenColumns is what every statement here answers of a row, as scanAgentToken reads it.
const agentTokenColumns = `id::text, name, prefix, scopes, created_at, last_used_at, revoked_at`

// The mint and a token's last use each run one of two statements, one per table. Each names its
// table in its own text, so the census of item-row writers (item_writer_census_test.go) reads the
// table it writes, and takes what follows the table from one of these, so the two stay one text:
// agentTokenInsert is the mint's columns, their values and the row it answers (createAgentTokenFrom),
// and agentTokenUse is a token's last use, written at most once a minute (personalTokenActor).
const (
	agentTokenInsert = `(owner, name, token_hash, prefix, scopes)
		values ($1, $2, $3, $4, $5)
		returning ` + agentTokenColumns
	agentTokenUse = `set last_used_at = now()
		where token_hash = $1
		  and revoked_at is null
		  and (last_used_at is null or last_used_at < now() - interval '1 minute')`
)

type createAgentTokenResponse struct {
	model.AgentToken
	Token string `json:"token"`
}

// listAgentTokens is GET /api/v1/me/agent-tokens: the caller's tokens of both tables, newest
// first, each with the scopes it holds, so a read-only token is listed holding read.
func (s *server) listAgentTokens(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	tokens, err := s.agentTokensOf(r.Context(), actor.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, tokens)
}

// agentTokensOf is every personal agent token owner holds, newest first, the revoked ones among
// them with their revoked_at: what GET /api/v1/me/agent-tokens answers whole and GET
// /api/v2/me/agent-tokens pages.
func (s *server) agentTokensOf(ctx context.Context, owner string) ([]model.AgentToken, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select `+agentTokenColumns+`
		from agent_tokens
		where owner = $1
		union all
		select `+agentTokenColumns+`
		from agent_read_tokens
		where owner = $1
		order by created_at desc
	`, owner)
	if err != nil {
		return nil, fmt.Errorf("list agent tokens: %w", err)
	}
	defer rows.Close()

	tokens := []model.AgentToken{}
	for rows.Next() {
		token, err := scanAgentToken(rows)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent tokens: %w", err)
	}
	return tokens, nil
}

// createAgentTokenInput is the body of POST /api/v1/me/agent-tokens and of POST
// /api/v2/me/agent-tokens (createAgentTokenV2).
type createAgentTokenInput struct {
	Name string `json:"name" required:"true"`
	// Scopes is the set the new token holds. A body that names none at all leaves it to the
	// intersection of the caller's own grants and mintDefaultScopes (callerScopes), which is why
	// the field is a pointer: an empty array asks for no scopes, not the default. A token holds
	// p0 only where its body names it and its maker holds it. A set that holds read is a
	// read-only token's: read alone or beside resource scopes, never beside approve or p0.
	// Explicit inputs cannot name the reader-only issue-create word.
	Scopes *[]string `json:"scopes" enum:"inbox,asks,messages,people,subscribers,documents,comments,credentials,claims,results,approve,p0,read"`
}

// createAgentToken is POST /api/v1/me/agent-tokens. Its answer is the one time the token's
// plaintext is shown, so an Idempotency-Key never keeps it (keyedWrites, answerHoldsSecret): the
// insert commits in a transaction of its own, which marks the key committed, and a repeat under the
// key is 409 KEY_COMMITTED - the token was made and cannot be shown again - never a second token.
// A token whose set holds read is kept in agent_read_tokens, and every other in agent_tokens.
func (s *server) createAgentToken(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input createAgentTokenInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.createAgentTokenFrom(w, r, actor, input)
}

// createAgentTokenFrom mints the token input asks for as actor and answers it, the plaintext with
// it: the work of POST /api/v1/me/agent-tokens and POST /api/v2/me/agent-tokens once each has read
// its body.
func (s *server) createAgentTokenFrom(w http.ResponseWriter, r *http.Request, actor model.Actor, input createAgentTokenInput) {
	// Stored with line feeds alone (pmdoc.LineFeeds), as every text a write stores is.
	input.Name = strings.TrimSpace(pmdoc.LineFeeds(input.Name))
	if input.Name == "" {
		writeError(w, r, apicode.AgentTokenInput, "name is required")
		return
	}
	scopes, ok := s.tokenScopes(w, r, input.Scopes)
	if !ok {
		return
	}
	// Each statement names its table in its own text (agentTokenInsert).
	insert := `insert into agent_tokens ` + agentTokenInsert
	if slices.Contains(scopes, model.ScopeRead) {
		insert = `insert into agent_read_tokens ` + agentTokenInsert
	}

	plaintext, hash, err := newAgentToken()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	prefix := plaintext[len(PersonalAgentTokenPrefix) : len(PersonalAgentTokenPrefix)+agentTokenPrefixLength]
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	token, err := scanAgentToken(tx.QueryRow(r.Context(), insert, actor.ID, input.Name, hash[:], prefix, scopes))
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("create agent token: %w", err))
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("create agent token: %w", err))
		return
	}
	WriteJSON(w, http.StatusCreated, createAgentTokenResponse{AgentToken: token, Token: plaintext})
}

// updateAgentTokenScopesInput is the body of the /api/v1 and /api/v2 token PATCHes.
// No token changes to or from read only.
type updateAgentTokenScopesInput struct {
	Scopes *[]string `json:"scopes" required:"true" enum:"inbox,asks,messages,people,subscribers,documents,comments,credentials,claims,results,approve,p0"`
}

// updateAgentTokenScopes is PATCH /api/v1/me/agent-tokens/{id}: the accepted set one of the
// caller's own tokens is to hold, with the mint's refusals. Until issue-create is an accepted
// input, an existing creation grant survives this replacement; revoking the token removes it.
// Its answer holds no plaintext — the token's secret was shown once, at the mint — so its key
// keeps that answer, which is why it is not in answerHoldsSecret (request_keys.go).
// The update runs in a transaction of the shared pool, as every keyed write does: the commit
// step marks the request's key committed with the write itself (markRequestKeyCommitted).
//
// No token changes to or from read only, so both are 400 TOKEN_SCOPES_INPUT: a set that holds
// read, since a token that writes never gains it, and any set for a read-only token, whose scopes
// never change at all. An agent holding a token keeps what it was given until the token is
// revoked; a person who wants it to read only, or to write, makes a new token.
func (s *server) updateAgentTokenScopes(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	if !requireUUIDPath(w, r, "token", apicode.TokenIDInput) {
		return
	}
	var input updateAgentTokenScopesInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.updateAgentTokenScopesFrom(w, r, actor, input)
}

// updateAgentTokenScopesFrom gives the caller's token the path's {id} names the set input holds
// and answers the token: the work of PATCH /api/v1/me/agent-tokens/{id} and PATCH
// /api/v2/me/agent-tokens/{id} once each has read its body. A token of another person's, or
// none, is 404 NOT_FOUND; the /api/v2 route has answered its own 404 for one already.
func (s *server) updateAgentTokenScopesFrom(w http.ResponseWriter, r *http.Request, actor model.Actor, input updateAgentTokenScopesInput) {
	if input.Scopes == nil {
		writeError(w, r, apicode.TokenScopesInput,
			"scopes is required: it is the whole set the token is to hold")
		return
	}
	if slices.Contains(*input.Scopes, model.ScopeRead) {
		writeError(w, r, apicode.TokenScopesInput,
			"no token's scopes change to or from read: a token that writes never gains read, and a read-only token keeps the scopes it was made with. A person makes a new token for that, and revokes this one")
		return
	}
	scopes, ok := s.tokenScopes(w, r, input.Scopes)
	if !ok {
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	// Retain the target's reader-only grant in the same UPDATE, even when the editor lacks it.
	// The requested set contains only accepted inputs, so it can neither add issue-create nor
	// carry legacy person into a partial set.
	token, err := scanAgentToken(tx.QueryRow(r.Context(), `
		update agent_tokens
		set scopes = $3::text[] || case when $4 = any(scopes) then array[$4] else '{}'::text[] end
		where id = $1 and owner = $2
		returning `+agentTokenColumns, r.PathValue("id"), actor.ID, scopes, model.ScopeIssueCreate))
	if errors.Is(err, pgx.ErrNoRows) {
		// No token of the caller's that writes. One of the caller's read-only tokens is still
		// refused by name, so the person learns why rather than that it is not there.
		var readOnly bool
		if err := tx.QueryRow(r.Context(), `
			select exists (select 1 from agent_read_tokens where id = $1 and owner = $2)
		`, r.PathValue("id"), actor.ID).Scan(&readOnly); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("update agent token scopes: %w", err))
			return
		}
		if readOnly {
			writeError(w, r, apicode.TokenScopesInput,
				"this token is read only, and a read-only token keeps the scopes it was made with. A person makes a new token for other scopes, and revokes this one")
			return
		}
		writeError(w, r, apicode.NotFound, "not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("update agent token scopes: %w", err))
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("update agent token scopes: %w", err))
		return
	}
	WriteJSON(w, http.StatusOK, token)
}

// tokenWords is the explicit input vocabulary, not the supported stored words or default grants.
// Readers retain issue-create before a later release lets these inputs grant it.
var tokenWords = []string{
	model.ScopeInbox,
	model.ScopeAsks,
	model.ScopeMessages,
	model.ScopePeople,
	model.ScopeSubscribers,
	model.ScopeDocuments,
	model.ScopeComments,
	model.ScopeCredentials,
	model.ScopeClaims,
	model.ScopeResults,
	model.ScopeApprove,
	model.ScopeP0,
	model.ScopeRead,
}

// storedTokenWords is the explicit vocabulary readers retain from personal-token rows.
// Compatibility words such as person reach neither an answer nor a new act.
var storedTokenWords = []string{
	model.ScopeInbox,
	model.ScopeAsks,
	model.ScopeMessages,
	model.ScopePeople,
	model.ScopeSubscribers,
	model.ScopeDocuments,
	model.ScopeComments,
	model.ScopeCredentials,
	model.ScopeClaims,
	model.ScopeResults,
	model.ScopeApprove,
	model.ScopeP0,
	model.ScopeIssueCreate,
	model.ScopeRead,
}

// filterTokenScopes removes unsupported stored words in place, preserving the remaining order.
// Only scanned rows, which own their slices, may call it. Live credentials omit read; response
// metadata keeps it. Compatibility words and unknown words reach neither an answer nor a new act.
func filterTokenScopes(scopes []string, keepRead bool) []string {
	return slices.DeleteFunc(scopes, func(scope string) bool {
		return !slices.Contains(storedTokenWords, scope) || (!keepRead && scope == model.ScopeRead)
	})
}

// tokenScopes is the set a mint or an edit requests: the explicit input set, or the intersection
// of the maker's current credential and mintDefaultScopes (callerScopes). It reads the live
// credential through the request's existing resolver, never the actor recorded for attribution:
// a browser's nil act is no permission to delegate an unsupported future grant.
// It refuses an unsupported word with 400 TOKEN_SCOPES_INPUT and an unheld grant with
// 403 OAUTH_SCOPE_REQUIRED. read needs no grant because it only restricts the token. It may
// accompany resource scopes, never approve or p0, since those authorize writes. Repeats fold.
func (s *server) tokenScopes(w http.ResponseWriter, r *http.Request, requested *[]string) ([]string, bool) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return nil, false
	}
	credential := caller.Credential
	if requested == nil {
		return callerScopes(credential), true
	}
	// At most the supported words, whatever the body holds: unknown words are refused and
	// repeats folded, so a long array buys no room.
	scopes := make([]string, 0, min(len(*requested), len(tokenWords)))
	for _, scope := range *requested {
		if !slices.Contains(tokenWords, scope) {
			writeError(w, r, apicode.TokenScopesInput, fmt.Sprintf(
				"%q is no scope this deployment knows; the scopes are %s",
				scope, strings.Join(tokenWords, ", ")))
			return nil, false
		}
		if scope != model.ScopeRead && !credential.Holds(scope) {
			refuseMissingScope(w, r, scope, fmt.Sprintf(
				"this request's credential does not hold the %s scope, so it cannot give it to a token", scope))
			return nil, false
		}
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	if slices.Contains(scopes, model.ScopeRead) &&
		(slices.Contains(scopes, model.ScopeApprove) || slices.Contains(scopes, model.ScopeP0)) {
		writeError(w, r, apicode.TokenScopesInput, fmt.Sprintf(
			"a token holding %s holds it alone or beside resource scopes, never beside %s or %s: settling what a person settles and making work P0 are writes",
			model.ScopeRead, model.ScopeApprove, model.ScopeP0))
		return nil, false
	}
	return scopes, true
}

// mintDefaultScopes is the explicit writing default, independent of input and stored vocabularies.
// p0 is explicit-only. Browser mints share this slice: nothing writes it or appends to it.
var mintDefaultScopes = []string{
	model.ScopeInbox,
	model.ScopeAsks,
	model.ScopeMessages,
	model.ScopePeople,
	model.ScopeSubscribers,
	model.ScopeDocuments,
	model.ScopeComments,
	model.ScopeCredentials,
	model.ScopeClaims,
	model.ScopeResults,
	model.ScopeApprove,
	model.ScopeIssueCreate,
}

// callerScopes intersects the maker's held scopes with the explicit default, in the maker's
// order. A browser shares the default, and a subset needing no filtering shares its own set.
// Only filtering allocates: no caller's credential or immutable fixed set is changed.
func callerScopes(credential *model.Credential) []string {
	if credential == personCredential {
		return mintDefaultScopes
	}
	if credential == nil {
		return []string{}
	}
	for at, scope := range credential.Scopes {
		if slices.Contains(mintDefaultScopes, scope) && credential.Holds(scope) {
			continue
		}
		scopes := make([]string, at, len(credential.Scopes)-1)
		copy(scopes, credential.Scopes[:at])
		for _, remaining := range credential.Scopes[at+1:] {
			if slices.Contains(mintDefaultScopes, remaining) && credential.Holds(remaining) {
				scopes = append(scopes, remaining)
			}
		}
		return scopes
	}
	return credential.Scopes
}

// revokeAgentToken is DELETE /api/v1/me/agent-tokens/{id}: it revokes one of the caller's tokens,
// whichever table keeps it, in one statement. A token already revoked keeps the time it was first
// revoked, so a repeat answers 204 as the first did. Once the statement commits, the token's next
// request is refused 401 TOKEN_REVOKED, since personalTokenActor reads the token's row on each
// request.
func (s *server) revokeAgentToken(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	if !requireUUIDPath(w, r, "token", apicode.TokenIDInput) {
		return
	}
	revoked, err := s.revokeAgentTokenOf(r.Context(), r.PathValue("id"), actor.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !revoked {
		writeError(w, r, apicode.NotFound, "not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// revokeAgentTokenOf marks the token id names revoked, where owner holds it, and reports whether
// owner holds it at all. A token revoked already keeps its first revoked_at and still counts as
// held. The update runs in a transaction of the shared pool, so a keyed DELETE of /api/v2 marks its
// key committed with it (markRequestKeyCommitted).
func (s *server) revokeAgentTokenOf(ctx context.Context, id, owner string) (bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var revoked int
	if err := tx.QueryRow(ctx, `
		with writing as (
			update agent_tokens
			set revoked_at = coalesce(revoked_at, now())
			where id = $1 and owner = $2
			returning id
		), reading as (
			update agent_read_tokens
			set revoked_at = coalesce(revoked_at, now())
			where id = $1 and owner = $2
			returning id
		)
		select (select count(*) from writing) + (select count(*) from reading)
	`, id, owner).Scan(&revoked); err != nil {
		return false, fmt.Errorf("revoke agent token: %w", err)
	}
	if revoked == 0 {
		return false, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("revoke agent token: %w", err)
	}
	return true, nil
}

// personalTokenActor resolves a personal token: it looks the token's hash up in agent_tokens and
// agent_read_tokens in one query, and answers the zero actor for a token neither table holds. A
// row of agent_read_tokens is a read-only credential (model.Credential.ReadOnly), which the
// read-only gate holds to the read class. Both kinds act as their owner and retain only supported
// live scopes: never the read marker, the storage-compatibility word or an unknown word. A token's
// use is written to its own row at most once a minute, so a busy agent costs its row one write a
// minute rather than one a request.
func (s *server) personalTokenActor(ctx context.Context, plaintext string) (model.Actor, error) {
	hash := sha256.Sum256([]byte(plaintext))
	var id, name, owner string
	var scopes []string
	var revokedAt *time.Time
	var readOnly bool
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select id::text, name, owner, scopes, revoked_at, false
		from agent_tokens
		where token_hash = $1
		union all
		select id::text, name, owner, scopes, revoked_at, true
		from agent_read_tokens
		where token_hash = $1
	`, hash[:]).Scan(&id, &name, &owner, &scopes, &revokedAt, &readOnly)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Actor{}, nil
	}
	if err != nil {
		return model.Actor{}, fmt.Errorf("look up agent token: %w", err)
	}
	if revokedAt != nil {
		return model.Actor{}, errorf(apicode.TokenRevoked, "agent token has been revoked")
	}
	// Each statement names its table in its own text (agentTokenUse).
	recordUse := `update agent_tokens ` + agentTokenUse
	if readOnly {
		recordUse = `update agent_read_tokens ` + agentTokenUse
	}
	if _, err := s.deps.Store.Pool.Exec(ctx, recordUse, hash[:]); err != nil {
		return model.Actor{}, fmt.Errorf("record agent token use: %w", err)
	}
	// The token's own row says what it may do, and it names the credential that acted: the
	// person's token, not the person at a browser.
	credential := &model.Credential{
		ActsAsPerson: true,
		Scopes:       filterTokenScopes(scopes, false),
		TokenID:      id,
		TokenName:    name,
		ReadOnly:     readOnly,
	}
	return model.Actor{
		Kind:       "session",
		Owner:      &owner,
		Credential: credential,
	}, nil
}

func newAgentToken() (string, [sha256.Size]byte, error) {
	var randomBytes [32]byte
	if _, err := rand.Read(randomBytes[:]); err != nil {
		return "", [sha256.Size]byte{}, fmt.Errorf("generate agent token: %w", err)
	}
	plaintext := PersonalAgentTokenPrefix + base64.RawURLEncoding.EncodeToString(randomBytes[:])
	return plaintext, sha256.Sum256([]byte(plaintext)), nil
}

// rowScanner is the one method a pgx.Row and a pgx.Rows share, so one scan function reads a row
// from either.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanAgentToken(row rowScanner) (model.AgentToken, error) {
	var token model.AgentToken
	if err := row.Scan(&token.ID, &token.Name, &token.Prefix, &token.Scopes, &token.CreatedAt, &token.LastUsedAt, &token.RevokedAt); err != nil {
		return model.AgentToken{}, fmt.Errorf("scan agent token: %w", err)
	}
	token.Scopes = filterTokenScopes(token.Scopes, true)
	return token, nil
}
