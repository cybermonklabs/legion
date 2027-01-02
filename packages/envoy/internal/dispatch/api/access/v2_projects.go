package access

import (
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/projects"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var projectKeyHeldRefusal = apicode.Refusal{Condition: apicode.ProjectKeyHeld, Code: apicode.ProjectExists}

const projectProvenSessionsText = "true while the project's proven-sessions setting is on, under which a " +
	"role-holder publication, the role a recorded result stores, and a parent's architect's filing of a child " +
	"with no priority under a P0 issue without the p0 scope each count the writer's session only on a " +
	"credential that proves it"

type projectListV2Query struct {
	core.PageQuery `dispatch:"private"`
	Include        []string `query:"include,comma" enum:"default_assignee"`
}

var projectV2Select = `
		select p.key, p.name, coalesce(open_asks.total, 0), p.gated_steps, p.default_repo, p.proven_sessions, p.created_at, p.default_assignee
		from projects p` + projectOpenAsksJoin

var projectV2Visibility = ` where ` + access.ProjectClause("p.key", "$1")

var projectListV2SQL = projectV2Select + projectV2Visibility + `
		order by p.key
		limit $2 offset $3`
var projectCountV2SQL = `select count(*) from projects p` + projectV2Visibility

func collectProjectsV2(rows pgx.Rows, withDefault bool) ([]projects.ProjectV2, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (projects.ProjectV2, error) {
		var project projects.ProjectV2
		var assignee string
		if err := row.Scan(&project.Key, &project.Name, &project.OpenAsks, &project.GatedSteps, &project.DefaultRepository, &project.ProvenSessions, &project.CreatedAt, &assignee); err != nil {
			return projects.ProjectV2{}, err
		}
		// kept for one release: check-narrowings
		project.GatedSteps = core.GatedStepsWithout(project.GatedSteps)
		if withDefault {
			project.DefaultAssignee = &assignee
		}
		return project, nil
	})
}

func (s *Server) listProjectsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[projectListV2Query](r)
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	visibility := access.VisibilityArgument(viewer)
	var total int
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), projectCountV2SQL, visibility).Scan(&total); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), projectListV2SQL, visibility, query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	listed, err := collectProjectsV2(rows, slices.Contains(query.Include, "default_assignee"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(listed, total, query.PageQuery))
}

func (s *Server) createProjectV2(w http.ResponseWriter, r *http.Request) {
	created, ok := s.createProjectFrom(w, r, core.V2Body[CreateProjectInput](r))
	if !ok {
		return
	}
	routing.WriteJSON(w, http.StatusCreated, projects.ProjectV2{
		Key: created.Key, Name: created.Name, OpenAsks: created.OpenAsks, GatedSteps: created.GatedSteps,
		DefaultRepository: created.DefaultRepo, ProvenSessions: created.ProvenSessions, CreatedAt: created.CreatedAt,
		DefaultAssignee: &created.DefaultAssignee,
	})
}
