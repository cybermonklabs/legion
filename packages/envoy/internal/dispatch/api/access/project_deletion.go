package access

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// projectDeletionNumbers is what a delete of the project takes out of every list. Each issue has
// its own text, which is no artifact of this count.
type projectDeletionNumbers struct {
	Project          string                 `json:"project"`
	Issues           int                    `json:"issues"`
	UnfinishedIssues int                    `json:"unfinished_issues"`
	ClaimedIssues    int                    `json:"claimed_issues"`
	Artifacts        int                    `json:"artifacts"`
	OpenAsks         int                    `json:"open_asks"`
	LegionAddressSet bool                   `json:"legion_address_set"`
	ProjectDeletion  *model.ProjectDeletion `json:"project_deletion,omitempty"`
}

// deletedProject is a row of the list of deleted projects.
type deletedProject struct {
	Key   string  `json:"key"`
	Name  string  `json:"name"`
	Owner *string `json:"owner,omitempty"`
	model.ProjectDeletion
}

var projectDeletionNumbersSQL = `
	select
		(select count(*) from issues where project_key = $1),
		(select count(*) from issues where project_key = $1 and status <> 'done'),
		(select count(*) from issues where project_key = $1 and status <> 'done' and claimed_by is not null),
		(select count(*) from artifacts a left join artifact_deletions deletion on deletion.artifact_id = a.id
			where a.project_key = $1 and not a.is_primary and deletion.deleted_at is null),
		(select count(*) from ` + askrows.Unchecked(askrows.ArtifactID, askrows.ProjectKey, askrows.RowOpen, askrows.IssueOpen) + ` a
			left join artifact_deletions deletion on deletion.artifact_id = a.artifact_id
			where a.project_key = $1 and a.row_open and a.issue_open and deletion.deleted_at is null),
		exists (select 1 from legion_settings where project = $1)
	from projects where key = $1`

var deletedProjectsFrom = `
	from project_deletions d join projects p on p.key = d.project_key
	where ` + access.ProjectClause("p.key", "$1")

var (
	deletedProjectsSQL = `select p.key, p.name, p.owner, d.deleted_at, d.deleted_by` + deletedProjectsFrom + `
	order by d.deleted_at desc, p.key
	limit $2 offset $3`
	deletedProjectsCountSQL = `select count(*)` + deletedProjectsFrom
)

func (s *Server) getProjectDeletion(w http.ResponseWriter, r *http.Request) {
	ctx, pool := r.Context(), s.StoreOf(r.Context()).Pool
	numbers := projectDeletionNumbers{Project: r.PathValue("key")}
	if err := pool.QueryRow(ctx, projectDeletionNumbersSQL, numbers.Project).Scan(&numbers.Issues, &numbers.UnfinishedIssues,
		&numbers.ClaimedIssues, &numbers.Artifacts, &numbers.OpenAsks, &numbers.LegionAddressSet); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = core.Errorf(apicode.ProjectNotFound, "project not found")
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	var err error
	if numbers.ProjectDeletion, err = access.ReadDeletion(ctx, pool, numbers.Project); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, numbers)
}

func (s *Server) listDeletedProjects(w http.ResponseWriter, r *http.Request) {
	page := core.V2Query[core.PageQuery](r)
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	visibility := access.VisibilityArgument(viewer)
	var total int
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), deletedProjectsCountSQL, visibility).Scan(&total); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), deletedProjectsSQL, visibility, page.Limit, page.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	projects, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (deletedProject, error) {
		var project deletedProject
		return project, row.Scan(&project.Key, &project.Name, &project.Owner, &project.DeletedAt, &project.DeletedBy)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(projects, total, page))
}

func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	if s.writeProjectDeletion(w, r, access.DeleteProject) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) restoreProject(w http.ResponseWriter, r *http.Request) {
	if !s.writeProjectDeletion(w, r, access.RestoreProject) {
		return
	}
	key := r.PathValue("key")
	restored, err := s.readProjectsV2(r, &key, 1, 0, false)
	if err == nil && len(restored) == 0 {
		err = core.ErrProjectNotFound()
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, restored[0])
}

func (s *Server) writeProjectDeletion(w http.ResponseWriter, r *http.Request,
	write func(ctx context.Context, tx pgx.Tx, ev *events.Broker, key string, by model.Actor) (model.Event, error)) bool {
	by, ok := s.projectAccessWriter(w, r)
	if !ok {
		return false
	}
	_, ok = s.writeProjectAccess(w, r, by, "", func(ctx context.Context, tx pgx.Tx, key string) (model.ProjectAccess, []model.Event, error) {
		event, err := write(ctx, tx, s.Deps.Events, key, by)
		if err != nil || event.ID == 0 {
			return model.ProjectAccess{}, nil, err
		}
		return model.ProjectAccess{}, []model.Event{event}, nil
	})
	return ok
}
