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
// it write (migration 20261120023712_agent_read_tokens). Both tables carry the same columns, and
// agentTokenColumns is what every statement here answers of a row, as scanAgentToken reads it.
const agentTokenMetadata = `id::text, name, prefix, scopes, projects, created_at, last_used_at`
const agentTokenColumns = agentTokenMetadata + `, revoked_at`

// The mint and a token's last use each run one of two statements, one per table. Each names its
// table in its own text, so the census of item-row writers (item_writer_census_test.go) reads the
// table it writes, and takes what follows the table from one of these, so the two stay one text:
// agentTokenInsert is the mint's columns, their values and the row it answers (createAgentTokenFrom),
// and agentTokenUse is a token's last use, written at most once a minute (personalTokenActor).
const (
	agentTokenInsert = `(owner, name, token_hash, prefix, scopes, projects)
		values ($1, $2, $3, $4, $5, $6)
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
// first, with their scopes and the projects visible to this request.
func (s *server) listAgentTokens(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	tokens, err := s.agentTokensOf(r.Context(), actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, tokens)
}

// agentTokensOf is every personal agent token actor holds, newest first, the revoked ones among
// them with their revoked_at: what GET /api/v1/me/agent-tokens answers whole and GET
// /api/v2/me/agent-tokens pages.
func (s *server) agentTokensOf(ctx context.Context, actor model.Actor) ([]model.AgentToken, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select `+agentTokenColumns+`
		from agent_tokens
		where owner = $1
		union all
		select `+agentTokenColumns+`
		from agent_read_tokens
		where owner = $1
		order by created_at desc
	`, actor.ID)
	if err != nil {
		return nil, fmt.Errorf("list agent tokens: %w", err)
	}
	defer rows.Close()

	viewer, _ := store.ViewerFrom(ctx)
	tokens := []model.AgentToken{}
	for rows.Next() {
		token, err := scanAgentToken(rows)
		if err != nil {
			return nil, err
		}
		token.Projects, token.ProjectsHidden = visibleTokenProjects(viewer, token.Projects)
		token.ProjectsHidden = token.ProjectsHidden && actor.Act == nil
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
	// caller's mintable set but p0 (callerScopes), which is why the field is a pointer: an empty array
	// is a token that holds nothing, and that is a different request from one that asks for the
	// default. A token holds p0 only where its body names it and its maker holds it. A set that
	// holds read is a read-only token's: read alone, or read beside person, never beside approve
	// or p0.
	Scopes   *[]string `json:"scopes" enum:"person,approve,p0,read"`
	Projects *[]string `json:"projects"`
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
	viewer, _ := store.ViewerFrom(r.Context())
	projects, ok := tokenProjects(w, r, viewer, input.Projects)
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
	token, err := scanAgentToken(tx.QueryRow(r.Context(), insert, actor.ID, input.Name, hash[:], prefix, scopes, projects))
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

// updateAgentTokenScopesInput is the token PATCH body. A missing field keeps its value.
type updateAgentTokenScopesInput struct {
	Scopes   *[]string `json:"scopes" enum:"person,approve,p0"`
	Projects *[]string `json:"projects"`
}

// updateAgentToken replaces the requested fields of one of the caller's personal tokens.
// Its transaction commits the change with the request key. Its answer contains no plaintext.
//
// No token changes to or from read only, so both are 400 TOKEN_SCOPES_INPUT: a set that holds
// read, since a token that writes never gains it, and any set for a read-only token, whose scopes
// never change at all. An agent holding a token keeps what it was given until the token is
// revoked; a person who wants it to read only, or to write, makes a new token.
func (s *server) updateAgentToken(w http.ResponseWriter, r *http.Request) {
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

// updateAgentTokenScopesFrom replaces the named fields and answers the token after either
// version decodes its PATCH body. A token of another person's, or none, is 404 NOT_FOUND;
// the /api/v2 route has answered its own 404 for one already.
// Before the update, tokenProjects validates any supplied list. For a personal token
// acting for its person, checkStandingProjects locks the edited row and refuses an
// unseen project in its current list without naming the key.
func (s *server) updateAgentTokenScopesFrom(w http.ResponseWriter, r *http.Request, actor model.Actor, input updateAgentTokenScopesInput) {
	updateScopes, updateProjects := input.Scopes != nil, input.Projects != nil
	if !updateScopes && !updateProjects {
		writeError(w, r, apicode.TokenScopesInput, "scopes is required: it is the whole set the token is to hold, unless the update names projects")
		return
	}
	var scopes, projects []string
	var ok bool
	if updateScopes {
		if slices.Contains(*input.Scopes, model.ScopeRead) {
			writeError(w, r, apicode.TokenScopesInput,
				"no token's scopes change to or from read: a token that writes never gains read, and a read-only token keeps the scopes it was made with. A person makes a new token for that, and revokes this one")
			return
		}
		scopes, ok = tokenScopes(w, r, actor, input.Scopes)
		if !ok {
			return
		}
	}
	viewer, _ := store.ViewerFrom(r.Context())
	if updateProjects {
		projects, ok = tokenProjects(w, r, viewer, input.Projects)
		if !ok {
			return
		}
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	id := r.PathValue("id")
	checkStandingProjects := func(lock, read string) error {
		if actor.Act == nil {
			return nil
		}
		// Lock the row before reading so this check and the update use the same standing list.
		// Keep the projects column out of the lock statement: the owner-row guard would
		// read it as a lock on the projects table.
		var held bool
		if err := tx.QueryRow(r.Context(), lock, id, actor.ID).Scan(&held); err != nil {
			return err
		}
		var standing []string
		if err := tx.QueryRow(r.Context(), read, id, actor.ID).Scan(&standing); err != nil {
			return err
		}
		for _, key := range standing {
			if !viewer.SeesProject(key) {
				return errorf(apicode.TokenProjectsInput, "this token lists a project this request's credential does not see")
			}
		}
		return nil
	}

	var token model.AgentToken
	err = checkStandingProjects(
		`select true from agent_tokens where id = $1 and owner = $2 for update`,
		`select projects from agent_tokens where id = $1 and owner = $2`)
	if err == nil {
		token, err = scanAgentToken(tx.QueryRow(r.Context(), `
			update agent_tokens
			set scopes = case when $5 then $3::text[] else scopes end,
			    projects = case when $6 then $4::text[] else projects end
			where id = $1 and owner = $2
			returning `+agentTokenColumns, id, actor.ID, scopes, projects, updateScopes, updateProjects))
	}
	if errors.Is(err, pgx.ErrNoRows) && !updateScopes {
		err = checkStandingProjects(
			`select true from agent_read_tokens where id = $1 and owner = $2 for update`,
			`select projects from agent_read_tokens where id = $1 and owner = $2`)
		if err == nil {
			token, err = scanAgentToken(tx.QueryRow(r.Context(), `
				update agent_read_tokens
				set projects = $3
				where id = $1 and owner = $2
				returning `+agentTokenColumns, id, actor.ID, projects))
		}
	} else if errors.Is(err, pgx.ErrNoRows) {
		// No token of the caller's that writes. One of the caller's read-only tokens is still
		// refused by name, so the person learns why rather than that it is not there.
		var readOnly bool
		if err := tx.QueryRow(r.Context(), `
			select exists (select 1 from agent_read_tokens where id = $1 and owner = $2)
		`, id, actor.ID).Scan(&readOnly); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("update agent token: %w", err))
			return
		}
		if readOnly {
			writeError(w, r, apicode.TokenScopesInput,
				"this token is read only, and a read-only token keeps the scopes it was made with. A person makes a new token for other scopes, and revokes this one")
			return
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.NotFound, "not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("update agent token: %w", err))
		return
	}
	shown, hidden := visibleTokenProjects(viewer, token.Projects)
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("update agent token: %w", err))
		return
	}
	token.Projects, token.ProjectsHidden = shown, hidden
	WriteJSON(w, http.StatusOK, token)
}

// tokenWords is the set the personal token APIs accept. It stays separate from model.Scopes so
// readers can retain issue-create before a later release lets these APIs grant it.
var tokenWords = []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0, model.ScopeRead}

// tokenScopes is the set a mint or an edit gives a token: the one the body names, or, where it
// names none, the caller's default mintable set (callerScopes). It writes its own
// refusal and answers false for a set the token may not hold (400 TOKEN_SCOPES_INPUT) and for one
// the caller does not hold itself (403 OAUTH_SCOPE_REQUIRED): a credential gives a token only what
// it holds, or a token narrowed to one scope would mint itself a wide one. So a credential without
// p0 that names p0 is refused, also where the token it changes holds p0 already, since a change
// sends the token's whole set. read is the one word the caller need not hold, since it gives the
// token nothing: it narrows the token to reading. A read-only token holds read alone or beside
// person, never beside approve or p0, since settling what a person settles and making work P0 are
// writes. A scope named twice is stored once.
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
				"%q is no scope this deployment knows; the scopes are %s, %s, %s and %s",
				scope, model.ScopePerson, model.ScopeApprove, model.ScopeP0, model.ScopeRead))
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
		(slices.Contains(scopes, model.ScopeApprove) || slices.Contains(scopes, model.ScopeP0)) {
		writeError(w, r, apicode.TokenScopesInput, fmt.Sprintf(
			"a token holding %s holds it alone or beside %s, never beside %s or %s: settling what a person settles and making work P0 are writes",
			model.ScopeRead, model.ScopePerson, model.ScopeApprove, model.ScopeP0))
		return nil, false
	}
	return scopes, true
}

// defaultTokenScopes is the mintable scopes less p0, which a person gives a token only by naming
// it. issue-create is read before the token APIs can grant it, even from a credential that holds
// it. A set holding neither excluded scope is shared without a copy.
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
// a token uses the scopes actingPerson recorded on Act, without p0 or the reader-only issue-create.
func callerScopes(actor model.Actor) []string {
	if actor.Act == nil {
		return mintDefaultScopes
	}
	return defaultTokenScopes(actor.Act.Scopes)
}

const maxTokenProjects = 16

// tokenProjects returns the sorted, distinct project keys the request may give a token.
// It refuses a hidden key and a missing key in the same words.
func tokenProjects(w http.ResponseWriter, r *http.Request, viewer model.Viewer, requested *[]string) ([]string, bool) {
	if requested == nil || len(*requested) == 0 {
		return []string{}, true
	}
	slices.Sort(*requested)
	projects := slices.Compact(*requested)
	if len(projects) > maxTokenProjects {
		writeError(w, r, apicode.TokenProjectsInput,
			fmt.Sprintf("a token lists at most %d projects", maxTokenProjects))
		return nil, false
	}
	for _, key := range projects {
		if !viewer.SeesProject(key) {
			writeError(w, r, apicode.TokenProjectsInput,
				fmt.Sprintf("%q is no project this request's credential sees", key))
			return nil, false
		}
	}
	return projects, true
}

// visibleTokenProjects cuts a freshly scanned list to the projects the caller sees.
func visibleTokenProjects(viewer model.Viewer, projects []string) ([]string, bool) {
	if projects == nil {
		return []string{}, false
	}
	shown := slices.DeleteFunc(projects, func(key string) bool {
		return !viewer.SeesProject(key)
	})
	return shown, len(shown) < len(projects)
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
// and never read, which marks the credential and is no scope a route can require. Either table
// supplies the token's project list to its viewer (access.Resolve). Credential resolution runs
// on the system store before the request's viewer is resolved. It records use at most once a minute.
func (s *server) personalTokenActor(ctx context.Context, plaintext string) (model.Actor, error) {
	hash := sha256.Sum256([]byte(plaintext))
	var id, name, owner string
	var scopes, projects []string
	var revokedAt *time.Time
	var readOnly bool
	err := s.deps.System.Pool.QueryRow(ctx, `
		select id::text, name, owner, scopes, projects, revoked_at, false
		from agent_tokens
		where token_hash = $1
		union all
		select id::text, name, owner, scopes, projects, revoked_at, true
		from agent_read_tokens
		where token_hash = $1
	`, hash[:]).Scan(&id, &name, &owner, &scopes, &projects, &revokedAt, &readOnly)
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
	if _, err := s.deps.System.Pool.Exec(ctx, recordUse, hash[:]); err != nil {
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
	if err := scanAgentTokenMetadata(row, &token.AgentTokenMetadata, &token.ID, &token.CreatedAt, &token.RevokedAt); err != nil {
		return model.AgentToken{}, fmt.Errorf("scan agent token: %w", err)
	}
	return token, nil
}

// scanAgentTokenMetadata reads agentTokenMetadata and any columns selected after it.
// The project list uses nullable destinations for id and createdAt to detect its empty-page row.
func scanAgentTokenMetadata(row rowScanner, token *model.AgentTokenMetadata, id, createdAt any, extra ...any) error {
	dest := make([]any, 0, 7+len(extra))
	dest = append(dest, id, &token.Name, &token.Prefix, &token.Scopes, &token.Projects, createdAt, &token.LastUsedAt)
	return row.Scan(append(dest, extra...)...)
}
