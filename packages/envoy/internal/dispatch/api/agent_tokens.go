package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const agentTokenPrefixLength = 8

// PersonalAgentTokenPrefix identifies a personal agent token in its plaintext form.
const PersonalAgentTokenPrefix = "dsp_"

// A person's personal tokens are kept in two tables. agent_tokens holds every token that may
// write. agent_read_tokens holds every read-only token: one that holds read (model.ScopeRead),
// alone or beside person. Dispatch admits it on the read class and on caller-introspection
// routes (refuseLimitedToken). A build before read-only tokens looks a bearer up in agent_tokens
// alone, so it finds no read-only token and answers it 401, rather than read its scopes and let
// it write (migration 20261120023712_agent_read_tokens). Both tables carry the same columns but
// the token's list of projects, which agent_tokens alone holds: a read-only token lists none
// (tokenProjects). agentTokenColumns and agentReadTokenColumns are what every statement here
// answers of a row of each, as scanAgentToken reads it.
const (
	agentTokenColumns     = `id::text, name, prefix, scopes, projects, created_at, last_used_at, revoked_at, expires_at`
	agentReadTokenColumns = `id::text, name, prefix, scopes, '{}'::text[], created_at, last_used_at, revoked_at, expires_at`
)

// These expressions merge grants for reads only. Inserts and rewrites of the scopes column
// never name force-start, so a server of the previous release cannot drop or copy its grant.
const agentTokenGrantedScopes = `scopes || array(
	select scope from explicit_scope_grants where token_id = agent_tokens.id order by scope
)`

var agentTokenGrantedColumns = strings.Replace(agentTokenColumns, "scopes", agentTokenGrantedScopes, 1)

// Each statement of the mint and of a token's last use names its table in its own text, so the
// census of item-row writers (the code-rule analyzer itemwriters) reads the table it writes, and
// takes what follows the table from one of these. A read-only token's mint takes no list, so each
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
//     past its expiry (lookUpPersonalToken).
const (
	agentTokenInsert = `(owner, name, token_hash, prefix, scopes, projects)
		values ($1, $2, $3, $4, $5, $6)
		returning ` + agentTokenColumns
	agentTokenInsertNamingExpiry = `(owner, name, token_hash, prefix, scopes, projects, expires_at)
		select $1::text, $2::text, $3::bytea, $4::text, $5::text[], $6::text[], $7::timestamptz
		where $7::timestamptz > now() and $7::timestamptz <= now() + interval '366 days'
		returning ` + agentTokenColumns
	agentReadTokenInsert = `(owner, name, token_hash, prefix, scopes)
		values ($1, $2, $3, $4, $5)
		returning ` + agentReadTokenColumns
	agentReadTokenInsertNamingExpiry = `(owner, name, token_hash, prefix, scopes, expires_at)
		select $1::text, $2::text, $3::bytea, $4::text, $5::text[], $6::timestamptz
		where $6::timestamptz > now() and $6::timestamptz <= now() + interval '366 days'
		returning ` + agentReadTokenColumns
	agentTokenUse = `set last_used_at = now()
		where token_hash = $1
		  and revoked_at is null
		  and expires_at > now()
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
		select `+agentTokenGrantedColumns+`
		from agent_tokens
		where owner = $1
		union all
		select `+agentReadTokenColumns+`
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
	// Scopes is the complete requested set, including explicit grants. Omitting it takes the
	// caller's defaults, excluding p0, issue-create and force-start. Read may accompany only person.
	Scopes *[]string `json:"scopes" enum:"person,approve,p0,issue-create,force-start,read"`
	// Projects is the projects the new token lists, each one the request's credential sees
	// (tokenProjects). Omitted, null and an empty array alike list none; a restricted member's
	// token lists at least one, and a read-only token lists none.
	Projects []string `json:"projects"`
	// ExpiresAt is the moment the new token stops working, an RFC 3339 time after the database's
	// now and at most 366 days after it. A body that names none, or null, gets 90 days after the
	// mint, the column's default (agentTokenInsert).
	ExpiresAt *time.Time `json:"expires_at"`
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
// its body. An expires_at that is not after the database's now, or that is more than 366 days
// after it, is 400 AGENT_TOKEN_INPUT, and nothing is minted; the insert's own statement judges it
// (agentTokenInsertNamingExpiry).
func (s *server) createAgentTokenFrom(w http.ResponseWriter, r *http.Request, actor model.Actor, input createAgentTokenInput) {
	// Stored with line feeds alone (pmdoc.LineFeeds), as every text a write stores is.
	input.Name = strings.TrimSpace(pmdoc.LineFeeds(input.Name))
	if input.Name == "" {
		writeError(w, r, apicode.AgentTokenInput, "name is required")
		return
	}
	resolve := s.optionalActor
	if input.Scopes != nil && slices.Contains(*input.Scopes, model.ScopeForceStart) {
		resolve = s.callerWithScopes
	}
	caller, _, err := resolve(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	scopes, ok := tokenScopes(w, r, input.Scopes, caller.Credential, false)
	if !ok {
		return
	}
	readOnly := slices.Contains(scopes, model.ScopeRead)
	projects, ok := s.tokenProjects(w, r, input.Projects, readOnly)
	if !ok {
		return
	}
	// Each statement names its table in its own text (agentTokenInsert), a read-only token's takes
	// no list, and one that names an expiry holds it to its bounds (agentTokenInsertNamingExpiry).
	var insert string
	switch {
	case readOnly && input.ExpiresAt != nil:
		insert = `insert into agent_read_tokens ` + agentReadTokenInsertNamingExpiry
	case readOnly:
		insert = `insert into agent_read_tokens ` + agentReadTokenInsert
	case input.ExpiresAt != nil:
		insert = `insert into agent_tokens ` + agentTokenInsertNamingExpiry
	default:
		insert = `insert into agent_tokens ` + agentTokenInsert
	}

	plaintext, hash := newAgentToken()
	prefix := plaintext[len(PersonalAgentTokenPrefix) : len(PersonalAgentTokenPrefix)+agentTokenPrefixLength]
	arguments := []any{actor.ID, input.Name, hash[:], prefix, withoutForceStart(scopes)}
	if !readOnly {
		arguments = append(arguments, projects)
	}
	if input.ExpiresAt != nil {
		arguments = append(arguments, *input.ExpiresAt)
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	token, err := scanAgentToken(tx.QueryRow(r.Context(), insert, arguments...))
	if input.ExpiresAt != nil && errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.AgentTokenInput, fmt.Sprintf(
			"expires_at %s is not after now, or is more than 366 days after it: a token expires after its mint, and at most 366 days after it",
			input.ExpiresAt.UTC().Format(time.RFC3339Nano)))
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("create agent token: %w", err))
		return
	}
	if slices.Contains(scopes, model.ScopeForceStart) {
		if err := setTokenForceStart(r.Context(), tx, token.ID, actor.ID, true); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	token.Scopes = scopes
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("create agent token: %w", err))
		return
	}
	WriteJSON(w, http.StatusCreated, createAgentTokenResponse{AgentToken: token, Token: plaintext})
}

// updateAgentTokenScopesInput is the body of the /api/v1 and /api/v2 token PATCHes.
// No token changes to or from read only.
type updateAgentTokenScopesInput struct {
	Scopes *[]string `json:"scopes" required:"true" enum:"person,approve,p0,issue-create,force-start"`
}

// updateAgentTokenScopes is PATCH /api/v1/me/agent-tokens/{id}: the whole set one of the
// caller's own tokens is to hold, with the mint's refusals. Its answer holds no plaintext — the
// token's secret was shown once, at the mint — so its key keeps that answer, which is why it is
// not in answerHoldsSecret (request_keys.go). The update runs in a transaction of the shared
// pool, as every keyed write does: the commit step marks the request's key committed with the
// write itself (markRequestKeyCommitted).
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
// /api/v2/me/agent-tokens/{id} once each has read its body. It writes the scopes alone, so the
// token keeps its expires_at: a change of scopes never extends a token. A token of another
// person's, or none, is 404 NOT_FOUND; the /api/v2 route has answered its own 404 for one already.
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
	// Resolve before locking the target: the caller may present that very token.
	resolve := s.optionalActor
	if slices.Contains(*input.Scopes, model.ScopeForceStart) {
		resolve = s.callerWithScopes
	}
	caller, _, err := resolve(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	retainedForceStart := false
	if slices.Contains(*input.Scopes, model.ScopeForceStart) {
		retainedForceStart, err = lockRetainedTokenForceStart(r.Context(), tx, r.PathValue("id"), actor.ID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	scopes, ok := tokenScopes(w, r, input.Scopes, caller.Credential, retainedForceStart)
	if !ok {
		return
	}
	token, err := scanAgentToken(tx.QueryRow(r.Context(), `
		update agent_tokens
		set scopes = $3
		where id = $1 and owner = $2
		returning `+agentTokenColumns, r.PathValue("id"), actor.ID, withoutForceStart(scopes)))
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
	// Retaining a locked grant neither delegates it again nor inserts a replacement. In
	// particular, an unscoped caller cannot recreate a grant a concurrent revocation removed.
	if !retainedForceStart {
		if err := setTokenForceStart(r.Context(), tx, token.ID, actor.ID, slices.Contains(scopes, model.ScopeForceStart)); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	token.Scopes = scopes
	// The token's entry goes once the change commits, so this process's next request on the token
	// acts under the new scopes. A commit that failed may have landed all the same, and a drop
	// costs only a read, so it goes then too.
	err = tx.Commit(r.Context())
	s.deps.IdentityCache.ForgetToken(token.ID)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("update agent token scopes: %w", err))
		return
	}
	WriteJSON(w, http.StatusOK, token)
}

// lockRetainedTokenForceStart locks an owned token before its grant, as revocation does.
// A grant read FOR UPDATE cannot disappear before this transaction ends. If a revocation
// committed first, PostgreSQL rechecks the row and answers no grant instead of stale authority.
func lockRetainedTokenForceStart(ctx context.Context, tx pgx.Tx, id, owner string) (bool, error) {
	var held string
	err := tx.QueryRow(ctx, `select id::text from agent_tokens where id = $1 and owner = $2 for update`, id, owner).Scan(&held)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock the token retaining force-start: %w", err)
	}
	err = tx.QueryRow(ctx, `
		select scope from explicit_scope_grants where token_id = $1 and scope = $2 for update
	`, id, model.ScopeForceStart).Scan(&held)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock the token's retained force-start grant: %w", err)
	}
	return true, nil
}

// tokenWords is the supported vocabulary for a personal token, including read and explicit grants.
var tokenWords = append(slices.Clip(model.Scopes), model.ScopeRead)

// tokenScopes checks the requested set against the request's current credential, never the act
// recorded for attribution: a browser's nil act is not permission to delegate an explicit grant.
// Only a scope edit retaining a grant locked by lockRetainedTokenForceStart may keep force-start
// without the caller holding it. It must leave that grant untouched, never insert it again.
func tokenScopes(w http.ResponseWriter, r *http.Request, requested *[]string, credential *model.Credential, retainedForceStart bool) ([]string, bool) {
	if requested == nil {
		return callerScopes(credential), true
	}
	// At most the words this deployment knows, whatever the body holds: an unknown word is
	// refused and a repeat is folded, so a long array buys no room.
	scopes := make([]string, 0, len(tokenWords))
	for _, scope := range *requested {
		if !slices.Contains(tokenWords, scope) {
			writeError(w, r, apicode.TokenScopesInput, fmt.Sprintf(
				"%q is no scope this deployment knows; the scopes are %s",
				scope, strings.Join(tokenWords, ", ")))
			return nil, false
		}
		if scope != model.ScopeRead && !(scope == model.ScopeForceStart && retainedForceStart) && !credential.Holds(scope) {
			refuseMissingScope(w, r, scope, fmt.Sprintf(
				"this request's credential does not hold the %s scope, so it cannot give it to a token", scope))
			return nil, false
		}
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	if slices.Contains(scopes, model.ScopeApprove) && !slices.Contains(scopes, model.ScopePerson) {
		writeError(w, r, apicode.TokenScopesInput, fmt.Sprintf(
			"a token holding %s holds %s too: settling what a person settles needs a credential that acts as that person",
			model.ScopeApprove, model.ScopePerson))
		return nil, false
	}
	if slices.Contains(scopes, model.ScopeRead) &&
		(slices.Contains(scopes, model.ScopeApprove) || slices.Contains(scopes, model.ScopeP0) ||
			slices.Contains(scopes, model.ScopeIssueCreate) || slices.Contains(scopes, model.ScopeForceStart)) {
		writeError(w, r, apicode.TokenScopesInput, fmt.Sprintf(
			"a token holding %s holds it alone or beside %s, never beside %s, %s, %s or %s: those scopes permit writes",
			model.ScopeRead, model.ScopePerson, model.ScopeApprove, model.ScopeP0, model.ScopeIssueCreate, model.ScopeForceStart))
		return nil, false
	}
	return scopes, true
}

// withoutForceStart is the stored scopes column. Explicit grants belong only in their own table.
// Return the original slice when no grant is present.
func withoutForceStart(scopes []string) []string {
	if !slices.Contains(scopes, model.ScopeForceStart) {
		return scopes
	}
	return slices.DeleteFunc(slices.Clone(scopes), func(scope string) bool { return scope == model.ScopeForceStart })
}

// mintDefaultScopes is the ordinary browser mint's immutable default, independent of vocabulary.
var mintDefaultScopes = []string{model.ScopePerson, model.ScopeApprove}

// callerScopes is a new token's default: its maker's ordinary scopes, never p0, issue-create or
// force-start. Each requires an explicit choice on every mint, even when the maker holds it.
func callerScopes(credential *model.Credential) []string {
	if credential == personCredential {
		return mintDefaultScopes
	}
	scopes := credential.Scopes
	if !slices.ContainsFunc(scopes, notByDefault) {
		return scopes
	}
	return slices.DeleteFunc(slices.Clone(scopes), notByDefault)
}

// notByDefault reports a scope a token gets only where its mint or edit names it.
func notByDefault(scope string) bool {
	return scope == model.ScopeP0 || scope == model.ScopeIssueCreate || scope == model.ScopeForceStart
}

// setTokenForceStart changes only the explicit grant. A repeated grant preserves its original
// giver and time. The caller has already checked delegation against the current credential.
func setTokenForceStart(ctx context.Context, tx pgx.Tx, id, giver string, granted bool) error {
	var err error
	if granted {
		_, err = tx.Exec(ctx, `
			insert into explicit_scope_grants (token_id, scope, granted_by)
			values ($1, $2, $3)
			on conflict (token_id, scope) where token_id is not null do nothing
		`, id, model.ScopeForceStart, model.CanonicalLogin(giver))
	} else {
		_, err = tx.Exec(ctx, `delete from explicit_scope_grants where token_id = $1 and scope = $2`, id, model.ScopeForceStart)
	}
	if err != nil {
		return fmt.Errorf("set the token's force-start grant: %w", err)
	}
	return nil
}

// maxTokenProjects is the most projects a personal token lists, the bound agent_tokens.projects'
// own check holds the column to.
const maxTokenProjects = 16

// tokenProjects is the list a mint gives a token: the projects requested names, sorted and each
// named once, and [] for none. It writes its own refusal and answers false for a list the token
// may not hold, judged against what the request's own credential sees (callerViewer), so a token
// never lists a project its maker could not read: a list of more than maxTokenProjects, or one
// naming a project the credential does not see, which is answered as one no project holds, 400
// TOKEN_PROJECTS_INPUT; any list on a read-only token, whose table keeps none, 400
// TOKEN_PROJECTS_INPUT; and no list from a restricted member, 400 PROJECTS_REQUIRED, since such a
// token reads only the projects it lists (access.CredentialCovers).
func (s *server) tokenProjects(w http.ResponseWriter, r *http.Request, requested []string, readOnly bool) ([]string, bool) {
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	projects := slices.Compact(slices.Sorted(slices.Values(requested)))
	if projects == nil {
		// Never nil: agent_tokens.projects holds an empty array for a token that lists none.
		projects = []string{}
	}
	switch {
	case len(projects) == 0 && viewer.Restricted:
		writeError(w, r, apicode.ProjectsRequired,
			"a restricted member's token lists the projects it works in, and reads those alone: name them in projects")
		return nil, false
	case len(projects) > 0 && readOnly:
		writeError(w, r, apicode.TokenProjectsInput,
			"a read-only token lists no projects: mint a token without read to list them")
		return nil, false
	case len(projects) > maxTokenProjects:
		writeError(w, r, apicode.TokenProjectsInput, fmt.Sprintf("a token lists at most %d projects", maxTokenProjects))
		return nil, false
	}
	for _, key := range projects {
		if !viewerReads(viewer, key) {
			writeError(w, r, apicode.TokenProjectsInput, fmt.Sprintf("%q is no project this request's credential sees", key))
			return nil, false
		}
	}
	return projects, true
}

// revokeAgentToken is DELETE /api/v1/me/agent-tokens/{id}: it revokes one of the caller's tokens,
// whichever table keeps it, in one statement. A token already revoked keeps the time it was first
// revoked, so a repeat answers 204 as the first did. Once the statement commits, this process
// drops the token from its identity cache (identity.Cache.ForgetToken, in revokeAgentTokenOf), so
// the token's next request here is refused 401 TOKEN_REVOKED. Every other process refuses the
// token's requests and closes its sockets once its own entry ends, at most
// identity.IdentityCacheTTL (five seconds) from the read that made it, and the socket's next
// check (Deps.CredentialCheck, one second) after that.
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
// key committed with it (markRequestKeyCommitted). Once the revoke commits it drops the token's
// entry from the process's identity cache, so this process refuses the token at its next request;
// another process refuses it once its own entry ends.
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
	if _, err := tx.Exec(ctx, `
		delete from explicit_scope_grants
		where token_id = $1 and exists (select 1 from agent_tokens where id = $1 and owner = $2)
	`, id, owner); err != nil {
		return false, fmt.Errorf("remove revoked token grants: %w", err)
	}
	err = tx.Commit(ctx)
	// A commit that failed may have landed all the same, and a drop costs only a read.
	s.deps.IdentityCache.ForgetToken(id)
	if err != nil {
		return false, fmt.Errorf("revoke agent token: %w", err)
	}
	return true, nil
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
func (s *server) personalTokenActor(ctx context.Context, plaintext string) (model.Actor, error) {
	hash := sha256.Sum256([]byte(plaintext))
	token, held := s.deps.IdentityCache.Token(hash)
	if !held {
		var found bool
		var err error
		if token, found, err = s.deps.IdentityCache.JoinToken(ctx, hash, s.lookUpPersonalToken); err != nil || !found {
			return model.Actor{}, err
		}
	}
	if token.Revoked {
		return model.Actor{}, errorf(apicode.TokenRevoked, "agent token has been revoked")
	}
	if token.Expired || s.deps.IdentityCache.Reached(token.ExpiresBy) {
		return model.Actor{}, errorf(apicode.TokenExpired,
			"agent token expired at %s; its owner mints a new one in Settings", token.ExpiresAt.Format(time.RFC3339Nano))
	}
	// The token's own row says what it may do, and it names the credential that acted: the
	// person's token, not the person at a browser. Its expiry rides on the credential to every
	// answer the request gets (nameTokenExpiry). The scopes and the list are the cache entry's,
	// which no reader of a credential writes to.
	owner := token.Owner
	return model.Actor{
		Kind:  "session",
		Owner: &owner,
		Credential: &model.Credential{
			Scopes: token.Scopes, TokenID: token.ID, TokenName: token.Name, TokenExpiresAt: token.ExpiresAt, ReadOnly: token.ReadOnly,
			Projects: token.Projects,
		},
	}, nil
}

// lookUpPersonalToken reads the token whose SHA-256 is hash from agent_tokens and
// agent_read_tokens in one statement, and keeps the answer in the process's identity cache from
// read, the moment its join began (identity.Cache.JoinToken); found is false for a token neither
// table holds, which is not kept, so random bearers cannot fill the cache. The database judges the
// expiry and answers the time left to it, so two processes on hosts whose clocks differ refuse a
// token from the same moment, and a kept answer never outlives it: a live token's entry stands for
// that time, cut to identity.IdentityCacheTTL. A revoked or expired token's stands
// IdentityCacheTTL, since neither changes back.
//
// The statement also says whether the token's use is due: none written yet, or the last more than a
// minute ago. Only then does the process write it (agentTokenUse), before it keeps the answer, so a
// busy agent costs its row one write a minute rather than one a request, and each refill of the
// entry reads last_used_at again, which keeps that bound across refills; a burst of first requests,
// which share one lookup, writes it once.
func (s *server) lookUpPersonalToken(ctx context.Context, hash [sha256.Size]byte, read identity.Read) (identity.KeptToken, bool, error) {
	var token identity.KeptToken
	var left time.Duration
	var useDue bool
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select id::text, name, owner, `+agentTokenGrantedScopes+`, projects, revoked_at is not null, expires_at, expires_at - now(),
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
	token.ExpiresBy = read.After(left)
	if token.ReadOnly {
		token.Scopes = slices.DeleteFunc(token.Scopes, func(scope string) bool { return scope == model.ScopeRead })
	}
	stands := identity.IdentityCacheTTL
	if !token.Revoked && !token.Expired {
		stands = left
		if useDue {
			// Each statement names its table in its own text (agentTokenUse).
			recordUse := `update agent_tokens ` + agentTokenUse
			if token.ReadOnly {
				recordUse = `update agent_read_tokens ` + agentTokenUse
			}
			if _, err := s.deps.Store.Pool.Exec(ctx, recordUse, hash[:]); err != nil {
				return identity.KeptToken{}, false, fmt.Errorf("record agent token use: %w", err)
			}
		}
	}
	s.deps.IdentityCache.KeepToken(hash, token, read, stands)
	return token, true, nil
}

// tokenExpiresHeader names, on each answer to a request a personal token makes, that token's
// expires_at as an RFC 3339 time in UTC with every fractional digit it has: the text the token
// lists answer for it (model.AgentToken.ExpiresAt). It is GitHub's answer,
// GitHub-Authentication-Token-Expiration, which a script reads to warn as the date nears: the
// holder learns when its token stops working from any answer, with no call of its own, and the
// dispatch command warns in the token's last 7 days (packages/envoy-client). No answer to any
// other credential carries it.
const tokenExpiresHeader = "Dispatch-Token-Expires"

// nameTokenExpiry sets tokenExpiresHeader on w where the caller r carries resolved to a personal
// token (model.Credential.TokenExpiresAt), and sets nothing for every other request: one that
// presents no personal token, and one whose token did not resolve (revoked, expired or unknown),
// for which resolvedCredential answers nil. The limited-token gate calls it once it has resolved
// the caller and before it answers anything (refuseLimitedToken), so a refusal by the gate or by
// any layer behind it carries the header as a success does.
func nameTokenExpiry(w http.ResponseWriter, r *http.Request) {
	if credential := resolvedCredential(r.Context()); credential != nil && !credential.TokenExpiresAt.IsZero() {
		w.Header().Set(tokenExpiresHeader, credential.TokenExpiresAt.Format(time.RFC3339Nano))
	}
}

func newAgentToken() (string, [sha256.Size]byte) {
	// 32 bytes are 256 bits, and dsp_ with the 43 characters they encode to is the form every
	// reader holds: the prefix slice of createAgentTokenFrom, the redaction patterns and the
	// agent_read_tokens migration.
	plaintext := auth.RandomToken(PersonalAgentTokenPrefix, 32)
	return plaintext, sha256.Sum256([]byte(plaintext))
}

// rowScanner is the one method a pgx.Row and a pgx.Rows share, so one scan function reads a row
// from either.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanAgentToken(row rowScanner) (model.AgentToken, error) {
	var token model.AgentToken
	if err := row.Scan(&token.ID, &token.Name, &token.Prefix, &token.Scopes, &token.Projects, &token.CreatedAt, &token.LastUsedAt, &token.RevokedAt, &token.ExpiresAt); err != nil {
		return model.AgentToken{}, fmt.Errorf("scan agent token: %w", err)
	}
	return token, nil
}
