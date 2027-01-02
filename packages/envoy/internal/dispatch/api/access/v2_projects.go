package access

import (
	"context"
	"encoding/json"

	"fmt"
	"net/http"
	"slices"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/projects"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var projectKeyHeldRefusal = apicode.Refusal{Condition: apicode.ProjectKeyHeld, Code: apicode.ProjectExists}

const projectDefaultAssigneeText = "the person a project's unowned work lands on: who an issue created without " +
	"unassigned=true or an assignee, by nobody, under no parent or under a parent with nobody on it, goes to, " +
	"and who a question without an explicit recipient on an unassigned issue reaches"

const projectDefaultRepositoryText = "the repository, owner/name, an issue of the project resolves to when neither " +
	"the issue nor an issue above it names one"

const projectProvenSessionsText = "true while the project's proven-sessions setting is on, under which a " +
	"role-holder publication, the role a recorded result stores, and a parent's architect's filing of a child " +
	"with no priority under a P0 issue without the p0 scope each count the writer's session only on a " +
	"credential that proves it"

type projectListV2Query struct {
	core.PageQuery `dispatch:"private"`
	Include        []string `query:"include,comma" enum:"default_assignee"`
}

type projectV2 struct {
	Key               string    `json:"key"`
	Name              string    `json:"name"`
	OpenAsks          int       `json:"open_asks"`
	GatedSteps        []string  `json:"gated_steps"`
	DefaultRepository *string   `json:"default_repository,omitempty"`
	ProvenSessions    bool      `json:"proven_sessions"`
	CreatedAt         time.Time `json:"created_at"`
	DefaultAssignee   *string   `json:"default_assignee,omitempty"`
}

var projectV2Select = `
		select p.key, p.name, coalesce(open_asks.total, 0), p.gated_steps, p.default_repo, p.proven_sessions, p.created_at, p.default_assignee
		from projects p` + projectOpenAsksJoin

const projectV2Page = `
		order by p.key
		limit $2 offset $3`

var projectV2Query = projectV2Select + `
		where $1::text is null or p.key = $1` + projectV2Page

var projectV2Visibility = ` where ` + access.ProjectClause("p.key", "$1")

var projectListV2SQL = projectV2Select + projectV2Visibility + projectV2Page
var projectCountV2SQL = `select count(*) from projects p` + projectV2Visibility

func (s *Server) readProjectsV2(r *http.Request, key *string, limit, offset int, withDefault bool) ([]projectV2, error) {
	rows, err := s.Deps.Store.Pool.Query(r.Context(), projectV2Query, key, limit, offset)
	if err != nil {
		return nil, err
	}
	return collectProjectsV2(rows, withDefault)
}

func collectProjectsV2(rows pgx.Rows, withDefault bool) ([]projectV2, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (projectV2, error) {
		var project projectV2
		var assignee string
		if err := row.Scan(&project.Key, &project.Name, &project.OpenAsks, &project.GatedSteps, &project.DefaultRepository, &project.ProvenSessions, &project.CreatedAt, &assignee); err != nil {
			return projectV2{}, err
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
	projects, err := collectProjectsV2(rows, slices.Contains(query.Include, "default_assignee"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(projects, total, query.PageQuery))
}

func (s *Server) createProjectV2(w http.ResponseWriter, r *http.Request) {
	created, ok := s.createProjectFrom(w, r, core.V2Body[CreateProjectInput](r))
	if !ok {
		return
	}
	routing.WriteJSON(w, http.StatusCreated, projectV2{
		Key: created.Key, Name: created.Name, OpenAsks: created.OpenAsks, GatedSteps: created.GatedSteps,
		DefaultRepository: created.DefaultRepo, ProvenSessions: created.ProvenSessions, CreatedAt: created.CreatedAt,
		DefaultAssignee: &created.DefaultAssignee,
	})
}

type PatchProjectV2Input struct {
	projects.Patch
	DefaultAssignee   *string         `json:"default_assignee"`
	DefaultRepository json.RawMessage `json:"default_repository"`
	ProvenSessions    *bool           `json:"proven_sessions"`
	Daemon            json.RawMessage `json:"daemon"`
	Actor             *model.Actor    `json:"actor"`
}

func (s *Server) patchProjectV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	project, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	body := core.V2Body[PatchProjectV2Input](r)
	covers, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for _, deployment := range []struct {
		member string
		sent   json.RawMessage
	}{{"default_repository", body.DefaultRepository}, {"daemon", body.Daemon}} {
		if covers.Tied() && len(deployment.sent) > 0 {
			core.WriteError(w, r, apicode.ProjectScopeDeployment, fmt.Sprintf(
				"this request's credential names %s, and a project's %s belongs to the deployment rather than to a project",
				covers.Named(), deployment.member))
			return
		}
	}
	repo, repoNamed, err := core.ParseIssueRepo(body.DefaultRepository, "default_repository", apicode.InvalidProject)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	daemon, err := daemonPatchOf(body.Daemon)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if body.DefaultAssignee == nil && body.GatedSteps == nil && !repoNamed && body.ProvenSessions == nil && daemon == nil {
		core.WriteError(w, r, apicode.InvalidProject, "a patch of a project names default_assignee, gated_steps, default_repository, proven_sessions, daemon or more than one of them")
		return
	}
	var actor model.Actor
	var ok bool
	if body.DefaultAssignee != nil || (body.ProvenSessions != nil && !*body.ProvenSessions) {
		actor, ok = s.SettingsWriter(w, r, body.Actor)
	} else {
		actor, ok = s.RequireActor(w, r, body.Actor)
	}
	if !ok {
		return
	}
	var assignee string
	if body.DefaultAssignee != nil {
		if assignee, ok = s.allowedDefaultAssignee(w, r, "default_assignee", *body.DefaultAssignee); !ok {
			return
		}
	}
	var steps []string
	if body.GatedSteps != nil {
		if steps, ok = validGatedSteps(w, r, "gated_steps", body.GatedSteps); !ok {
			return
		}
	}

	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if body.ProvenSessions != nil {
			if err := lockProvenSessions(ctx, tx, key); err != nil {
				return err
			}
		}
		return store.LockOwner(ctx, tx, store.ProjectOwner(key))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if daemon != nil {
		if err := daemon.write(r.Context(), tx, key, actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var events []model.Event
	if body.DefaultAssignee != nil {
		event, err := s.writeProjectDefaultAssignee(r.Context(), tx, actor, key, assignee)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		events = append(events, event)
	}
	if body.ProvenSessions != nil {
		event, err := s.writeProjectProvenSessions(r.Context(), tx, actor, &project, *body.ProvenSessions)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if event != nil {
			events = append(events, *event)
		}
	}
	if body.GatedSteps != nil {
		event, err := s.writeProjectGatedSteps(r.Context(), tx, actor, &project, steps)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if event != nil {
			events = append(events, *event)
		}
	}
	var changedRepo *string
	if repoNamed {
		_, event, err := s.writeProjectDefaultRepository(r.Context(), tx, actor, key, repo)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if event != nil {
			events = append(events, *event)
			changedRepo = repo
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), events...)
	s.recordProjectRepository(r.Context(), changedRepo)
	if daemon != nil {
		daemon.announce(r.Context(), s.Deps.Store.Pool, key)
	}
	patched, err := s.readProjectsV2(r, &key, 1, 0, body.DefaultAssignee != nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(patched) == 0 {
		s.WriteHandlerError(w, r, core.Errorf(apicode.ProjectNotFound, "project not found"))
		return
	}
	answer := patchedProjectV2{projectV2: patched[0]}
	if daemon != nil {
		answer.DaemonPart = daemon.answer(r.Context())
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}
