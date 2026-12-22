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
	"github.com/sjawhar/envoy/internal/fold"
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
	agentTokenColumns     = `id::text, name, prefix, scopes, projects, created_at, last_used_at, revoked_at`
	agentReadTokenColumns = `id::text, name, prefix, scopes, '{}'::text[], created_at, last_used_at, revoked_at`
)

// The mint and a token's last use each run one of two statements, one per table. Each names its
// table in its own text, so the census of item-row writers (the code-rule analyzer itemwriters)
// reads the table it writes, and takes what follows the table from one of these: agentTokenInsert
// and agentReadTokenInsert are the mint's columns, their values and the row it answers
// (createAgentTokenFrom), and agentTokenUse is a token's last use, written at most once a minute
// (personalTokenActor).
const (
	agentTokenInsert = `(owner, name, token_hash, prefix, scopes, projects)
		values ($1, $2, $3, $4, $5, $6)
		returning ` + agentTokenColumns
	agentReadTokenInsert = `(owner, name, token_hash, prefix, scopes)
		values ($1, $2, $3, $4, $5)
		returning ` + agentReadTokenColumns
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
	// Scopes is the set the new token holds. A body that names none at all leaves it to the
	// caller's mintable set but p0 and issue-create (callerScopes), which is why the field is a
	// pointer: an empty array holds nothing, unlike a request for the default. A token holds p0
	// or issue-create only where its body names it and its maker holds it. A set that holds read
	// is a read-only token's: read alone or beside person, never beside approve, p0 or issue-create.
	Scopes *[]string `json:"scopes" enum:"person,approve,p0,issue-create,read"`
	// Projects is the projects the new token lists, each one the request's credential sees
	// (tokenProjects). Omitted, null and an empty array alike list none; a restricted member's
	// token lists at least one, and a read-only token lists none.
	Projects []string `json:"projects"`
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
	scopes, ok := tokenScopes(w, r, actor, input.Scopes)
	if !ok {
		return
	}
	readOnly := slices.Contains(scopes, model.ScopeRead)
	projects, ok := s.tokenProjects(w, r, input.Projects, readOnly)
	if !ok {
		return
	}
	// Each statement names its table in its own text (agentTokenInsert); a read-only token's
	// takes no list.
	insert := `insert into agent_tokens ` + agentTokenInsert
	if readOnly {
		insert = `insert into agent_read_tokens ` + agentReadTokenInsert
	}

	plaintext, hash := newAgentToken()
	prefix := plaintext[len(PersonalAgentTokenPrefix) : len(PersonalAgentTokenPrefix)+agentTokenPrefixLength]
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err := s.checkPersonalTokenWrite(r, tx, actor.ID); err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	args := []any{actor.ID, input.Name, hash[:], prefix, scopes, projects}
	if readOnly {
		args = args[:5]
	}
	token, err := scanAgentToken(tx.QueryRow(r.Context(), insert, args...))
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

// A replacement sign-in takes the people row for update before it checks for
// earlier access. A token write takes it for share, so either the sign-in counts
// the new token or this write sees the sign-in's result. That result can be an
// ended browser session with no hold if the address had no earlier access.
func (s *server) checkPersonalTokenWrite(r *http.Request, tx pgx.Tx, person string) error {
	if s.deps.People == nil || !s.holdsPeople() {
		return nil
	}
	ctx := r.Context()
	membership, err := s.deps.People.LockForShare(ctx, tx, person)
	if err != nil {
		return fmt.Errorf("lock the people row of a token's owner: %w", err)
	}
	if cookie, ok := s.deps.Identity.(identity.CookieIdentity); ok {
		if presented, _ := s.credentialOf(r); presented == credentialSignIn {
			session, valid := auth.SessionFromRequest(r, cookie.SigningKey)
			if !valid || model.CanonicalLogin(session.Login) != person {
				return identity.ErrNoIdentity
			}
			var current bool
			if err := tx.QueryRow(ctx, `select exists (
				select 1 from user_sessions where login = $1 and generation = $2
			)`, session.Login, session.Generation).Scan(&current); err != nil {
				return fmt.Errorf("recheck the browser session of a token writer: %w", err)
			}
			if !current {
				return identity.ErrNoIdentity
			}
		}
	}
	if membership.Held && membership.HeldEarlierSub != "" {
		return heldRefusal(person, identity.Standing{Held: true, Rule: identity.RuleEarlierAccount})
	}
	return nil
}

// updateAgentTokenScopesInput is the body of the /api/v1 and /api/v2 token PATCHes.
// No token changes to or from read only.
type updateAgentTokenScopesInput struct {
	Scopes *[]string `json:"scopes" required:"true" enum:"person,approve,p0,issue-create"`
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
	scopes, ok := tokenScopes(w, r, actor, input.Scopes)
	if !ok {
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err := s.checkPersonalTokenWrite(r, tx, actor.ID); err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	token, err := scanAgentToken(tx.QueryRow(r.Context(), `
		update agent_tokens
		set scopes = $3
		where id = $1 and owner = $2
		returning `+agentTokenColumns, r.PathValue("id"), actor.ID, scopes))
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
// person, never beside approve, p0 or issue-create, since those scopes permit writes.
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
			writeError(w, r, apicode.TokenScopesInput, fmt.Sprintf(
				"%q is no scope this deployment knows; the scopes are %s, %s, %s, %s and %s",
				scope, model.ScopePerson, model.ScopeApprove, model.ScopeP0, model.ScopeIssueCreate, model.ScopeRead))
			return nil, false
		}
		// Act is nil for a browser, whose person holds every scope, which is what Holds answers
		// for one; a token's act carries the set its own row names.
		if scope != model.ScopeRead && !actor.Act.Holds(scope) {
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
			slices.Contains(scopes, model.ScopeIssueCreate)) {
		writeError(w, r, apicode.TokenScopesInput, fmt.Sprintf(
			"a token holding %s holds it alone or beside %s, never beside %s, %s or %s: those scopes permit writes",
			model.ScopeRead, model.ScopePerson, model.ScopeApprove, model.ScopeP0, model.ScopeIssueCreate))
		return nil, false
	}
	return scopes, true
}

// defaultTokenScopes is the mintable scopes less p0 and issue-create, which a person gives a
// token only by naming them. A set holding neither excluded scope is shared without a copy.
func defaultTokenScopes(scopes []string) []string {
	if !slices.Contains(scopes, model.ScopeP0) && !slices.Contains(scopes, model.ScopeIssueCreate) {
		return scopes
	}
	return slices.DeleteFunc(slices.Clone(scopes), func(scope string) bool {
		return scope == model.ScopeP0 || scope == model.ScopeIssueCreate
	})
}

// mintDefaultScopes is the set a mint that names no scopes gives when a browser makes it:
// person and approve. Every such mint shares this one slice, so none allocates; nothing writes it.
var mintDefaultScopes = defaultTokenScopes(model.Scopes)

// callerScopes is the default mintable set the caller holds. A browser shares mintDefaultScopes;
// a token uses the scopes actingPerson recorded on Act, without p0 or issue-create.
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
// read-only gate holds to the read class: its scopes are the person scope where the row holds it,
// and never read, which marks the credential and is no scope a route can require. A row of
// agent_tokens carries its list of projects (model.Credential.Projects), which decides what the
// token reads (access.Resolve); a read-only token lists none. A token's use is written to its own
// row at most once a minute.
//
// The same query reads the people row of the token's owner, matched as Dispatch spells a login
// (fold.LoginSQL). After the revocation check, personHold uses that row where it can say whether
// the person is held, and asks Standing to refresh an older confirmation with Google.
func (s *server) personalTokenActor(ctx context.Context, plaintext string) (model.Actor, error) {
	hash := sha256.Sum256([]byte(plaintext))
	var id, name, owner, person string
	var scopes, projects []string
	var revokedAt *time.Time
	var readOnly bool
	var facts identity.RowFacts
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select token.id::text, token.name, token.owner, token.scopes, token.projects, token.revoked_at, token.read_only,
		       coalesce(people.email, ''), `+personRowColumns+`
		from (
			select id, name, owner, scopes, projects, revoked_at, false as read_only
			from agent_tokens
			where token_hash = $1
			union all
			select id, name, owner, scopes, null::text[], revoked_at, true
			from agent_read_tokens
			where token_hash = $1
		) as token
		left join people on people.email = `+fold.LoginSQL("token.owner"), hash[:]).
		Scan(&id, &name, &owner, &scopes, &projects, &revokedAt, &readOnly,
			&person, &facts.Held, &facts.EarlierAccount, &facts.TokenStored, &facts.ConfirmedAge, &facts.ReadAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Actor{}, nil
	}
	if err != nil {
		return model.Actor{}, fmt.Errorf("look up agent token: %w", err)
	}
	if revokedAt != nil {
		return model.Actor{}, errorf(apicode.TokenRevoked, "agent token has been revoked")
	}
	standing, err := s.personHold(ctx, person, facts)
	if err != nil {
		return model.Actor{}, err
	}
	if standing.Held {
		return model.Actor{}, heldRefusal(person, standing)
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
	credential := &model.Credential{Scopes: scopes, TokenID: id, TokenName: name, Projects: projects}
	if readOnly {
		credential.Scopes = slices.DeleteFunc(scopes, func(scope string) bool { return scope == model.ScopeRead })
		credential.ReadOnly = true
	}
	return model.Actor{
		Kind:       "session",
		Owner:      &owner,
		Credential: credential,
	}, nil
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
	if err := row.Scan(&token.ID, &token.Name, &token.Prefix, &token.Scopes, &token.Projects, &token.CreatedAt, &token.LastUsedAt, &token.RevokedAt); err != nil {
		return model.AgentToken{}, fmt.Errorf("scan agent token: %w", err)
	}
	return token, nil
}
