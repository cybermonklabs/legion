package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// listProjectAgentTokens reads the live personal tokens that list the owner's project.
func (s *server) listProjectAgentTokens(w http.ResponseWriter, r *http.Request) {
	by, ok := s.projectAccessWriter(w, r)
	if !ok {
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	// Both token tables are row-security class N. Check the project owner in the same
	// snapshot as the tokens in case ownership transferred after the first check.
	rows, err := s.deps.Store.Pool.Query(ctx, `
		with owned as (select key from projects where key = $1 and owner = $2)
		select `+agentTokenMetadata+`, owner
		from agent_tokens
		where revoked_at is null and (select key from owned) = any(projects)
		union all
		select `+agentTokenMetadata+`, owner
		from agent_read_tokens
		where revoked_at is null and (select key from owned) = any(projects)
		order by created_at desc, id
	`, key, by.ID)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("list project agent tokens: %w", err))
		return
	}
	defer rows.Close()
	viewer, _ := store.ViewerFrom(ctx)
	tokens := []model.ProjectAgentToken{}
	for rows.Next() {
		var token model.ProjectAgentToken
		if err := rows.Scan(&token.ID, &token.Name, &token.Prefix, &token.Scopes, &token.Projects,
			&token.CreatedAt, &token.LastUsedAt, &token.Person); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("scan project agent token: %w", err))
			return
		}
		token.Projects, _ = visibleTokenProjects(viewer, token.Projects)
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("iterate project agent tokens: %w", err))
		return
	}
	WriteJSON(w, http.StatusOK, tokens)
}

// revokeProjectAgentToken revokes a live personal token only if it still lists the owner's project.
func (s *server) revokeProjectAgentToken(w http.ResponseWriter, r *http.Request) {
	by, ok := s.projectAccessWriter(w, r)
	if !ok || !requireUUIDPath(w, r, "token", apicode.TokenIDInput) {
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	// A concurrent transfer and this revocation use the same project lock.
	owner, err := access.LockForAccessWrite(ctx, tx, key, "", "")
	if !s.checkProjectAccessOwner(w, r, by, owner, err) {
		return
	}
	var revoked int
	if err := tx.QueryRow(ctx, `
		with writing as (
			update agent_tokens
			set revoked_at = now()
			where id = $1 and revoked_at is null and $2 = any(projects)
			returning id
		), reading as (
			update agent_read_tokens
			set revoked_at = now()
			where id = $1 and revoked_at is null and $2 = any(projects)
			returning id
		)
		select (select count(*) from writing) + (select count(*) from reading)
	`, r.PathValue("id"), key).Scan(&revoked); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("revoke project agent token: %w", err))
		return
	}
	if revoked == 0 {
		writeError(w, r, apicode.NotFound, "not found")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("revoke project agent token: %w", err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
