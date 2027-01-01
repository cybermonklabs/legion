package access

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	agentTokenColumns     = `id::text, name, prefix, scopes, projects, created_at, last_used_at, revoked_at, revoked_by, expires_at`
	agentReadTokenColumns = `id::text, name, prefix, scopes, '{}'::text[], created_at, last_used_at, revoked_at, revoked_by, expires_at`
)

// Each statement of the mint names its table in its own text and takes what follows the table from
// one of these. A read-only token's mint takes no list, so each table has its own:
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
)

type agentTokenReach struct {
	every bool
	own   string
	sees  []string
}

func (s *Server) agentTokenReachOf(r *http.Request) (agentTokenReach, error) {
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		return agentTokenReach{}, core.ErrNoAdmittedCaller
	}
	if caller.Kind == "user" && caller.Act == nil {
		return agentTokenReach{every: true}, nil
	}
	viewer, err := s.CallerViewer(r)
	if err != nil {
		return agentTokenReach{}, err
	}
	return agentTokenReach{every: access.SeesEveryRow(viewer), own: caller.Credential.TokenID, sees: viewer.Sees}, nil
}

func agentTokenInReach(every, own, sees string) string {
	return `(` + every + `::boolean or id::text = ` + own + `::text or projects <@ ` + sees + `::text[])`
}

func (s *Server) requireAgentToken(w http.ResponseWriter, r *http.Request, owner string, missing error) (agentTokenReach, bool) {
	reach, err := s.agentTokenReachOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return reach, false
	}
	held, id := false, r.PathValue("id")
	if _, err := uuid.Parse(id); err == nil {
		stop := core.AuthTimeOf(r.Context()).Span()
		err := store.AsOwnerIn(r.Context(), s.Deps.Store.Pool, store.OwnerManagesPersonalTokens, func(q store.Queryer) error {
			return q.QueryRow(r.Context(), `select exists (
				select 1 from agent_tokens where id = $1 and owner = $2 and `+agentTokenInReach("$3", "$4", "$5")+`
				union all
				select 1 from agent_read_tokens where id = $1 and owner = $2
			)`, id, owner, reach.every, reach.own, reach.sees).Scan(&held)
		})
		stop()
		if err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("read whether the agent token exists: %w", err))
			return reach, false
		}
	}
	if !held {
		s.WriteHandlerError(w, r, missing)
	}
	return reach, held
}

func (s *Server) authorizeStoredAgentToken(w http.ResponseWriter, r *http.Request, missing error) bool {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return false
	}
	_, held := s.requireAgentToken(w, r, actor.ID, missing)
	return held
}

func (s *Server) authorizeStoredAgentTokenV1(w http.ResponseWriter, r *http.Request, _ []byte) bool {
	return s.authorizeStoredAgentToken(w, r, core.Errorf(apicode.NotFound, "not found"))
}

// listAgentTokens is GET /api/v1/me/agent-tokens: the caller's tokens of both tables that the
// request reaches (agentTokenReach), newest first, each with the scopes it holds, so a read-only
// token is listed holding read.
func (s *Server) listAgentTokens(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	tokens, err := s.agentTokensOf(r, actor.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, tokens)
}

// agentTokensOf is every personal agent token of owner's that the request reaches, newest first, the
// revoked ones among them with their revoked_at: what GET /api/v1/me/agent-tokens answers whole and
// GET /api/v2/me/agent-tokens pages.
func (s *Server) agentTokensOf(r *http.Request, owner string) ([]model.AgentToken, error) {
	reach, err := s.agentTokenReachOf(r)
	if err != nil {
		return nil, err
	}
	ctx, tokens := r.Context(), []model.AgentToken{}
	err = store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerManagesPersonalTokens, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `
			select `+agentTokenColumns+`
			from agent_tokens
			where owner = $1 and `+agentTokenInReach("$2", "$3", "$4")+`
			union all
			select `+agentReadTokenColumns+`
			from agent_read_tokens
			where owner = $1
			order by created_at desc
		`, owner, reach.every, reach.own, reach.sees)
		if err != nil {
			return err
		}
		tokens, err = pgx.AppendRows(tokens, rows, func(row pgx.CollectableRow) (model.AgentToken, error) {
			return scanAgentToken(row)
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list agent tokens: %w", err)
	}
	return tokens, nil
}

// createAgentTokenInput is the body of POST /api/v1/me/agent-tokens and of POST
// /api/v2/me/agent-tokens (createAgentTokenV2).
type createAgentTokenInput struct {
	Name string `json:"name" required:"true"`
	// Scopes is the set the new token holds. A body that names none at all leaves it to the
	// caller's mintable set without the explicit-only scopes (callerScopes), which is why the field
	// is a pointer: an empty array is a token that holds nothing, and that is a different request
	// from one that asks for the default. A token holds p0, settings or issue-create only where its
	// body names it and its maker holds it. A set that holds read is a read-only token's: read
	// alone, or read beside person, never beside approve, p0, settings or issue-create.
	Scopes *[]string `json:"scopes" enum:"person,approve,p0,settings,issue-create,read"`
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
// plaintext is shown, so an Idempotency-Key never keeps it (keyedWrites, routeDecl.AnswerHoldsSecret): the
// insert commits in a transaction of its own, which marks the key committed, and a repeat under the
// key is 409 KEY_COMMITTED - the token was made and cannot be shown again - never a second token.
// A token whose set holds read is kept in agent_read_tokens, and every other in agent_tokens.
func (s *Server) createAgentToken(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input createAgentTokenInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.createAgentTokenFrom(w, r, actor, input)
}

// createAgentTokenFrom mints the token input asks for as actor and answers it, the plaintext with
// it: the work of POST /api/v1/me/agent-tokens and POST /api/v2/me/agent-tokens once each has read
// its body. An expires_at that is not after the database's now, or that is more than 366 days
// after it, is 400 AGENT_TOKEN_INPUT, and nothing is minted; the insert's own statement judges it
// (agentTokenInsertNamingExpiry). The mint holds its owner's row until it commits
// (holdTokenOwner), so no token of theirs outlives the removal of their registration.
func (s *Server) createAgentTokenFrom(w http.ResponseWriter, r *http.Request, actor model.Actor, input createAgentTokenInput) {
	input.Name = strings.TrimSpace(pmdoc.LineFeeds(input.Name))
	if input.Name == "" {
		core.WriteError(w, r, apicode.AgentTokenInput, "name is required")
		return
	}
	scopes, ok := tokenScopes(w, r, actor, input.Scopes)
	if !ok {
		return
	}
	readOnly := slices.Contains(scopes, model.ScopeRead)
	projects, ok := s.tokenProjects(w, r, input.Projects, readOnly)
	if !ok {
		return
	}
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
	arguments := []any{actor.ID, input.Name, hash[:], prefix, scopes}
	if !readOnly {
		arguments = append(arguments, projects)
	}
	if input.ExpiresAt != nil {
		arguments = append(arguments, *input.ExpiresAt)
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err := s.holdTokenOwner(r, tx, actor.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var token model.AgentToken
	err = store.AsOwner(r.Context(), tx, store.OwnerManagesPersonalTokens, func(tx pgx.Tx) (err error) {
		token, err = scanAgentToken(tx.QueryRow(r.Context(), insert, arguments...))
		return err
	})
	if input.ExpiresAt != nil && errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.AgentTokenInput, fmt.Sprintf(
			"expires_at %s is not after now, or is more than 366 days after it: a token expires after its mint, and at most 366 days after it",
			input.ExpiresAt.UTC().Format(time.RFC3339Nano)))
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("create agent token: %w", err))
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("create agent token: %w", err))
		return
	}
	core.WriteJSON(w, http.StatusCreated, core.CreateAgentTokenResponse{AgentToken: token, Token: plaintext})
}

// holdTokenOwner holds owner's people row for share, as a lock wait, until the mint's transaction
// ends, and then asks whether the request's credential still stands on that transaction
// (core.CredentialStandsOn). The removal of an outsider's full registration
// (access.RemoveRegistration) takes that row for update before it ends their sign-ins and revokes
// their tokens. A mint that holds the row first commits before the removal revokes, so the
// revocation reads its token. A mint that waits for the removal reads the credential the removal
// ended, and is refused as the commit-time check refuses a write (core.RefuseWrite). A transaction
// takes the row's lock after the person's passkey lock, and the mint takes no other lock after it.
func (s *Server) holdTokenOwner(r *http.Request, tx pgx.Tx, owner string) error {
	if err := store.ExecLockWait(r.Context(), tx, `select 1 from people where email = $1 for share`, owner); err != nil {
		return fmt.Errorf("hold the row of the token's owner: %w", err)
	}
	err := s.AskCredential(r, func() error { return s.CredentialStandsOn(r.Context(), tx, r) })
	if err == nil {
		return nil
	}
	if held := core.WriteCredentialOf(r.Context()); held != nil {
		return core.RefuseWrite(r.Context(), held, err)
	}
	return &core.WriteCredentialRefusal{Err: err}
}

// updateAgentTokenScopesInput is the body of the /api/v1 and /api/v2 token PATCHes.
// No token changes to or from read only.
type updateAgentTokenScopesInput struct {
	Scopes *[]string `json:"scopes" required:"true" enum:"person,approve,p0,settings,issue-create"`
}

// updateAgentTokenScopes is PATCH /api/v1/me/agent-tokens/{id}: the whole set one of the
// caller's own tokens is to hold, with the mint's refusals. Its answer holds no plaintext — the
// token's secret was shown once, at the mint — so its key keeps that answer, which is why its
// declaration states no AnswerHoldsSecret. The update runs in a transaction of the shared
// pool, as every keyed write does: the commit step marks the request's key committed with the
// write itself (markRequestKeyCommitted).
//
// No token changes to or from read only, so both are 400 TOKEN_SCOPES_INPUT: a set that holds
// read, since a token that writes never gains it, and any set for a read-only token, whose scopes
// never change at all. An agent holding a token keeps what it was given until the token is
// revoked; a person who wants it to read only, or to write, makes a new token.
func (s *Server) updateAgentTokenScopes(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	if !core.RequireUUIDPath(w, r, "token", apicode.TokenIDInput) {
		return
	}
	var input updateAgentTokenScopesInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reach, err := s.agentTokenReachOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.updateAgentTokenScopesFrom(w, r, actor, reach, input)
}

// updateAgentTokenScopesFrom gives the caller's token the path's {id} names the set input holds
// and answers the token: the work of PATCH /api/v1/me/agent-tokens/{id} and PATCH
// /api/v2/me/agent-tokens/{id} once each has read its body. It writes the scopes alone, so the
// token keeps its expires_at: a change of scopes never extends a token. A token of another
// person's, one out of the request's reach, or none, is 404 NOT_FOUND; the /api/v2 route has
// answered its own 404 for one already. A personal token that lists projects reaches those that
// list none too, and gives one no scope that it does not hold, or it would widen a token that its
// own limit does not bind: 400 PROJECTS_REQUIRED. The update's own statement holds that rule, so
// no other change comes between the scopes it judges and the write.
func (s *Server) updateAgentTokenScopesFrom(w http.ResponseWriter, r *http.Request, actor model.Actor, reach agentTokenReach, input updateAgentTokenScopesInput) {
	if input.Scopes == nil {
		core.WriteError(w, r, apicode.TokenScopesInput,
			"scopes is required: it is the whole set the token is to hold")
		return
	}
	if slices.Contains(*input.Scopes, model.ScopeRead) {
		core.WriteError(w, r, apicode.TokenScopesInput,
			"no token's scopes change to or from read: a token that writes never gains read, and a read-only token keeps the scopes it was made with. A person makes a new token for that, and revokes this one")
		return
	}
	scopes, ok := tokenScopes(w, r, actor, input.Scopes)
	if !ok {
		return
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	var token model.AgentToken
	err = store.AsOwner(r.Context(), tx, store.OwnerManagesPersonalTokens, func(tx pgx.Tx) (err error) {
		token, err = scanAgentToken(tx.QueryRow(r.Context(), `
			update agent_tokens
			set scopes = $3
			where id = $1 and owner = $2 and `+agentTokenInReach("$4", "$5", "$6")+`
				and (not $7::boolean or projects <> '{}' or $3::text[] <@ scopes)
			returning `+agentTokenColumns, r.PathValue("id"), actor.ID, scopes, reach.every, reach.own, reach.sees, credentialListsProjects(r)))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		var readOnly, listsNone bool
		stop := core.AuthTimeOf(r.Context()).Span()
		err := store.AsOwnerIn(r.Context(), tx, store.OwnerManagesPersonalTokens, func(q store.Queryer) error {
			return q.QueryRow(r.Context(), `
				select exists (select 1 from agent_read_tokens where id = $1 and owner = $2),
					exists (select 1 from agent_tokens where id = $1 and owner = $2 and `+agentTokenInReach("$3", "$4", "$5")+`)
			`, r.PathValue("id"), actor.ID, reach.every, reach.own, reach.sees).Scan(&readOnly, &listsNone)
		})
		stop()
		if err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("update agent token scopes: %w", err))
			return
		}
		if readOnly {
			core.WriteError(w, r, apicode.TokenScopesInput,
				"this token is read only, and a read-only token keeps the scopes it was made with. A person makes a new token for other scopes, and revokes this one")
			return
		}
		if listsNone {
			core.WriteError(w, r, apicode.ProjectsRequired,
				"this request's token lists projects, so it gives a token that lists none no scope that the other does not hold already")
			return
		}
		core.WriteError(w, r, apicode.NotFound, "not found")
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("update agent token scopes: %w", err))
		return
	}
	// The token's entry goes once the change commits, so this process's next request on the token
	// acts under the new scopes. A commit that failed may have landed all the same, and a drop
	// costs only a read, so it goes then too.
	err = tx.Commit(r.Context())
	s.Deps.IdentityCache.ForgetToken(token.ID)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("update agent token scopes: %w", err))
		return
	}
	core.WriteJSON(w, http.StatusOK, token)
}

// tokenWords is the set the personal token APIs accept, including the read-only marker.
var tokenWords = append(slices.Clip(model.Scopes), model.ScopeRead)

// tokenScopes is the set a mint or an edit gives a token: the one the body names, or, where it
// names none, the caller's default mintable set (callerScopes). It writes its own
// refusal and answers false for a set the token may not hold (400 TOKEN_SCOPES_INPUT) and for one
// the caller does not hold itself (403 OAUTH_SCOPE_REQUIRED): a credential gives a token only what
// it holds, or a token narrowed to one scope would mint itself a wide one. So a credential without
// p0 that names p0 is refused, also where the token it changes holds p0 already, since a change
// sends the token's whole set. read is the one word the caller need not hold, since it gives the
// token nothing: it narrows the token to reading. A read-only token holds read alone or beside
// person, never beside approve, p0, settings or issue-create, since those scopes permit writes.
// A scope named twice is stored once.
func tokenScopes(w http.ResponseWriter, r *http.Request, actor model.Actor, requested *[]string) ([]string, bool) {
	if requested == nil {
		return callerScopes(actor), true
	}
	// At most the words this deployment knows, whatever the body holds: an unknown word is
	// refused and a repeat is folded, so a long array buys no room.
	scopes := make([]string, 0, len(tokenWords))
	for _, scope := range *requested {
		if !slices.Contains(tokenWords, scope) {
			core.WriteError(w, r, apicode.TokenScopesInput, fmt.Sprintf(
				"%q is no scope this deployment knows; the scopes are %s, %s, %s, %s, %s and %s",
				scope, model.ScopePerson, model.ScopeApprove, model.ScopeP0, model.ScopeSettings, model.ScopeIssueCreate, model.ScopeRead))
			return nil, false
		}
		// Act is nil for a browser, whose person holds every scope, which is what Holds answers
		// for one; a token's act carries the set its own row names.
		if scope != model.ScopeRead && !actor.Act.Holds(scope) {
			core.RefuseMissingScope(w, r, scope, fmt.Sprintf(
				"this request's credential does not hold the %s scope, so it cannot give it to a token", scope))
			return nil, false
		}
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	if slices.Contains(scopes, model.ScopeApprove) && !slices.Contains(scopes, model.ScopePerson) {
		core.WriteError(w, r, apicode.TokenScopesInput, fmt.Sprintf(
			"a token holding %s holds %s too: settling what a person settles needs a credential that acts as that person",
			model.ScopeApprove, model.ScopePerson))
		return nil, false
	}
	if slices.Contains(scopes, model.ScopeRead) &&
		(slices.Contains(scopes, model.ScopeApprove) || slices.Contains(scopes, model.ScopeP0) ||
			slices.Contains(scopes, model.ScopeSettings) || slices.Contains(scopes, model.ScopeIssueCreate)) {
		core.WriteError(w, r, apicode.TokenScopesInput, fmt.Sprintf(
			"a token holding %s holds it alone or beside %s, never beside %s, %s, %s or %s: those scopes permit writes",
			model.ScopeRead, model.ScopePerson, model.ScopeApprove, model.ScopeP0, model.ScopeSettings, model.ScopeIssueCreate))
		return nil, false
	}
	return scopes, true
}

// defaultTokenScopes is scopes without the ones a mint must name (contracts.DispatchExplicitOnlyScopes:
// p0, settings and issue-create) and without any word the token APIs do not take (tokenWords). A
// set holding neither is shared without a copy.
func defaultTokenScopes(scopes []string) []string {
	excluded := func(scope string) bool {
		return slices.Contains(contracts.DispatchExplicitOnlyScopes, scope) || !slices.Contains(tokenWords, scope)
	}
	if !slices.ContainsFunc(scopes, excluded) {
		return scopes
	}
	return slices.DeleteFunc(slices.Clone(scopes), excluded)
}

// mintDefaultScopes is the set a mint that names no scopes gives when a browser makes it:
// person and approve. Every such mint shares this one slice, so none allocates; nothing writes it.
var mintDefaultScopes = defaultTokenScopes(model.Scopes)

// callerScopes is the default mintable set the caller holds. A browser shares mintDefaultScopes;
// a token uses the scopes actingPerson recorded on Act, without the explicit-only scopes.
func callerScopes(actor model.Actor) []string {
	if actor.Act == nil {
		return mintDefaultScopes
	}
	return defaultTokenScopes(actor.Act.Scopes)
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
// TOKEN_PROJECTS_INPUT; no list from a restricted member, 400 PROJECTS_REQUIRED, since such a
// token reads only the projects it lists (access.CredentialCovers); and no list from a personal
// token that lists projects itself and asks for a writing one, 400 PROJECTS_REQUIRED too, or a
// token kept to its projects would mint one that is not.
func (s *Server) tokenProjects(w http.ResponseWriter, r *http.Request, requested []string, readOnly bool) ([]string, bool) {
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	projects := slices.Compact(slices.Sorted(slices.Values(requested)))
	if projects == nil {
		// Never nil: agent_tokens.projects holds an empty array for a token that lists none.
		projects = []string{}
	}
	switch {
	case len(projects) == 0 && viewer.Restricted:
		core.WriteError(w, r, apicode.ProjectsRequired,
			"a restricted member's token lists the projects it works in, and reads those alone: name them in projects")
		return nil, false
	case len(projects) == 0 && !readOnly && credentialListsProjects(r):
		core.WriteError(w, r, apicode.ProjectsRequired,
			"this request's token lists projects, so a writing token that it makes lists projects too: name them in projects")
		return nil, false
	case len(projects) > 0 && readOnly:
		core.WriteError(w, r, apicode.TokenProjectsInput,
			"a read-only token lists no projects: mint a token without read to list them")
		return nil, false
	case len(projects) > maxTokenProjects:
		core.WriteError(w, r, apicode.TokenProjectsInput, fmt.Sprintf("a token lists at most %d projects", maxTokenProjects))
		return nil, false
	}
	for _, key := range projects {
		if !viewer.Reads(key) {
			core.WriteError(w, r, apicode.TokenProjectsInput, fmt.Sprintf("%q is no project this request's credential sees", key))
			return nil, false
		}
	}
	return projects, true
}

func credentialListsProjects(r *http.Request) bool {
	caller, _, _ := core.AdmittedCallerOf(r)
	return caller.Credential != nil && len(caller.Credential.Projects) > 0
}

// revokeAgentToken is DELETE /api/v1/me/agent-tokens/{id}: it revokes one of the caller's tokens,
// whichever table keeps it, in one statement. A token already revoked keeps the time it was first
// revoked, so a repeat answers 204 as the first did. Once the statement commits, this process
// drops the token from its identity cache (identity.Cache.ForgetToken, in revokeAgentTokenOf), so
// the token's next request here is refused 401 TOKEN_REVOKED. Every other process refuses the
// token's requests and closes its sockets once its own entry ends, at most
// identity.IdentityCacheTTL (five seconds) from the read that made it, and the socket's next
// check (Deps.CredentialCheck, one second) after that.
func (s *Server) revokeAgentToken(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	if !core.RequireUUIDPath(w, r, "token", apicode.TokenIDInput) {
		return
	}
	reach, err := s.agentTokenReachOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	revoked, err := s.revokeAgentTokenOf(r.Context(), store.OwnerManagesPersonalTokens, r.PathValue("id"), actor.ID, reach)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !revoked {
		core.WriteError(w, r, apicode.NotFound, "not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// revokeAgentTokenOf marks the token id names revoked by the person by, where it is in reach and rule
// lets that person end it, and reports whether that is so: store.OwnerManagesPersonalTokens a token of
// their own, store.OwnerRevokesAnyPersonalToken anybody's. A token revoked already keeps its first
// revoked_at and revoked_by and still counts as held. The update runs in a transaction of the shared
// pool, so a keyed DELETE of /api/v2 marks its key committed with it (markRequestKeyCommitted). Once
// the revoke commits it drops the token's entry from the process's identity cache, so this process
// refuses the token at its next request; another process refuses it once its own entry ends.
func (s *Server) revokeAgentTokenOf(ctx context.Context, rule store.OwnerRule, id, by string, reach agentTokenReach) (bool, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var revoked string
	err = store.AsOwner(ctx, tx, rule, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			with writing as (
				update agent_tokens
				set revoked_at = coalesce(revoked_at, now()),
				    revoked_by = case when revoked_at is null then $2 else revoked_by end
				where id = $1 and ($3::boolean or owner = $2) and `+agentTokenInReach("$4", "$5", "$6")+`
				returning id
			), reading as (
				update agent_read_tokens
				set revoked_at = coalesce(revoked_at, now()),
				    revoked_by = case when revoked_at is null then $2 else revoked_by end
				where id = $1 and ($3::boolean or owner = $2)
				returning id
			)
			select id::text from writing union all select id::text from reading
		`, id, by, rule == store.OwnerRevokesAnyPersonalToken, reach.every, reach.own, reach.sees).Scan(&revoked)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("revoke agent token: %w", err)
	}
	err = tx.Commit(ctx)
	// A commit that failed may have landed all the same, and a drop costs only a read.
	s.Deps.IdentityCache.ForgetToken(revoked)
	if err != nil {
		return false, fmt.Errorf("revoke agent token: %w", err)
	}
	return true, nil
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
	if err := row.Scan(&token.ID, &token.Name, &token.Prefix, &token.Scopes, &token.Projects, &token.CreatedAt, &token.LastUsedAt, &token.RevokedAt, &token.RevokedBy, &token.ExpiresAt); err != nil {
		return model.AgentToken{}, fmt.Errorf("scan agent token: %w", err)
	}
	return token, nil
}
