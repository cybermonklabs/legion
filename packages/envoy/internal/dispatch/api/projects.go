package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const projectListQuery = `
		select p.key, p.name, coalesce(open_asks.total, 0), p.gated_steps, p.default_repo, p.proven_sessions,
			p.created_at, ` + store.ProjectRankRevisionColumn + ` as rank_revision
		from projects p` + projectOpenAsksJoin + store.ProjectRankRevisionJoin + `
		order by p.key
	`

const projectOpenAsksJoin = `
		left join (
			select coalesce(i.project_key, ar.project_key) as project_key, count(*) as total
			from asks a
			left join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			left join artifact_deletions ar_deletion on ar_deletion.artifact_id = ar.id
			where a.state = 'open'
			  and (i.key is null or i.closed_at is null)
			  and (ar.id is null or ar_deletion.deleted_at is null)
			group by coalesce(i.project_key, ar.project_key)
		) open_asks on open_asks.project_key = p.key`

const projectRowQuery = `select * from (` + projectListQuery + `) listed where listed.key = $1`

func scanListedProject(row pgx.Row) (model.Project, error) {
	var project model.Project
	if err := row.Scan(&project.Key, &project.Name, &project.OpenAsks, &project.GatedSteps,
		&project.DefaultRepo, &project.ProvenSessions, &project.CreatedAt, &project.RankRevision); err != nil {
		return model.Project{}, err
	}
	// kept for one release: check-narrowings
	project.GatedSteps = gatedStepsWithout(project.GatedSteps)
	return project, nil
}

func (s *server) listProjects(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), projectListQuery)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	projects := []model.Project{}
	for rows.Next() {
		project, err := scanListedProject(rows)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, projects)
}

type createProjectInput struct {
	Key             string       `json:"key" required:"true"`
	Name            string       `json:"name" required:"true"`
	DefaultAssignee string       `json:"default_assignee"`
	Actor           *model.Actor `json:"actor"`
}

type createdProject struct {
	model.Project
	DefaultAssignee string `json:"default_assignee"`
}

func (s *server) createProject(w http.ResponseWriter, r *http.Request) {
	var input createProjectInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if created, ok := s.createProjectFrom(w, r, input); ok {
		WriteJSON(w, http.StatusCreated, created)
	}
}

const (
	projectKeyHeldText  = "a project with this key already exists"
	rankSettingHeldText = "a delivery-rank setting is already stored for this key, which no project held"
)

func (s *server) createProjectFrom(w http.ResponseWriter, r *http.Request, input createProjectInput) (createdProject, bool) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return createdProject{}, false
	}
	input.Key = strings.TrimSpace(input.Key)
	input.Name = strings.TrimSpace(input.Name)
	if err := projectKeyRefusal(input.Key); err != nil {
		s.writeHandlerError(w, r, err)
		return createdProject{}, false
	}
	if err := projectNameRefusal(input.Name); err != nil {
		s.writeHandlerError(w, r, err)
		return createdProject{}, false
	}
	candidate, err := projectDefaultAssigneeCandidate(actor, input.DefaultAssignee)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return createdProject{}, false
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return createdProject{}, false
	}
	defer tx.Rollback(r.Context())
	if err := heldProjectKeyRefusal(r.Context(), tx, input.Key); err != nil {
		s.writeHandlerError(w, r, err)
		return createdProject{}, false
	}
	projectDefault, err := access.OwnerAllowed(r.Context(), tx, candidate)
	if err := projectDefaultAssigneeRefusal(err); err != nil {
		s.writeHandlerError(w, r, err)
		return createdProject{}, false
	}
	var created createdProject
	var visibility string
	if err := tx.QueryRow(r.Context(), `
		insert into projects (key, name, default_assignee) values ($1, $2, $3)
		returning key, name, gated_steps, default_repo, proven_sessions, default_assignee, created_at, visibility
	`, input.Key, input.Name, projectDefault).Scan(
		&created.Key, &created.Name, &created.GatedSteps, &created.DefaultRepo, &created.ProvenSessions, &created.DefaultAssignee, &created.CreatedAt, &visibility); err != nil {
		if state := store.ReadSQLState(err); state.Is(pgerrcode.UniqueViolation) && state.PgError().ConstraintName == projectsKeyIndex {
			writeError(w, r, apicode.ProjectExists, projectKeyHeldText)
			return createdProject{}, false
		}
		s.writeHandlerError(w, r, err)
		return createdProject{}, false
	}
	if _, err := tx.Exec(r.Context(), `insert into project_rank_orders (project_key) values ($1)`, created.Key); err != nil {
		if state := store.ReadSQLState(err); state.Is(pgerrcode.UniqueViolation) && state.PgError().ConstraintName == projectRankOrdersKeyIndex {
			writeError(w, r, apicode.ProjectExists, rankSettingHeldText)
			return createdProject{}, false
		}
		s.writeHandlerError(w, r, err)
		return createdProject{}, false
	}
	event, err := s.appendEvent(r.Context(), tx, projectOwner(created.Key).event("project.created", actor,
		model.ProjectCreatedPayload{Project: created.Project, Visibility: visibility}))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return createdProject{}, false
	}
	if payload, ok := event.Payload.(model.ProjectCreatedPayload); ok {
		created.RankRevision = payload.RankRevision
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return createdProject{}, false
	}
	s.publish(r.Context(), event)
	return created, true
}

func projectKeyRefusal(key string) error {
	if !projectKeyPattern.MatchString(key) {
		return errorf(apicode.InvalidProject, "%s", projectKeyProblem("key", key))
	}
	return nil
}

func projectNameRefusal(name string) error {
	if name == "" {
		return errorf(apicode.InvalidProject, "project name is required")
	}
	if length := text.Units16(name); length > contracts.ProjectNameMax {
		return capExceededError("name", length, contracts.ProjectNameMax)
	}
	if problem := projectNameProblem(name); problem != "" {
		return errorf(apicode.InvalidProject, "%s", problem)
	}
	return nil
}

func projectDefaultAssigneeCandidate(actor model.Actor, named string) (string, error) {
	if named = strings.TrimSpace(named); named != "" {
		return named, nil
	}
	if person, acts := actorPerson(actor); acts && person != "" {
		return person, nil
	}
	return "", errorf(apicode.InvalidProject,
		"default_assignee is required: this credential acts for no person, so the call must name "+
			"the person a project's unowned work lands on")
}

func projectDefaultAssigneeOf(ctx context.Context, q queryer, actor model.Actor, named string) (string, error) {
	candidate, err := projectDefaultAssigneeCandidate(actor, named)
	if err != nil {
		return "", err
	}
	owner, err := access.OwnerAllowedRead(ctx, q, candidate)
	if err := projectDefaultAssigneeRefusal(err); err != nil {
		return "", err
	}
	return owner, nil
}

func projectDefaultAssigneeRefusal(err error) error {
	if errors.Is(err, access.ErrOwnerNotAllowed) {
		return errorf(apicode.AssigneeNotAllowed,
			"the default assignee must be a full member who has signed in to Dispatch, since a project's default assignee becomes its owner")
	}
	return err
}

const (
	projectsKeyIndex          = "projects_pkey"
	projectRankOrdersKeyIndex = "project_rank_orders_pkey"
)

func heldProjectKeyRefusal(ctx context.Context, q queryer, key string) error {
	var project, setting bool
	if err := q.QueryRow(ctx, `select exists (select 1 from projects where key = $1),
		exists (select 1 from project_rank_orders where project_key = $1)`, key).Scan(&project, &setting); err != nil {
		return fmt.Errorf("read whether the project key %s is held: %w", key, err)
	}
	switch {
	case project:
		return errorf(apicode.ProjectExists, "%s", projectKeyHeldText)
	case setting:
		return errorf(apicode.ProjectExists, "%s", rankSettingHeldText)
	}
	return nil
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
