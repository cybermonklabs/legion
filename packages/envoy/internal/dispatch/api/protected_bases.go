package api

import (
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type protectedBasesAnswer struct {
	Repo     string   `json:"repo"`
	BaseRefs []string `json:"base_refs"`
}

func (s *server) putProtectedBases(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if _, ok := personLogin(caller); !ok || !caller.Credential.IsPerson() {
		refuseMissingScope(w, r, model.ScopePerson, "only a person can set protected bases")
		return
	}
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	if _, _, err := refs.SplitGitHubRepo(repo); err != nil {
		writeError(w, r, apicode.InvalidBody, "expected a GitHub repository as owner/name")
		return
	}
	repo = strings.ToLower(repo)
	input := v2Body[engineevent.EngineProtectedBasesRequest](r)
	for _, branch := range input.BaseRefs {
		if branch != strings.TrimSpace(branch) {
			writeError(w, r, apicode.InvalidBody, "base_refs names branches with no surrounding space")
			return
		}
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	viewer, err := access.Resolve(ctx, tx, caller)
	if err != nil {
		s.writeAuthenticationError(w, r, viewerReadRefusal(err))
		return
	}
	if viewer.Restricted {
		writeError(w, r, apicode.RestrictedMember, "a restricted member cannot set protected bases")
		return
	}
	var configured bool
	if err := tx.QueryRow(ctx, `select coalesce(bool_and(c.project = any($2)), false) from (
			select key as project from projects where lower(default_repo) = $1
			union select project_key from issues where lower(repo) = $1) c`, repo, viewer.Sees).Scan(&configured); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !configured {
		writeError(w, r, apicode.ProjectScope, "no project this person sees names this repository")
		return
	}
	if _, err := tx.Exec(ctx, `delete from repository_protected_bases where repo = $1 and not (base_ref = any($2))`, repo, input.BaseRefs); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, err := tx.Exec(ctx, `insert into repository_protected_bases (repo, base_ref)
		select $1, ref from unnest($2::text[]) ref on conflict do nothing`, repo, input.BaseRefs); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := tx.Query(ctx, `select base_ref from repository_protected_bases where repo = $1 order by base_ref`, repo)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, protectedBasesAnswer{Repo: repo, BaseRefs: nonNilList(stored)})
}
