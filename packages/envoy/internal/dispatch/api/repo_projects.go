package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// listRepoProjects answers the rows of repo_projects as the last release left them. Nothing
// writes them now: a project's default repository is a column of the project, and the rename
// pairs are read once at boot (store.ReadRepoRenames). The route stays for one release because
// the Legion daemons of the last release read it at boot.
func (s *server) listRepoProjects(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), `
		select `+repoProjectColumns+`
		from repo_projects
		order by repo
	`)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer rows.Close()

	mappings := []model.RepoProject{}
	for rows.Next() {
		mapping, err := scanRepoProject(rows)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		mappings = append(mappings, mapping)
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, mappings)
}

// repoProjectColumns are the columns scanRepoProject reads, in its order.
const repoProjectColumns = `repo, project, is_default, created_by, created_at, renamed_to`

// The reads of GET /api/v2/repositories, the same listing of the rows for one page of the
// projects it names (listRepositoriesV2). They are here, beside the /api/v1 listing, because
// this file is the one place in the api, delivery, refs and cireconcile packages whose SQL may
// name repo_projects: every other statement takes the rename pairs the boot read
// (refs.TestNoStatementOfTheDeliveryOrAPIPackagesNamesRepoProjects). Neither reads a rename.
const (
	repositoriesV2PageQuery = `
		select ` + repoProjectColumns + `
		from repo_projects
		where $1::text[] is null or project = any($1)
		order by repo
		limit $2 offset $3`
	repositoriesV2CountQuery = `
		select count(*) from repo_projects where $1::text[] is null or project = any($1)`
)

func scanRepoProject(row rowScanner) (model.RepoProject, error) {
	var mapping model.RepoProject
	var createdBy []byte
	if err := row.Scan(&mapping.Repo, &mapping.Project, &mapping.Default, &createdBy, &mapping.CreatedAt, &mapping.RenamedTo); err != nil {
		return model.RepoProject{}, err
	}
	if err := json.Unmarshal(createdBy, &mapping.CreatedBy); err != nil {
		return model.RepoProject{}, fmt.Errorf("decode repository project author: %w", err)
	}
	return mapping, nil
}
