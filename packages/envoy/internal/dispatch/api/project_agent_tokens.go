package api

import (
	"fmt"
	"net/http"
	"time"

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
	query := v2Query[pageQuery](r)
	// Both token tables are row-security class N. Check the project owner in the same
	// snapshot as the tokens in case ownership transferred after the first check.
	rows, err := s.deps.Store.Pool.Query(ctx, `
		with owned as (select key from projects where key = $1 and owner = $2),
		live as (
			select `+agentTokenMetadata+`, owner
			from agent_tokens
			where revoked_at is null and (select key from owned) = any(projects)
			union all
			select `+agentTokenMetadata+`, owner
			from agent_read_tokens
			where revoked_at is null and (select key from owned) = any(projects)
		)
		select listed.id, coalesce(listed.name, ''), coalesce(listed.prefix, ''), listed.scopes,
		       listed.projects, listed.created_at, listed.last_used_at, coalesce(listed.owner, ''), tally.total
		from (select count(*) as total from live) tally
		left join (
			select * from live order by created_at desc, id limit $3 offset $4
		) listed on true
		order by listed.created_at desc, listed.id
	`, key, by.ID, query.Limit, query.Offset)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("list project agent tokens: %w", err))
		return
	}
	defer rows.Close()
	viewer, _ := store.ViewerFrom(ctx)
	var tokens []model.ProjectAgentToken
	var total int
	for rows.Next() {
		var token model.ProjectAgentToken
		var id *string
		var created *time.Time
		if err := rows.Scan(&id, &token.Name, &token.Prefix, &token.Scopes, &token.Projects,
			&created, &token.LastUsedAt, &token.Person, &total); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("scan project agent token: %w", err))
			return
		}
		if id == nil {
			continue
		}
		token.ID, token.CreatedAt = *id, *created
		token.Projects, _ = visibleTokenProjects(viewer, token.Projects)
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("iterate project agent tokens: %w", err))
		return
	}
	WriteJSON(w, http.StatusOK, newPage(tokens, total, query))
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
		writeError(w, r, apicode.ProjectTokenNotFound, "not found")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("revoke project agent token: %w", err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
