package access

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

var projectListSelect = `
		select p.key, p.name, coalesce(open_asks.total, 0), p.gated_steps, p.default_repo, p.proven_sessions,
			p.created_at, ` + store.ProjectRankRevisionColumn + ` as rank_revision
		from projects p` + projectOpenAsksJoin + store.ProjectRankRevisionJoin

const projectListOrder = `
		order by p.key
	`

var projectListQuery = projectListSelect + `
		where ` + access.ProjectClause("p.key", "$1") + projectListOrder

var projectOpenAsksJoin = `
		left join (
			select a.project_key, count(*) as total
			from ` + askrows.Unchecked(askrows.ArtifactID, askrows.ProjectKey, askrows.RowOpen, askrows.IssueOpen) + ` a
			left join artifact_deletions deletion on deletion.artifact_id = a.artifact_id
			where a.row_open and a.issue_open and deletion.deleted_at is null
			group by a.project_key
		) open_asks on open_asks.project_key = p.key`

var projectRowQuery = `select * from (` + projectListSelect + projectListOrder + `) listed where listed.key = $1`

func scanListedProject(row pgx.Row) (model.Project, error) {
	var project model.Project
	if err := row.Scan(&project.Key, &project.Name, &project.OpenAsks, &project.GatedSteps,
		&project.DefaultRepo, &project.ProvenSessions, &project.CreatedAt, &project.RankRevision); err != nil {
		return model.Project{}, err
	}
	// kept for one release: check-narrowings
	project.GatedSteps = core.GatedStepsWithout(project.GatedSteps)
	return project, nil
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), projectListQuery, access.VisibilityArgument(viewer))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	projects := []model.Project{}
	for rows.Next() {
		project, err := scanListedProject(rows)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, projects)
}

type CreateProjectInput struct {
	Key             string       `json:"key" required:"true"`
	Name            string       `json:"name" required:"true"`
	DefaultAssignee string       `json:"default_assignee"`
	Actor           *model.Actor `json:"actor"`
}

func (input CreateProjectInput) Trimmed() CreateProjectInput {
	input.Key = strings.TrimSpace(input.Key)
	input.Name = strings.TrimSpace(input.Name)
	return input
}

type createdProject struct {
	model.Project
	DefaultAssignee string `json:"default_assignee"`
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	var input CreateProjectInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if created, ok := s.createProjectFrom(w, r, input); ok {
		core.WriteJSON(w, http.StatusCreated, created)
	}
}

const (
	projectKeyHeldText  = "a project with this key already exists"
	rankSettingHeldText = "a delivery-rank setting is already stored for this key, which no project held"
)

func (s *Server) createProjectFrom(w http.ResponseWriter, r *http.Request, input CreateProjectInput) (createdProject, bool) {
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return createdProject{}, false
	}
	input = input.Trimmed()
	if err := ProjectKeyRefusal(input.Key); err != nil {
		s.WriteHandlerError(w, r, err)
		return createdProject{}, false
	}
	if err := ProjectNameRefusal(input.Name); err != nil {
		s.WriteHandlerError(w, r, err)
		return createdProject{}, false
	}
	candidate, err := ProjectDefaultAssigneeCandidate(actor, input.DefaultAssignee)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return createdProject{}, false
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return createdProject{}, false
	}
	defer tx.Rollback(r.Context())
	created, event, err := access.CreateProject(r.Context(), tx, s.Deps.Events,
		access.NewProject{Key: input.Key, Name: input.Name, DefaultAssignee: candidate}, actor)
	if err != nil {
		s.WriteHandlerError(w, r, ProjectCreateRefusal(err))
		return createdProject{}, false
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return createdProject{}, false
	}
	s.Publish(r.Context(), event)
	return createdProject{Project: created.Project, DefaultAssignee: created.DefaultAssignee}, true
}

func ProjectKeyRefusal(key string) error {
	if !core.ProjectKeyPattern.MatchString(key) {
		return core.InputErrorf("key", apicode.InvalidProject, "%s", core.ProjectKeyProblem("key", key))
	}
	return nil
}

func ProjectNameRefusal(name string) error {
	if name == "" {
		return core.Errorf(apicode.InvalidProject, "project name is required")
	}
	if length := text.Units16(name); length > contracts.ProjectNameMax {
		return apiform.CapExceeded("name", length, contracts.ProjectNameMax)
	}
	if problem := projectNameProblem(name); problem != "" {
		return core.Errorf(apicode.InvalidProject, "%s", problem)
	}
	return nil
}

func ProjectDefaultAssigneeCandidate(actor model.Actor, named string) (string, error) {
	if named = strings.TrimSpace(named); named != "" {
		return named, nil
	}
	if person, acts := core.ActorPerson(actor); acts && person != "" {
		return person, nil
	}
	return "", core.InputErrorf("default_assignee", apicode.InvalidProject,
		"default_assignee is required: this credential acts for no person, so the call must name "+
			"the person a project's unowned work lands on")
}

func ProjectCreateRefusal(err error) error {
	switch {
	case errors.Is(err, access.ErrProjectExists):
		return core.Errorf(apicode.ProjectExists, "%s", projectKeyHeldText)
	case errors.Is(err, access.ErrRankOrderHeld):
		return core.Errorf(apicode.ProjectExists, "%s", rankSettingHeldText)
	case errors.Is(err, access.ErrOwnerNotAllowed):
		return core.Errorf(apicode.AssigneeNotAllowed,
			"the default assignee must be a full member who has signed in to Dispatch, since a project's default assignee becomes its owner")
	}
	return err
}

func projectNameProblem(name string) string {
	visible := false
	for _, character := range name {
		switch {
		case unicode.Is(unicode.Cc, character):
			return fmt.Sprintf("name holds U+%04X, a control character", character)
		case (character >= 0x202A && character <= 0x202E) || (character >= 0x2066 && character <= 0x2069):
			return fmt.Sprintf("name holds U+%04X, a bidi control that reorders the text a reader sees", character)
		case visibleCharacter(character):
			visible = true
		}
	}
	if !visible {
		return "name has no visible character"
	}
	return ""
}

var blankGlyphs = map[rune]bool{0x115F: true, 0x1160: true, 0x3164: true, 0xFFA0: true, 0x2800: true}

func visibleCharacter(character rune) bool {
	switch {
	case unicode.In(character, unicode.L, unicode.N, unicode.P, unicode.S):
		return !blankGlyphs[character]
	case unicode.Is(unicode.Cn, character):
		return !unicode.In(character, unicode.Noncharacter_Code_Point, unicode.Other_Default_Ignorable_Code_Point)
	}
	return false
}
