package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// projectListQuery counts every project's open asks in one grouped read, in place of a subquery
// per project row (projectOpenAsksJoin). It is named here rather than written inside the handler
// so the plan test explains the statement the route runs.
//
// The count reads the ask's row's state, not its node's: the one writer of an answer state writes
// the two in one transaction (asks.Settle), so they differ only inside a roll's window, between a
// process of the release before writing an answer state to the row alone and the decisions step's
// catch-up tick that states it on the node; R3 holds the reads that show an answer to the node,
// and a count shows none. It reads each project's rank revision through one joined read too
// (store.ProjectRankRevisionJoin).
const projectListQuery = `
		select p.key, p.name, coalesce(open_asks.total, 0), p.gated_steps, p.default_repo, p.proven_sessions,
			p.created_at, ` + store.ProjectRankRevisionColumn + ` as rank_revision
		from projects p` + projectOpenAsksJoin + store.ProjectRankRevisionJoin + `
		order by p.key
	`

// projectOpenAsksJoin joins each project row `p` to its open asks' count, open_asks.total, in one
// grouped read: an ask belongs to the project of its issue, else of its document, as the inbox
// reads it, and a project with no open ask has no row of that count, which a coalesce reads as 0.
// An ask of a project document its delete marked is not counted, as the project's lists leave
// that document out. GET /api/v1/projects and the /api/v2 reads of projects (projectV2Query) read
// the count through it alike.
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

// projectRowQuery reads one project as GET /api/v1/projects lists it (projectListQuery), so the
// answer of the proven-sessions routes carries the open-ask count the list shows, not a zero.
const projectRowQuery = `select * from (` + projectListQuery + `) listed where listed.key = $1`

// scanListedProject reads one row of projectListQuery or projectRowQuery. A stored list of gated
// steps may hold the retired `decisions` step until the decisions step rewrites it, and the
// database's check still admits it: the project is answered without it, by the list and by the
// route that answers one row alike.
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

// createProjectInput is the body of POST /api/v1/projects and of POST /api/v2/projects.
// DefaultAssignee is optional in the body and never optional in the row: a call that names none
// takes the person creating the project, and only a caller acting for nobody has to name one
// (createProjectFrom below).
type createProjectInput struct {
	Key             string       `json:"key" required:"true"`
	Name            string       `json:"name" required:"true"`
	DefaultAssignee string       `json:"default_assignee"`
	Actor           *model.Actor `json:"actor"`
}

// createdProject is the answer of POST /api/v1/projects: the project as created, and the default
// assignee the create stored, so the caller knows whom the project's unowned work lands on without
// a second read. /api/v1's project list leaves the default out: GET
// /api/v1/settings/project-default-assignees, which needs the person scope, is its one read of
// every project's default, so a credential that route refuses reads no default off the list
// either; GET /api/v2/projects adds it only under include=default_assignee, which needs the same
// scope. POST /api/v2/projects answers the same values in the shape GET /api/v2/projects lists a
// project in (createProjectV2). The project.created event carries the project alone.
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

// createProjectFrom creates the project input names, the work POST /api/v1/projects and POST
// /api/v2/projects both do once each has read its body. It returns the project as created and
// true, and each route writes its own answer of it; where the create fails it has written the
// refusal and returns false.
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
	projectDefault, err := projectDefaultAssigneeOf(r.Context(), s.deps.Store.Pool, actor, input.DefaultAssignee)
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
	var created createdProject
	var visibility string
	if err := tx.QueryRow(r.Context(), `
		insert into projects (key, name, default_assignee) values ($1, $2, $3)
		returning key, name, gated_steps, default_repo, proven_sessions, default_assignee, created_at, visibility
	`, input.Key, input.Name, projectDefault).Scan(
		&created.Key, &created.Name, &created.GatedSteps, &created.DefaultRepo, &created.ProvenSessions, &created.DefaultAssignee, &created.CreatedAt, &visibility); err != nil {
		// Each unique index's own branch answers a create that landed between the read of both
		// keys above and this insert.
		if state := store.ReadSQLState(err); state.Is(pgerrcode.UniqueViolation) && state.PgError().ConstraintName == projectsKeyIndex {
			writeError(w, r, apicode.ProjectExists, "a project with this key already exists")
			return createdProject{}, false
		}
		s.writeHandlerError(w, r, err)
		return createdProject{}, false
	}
	// The project's row of project_rank_orders is inserted in the create's transaction, so a create
	// whose row fails leaves no project and no event. The row names only the key; of this
	// release's reads, only the delivery-rank cutover's check (deliveryRankCutoverMade) takes it,
	// so the table stays until the release after the one that stops reading and writing it. The
	// table has no foreign key, so a row stored by hand for a key no project held refuses the
	// create.
	if _, err := tx.Exec(r.Context(), `insert into project_rank_orders (project_key) values ($1)`, created.Key); err != nil {
		if state := store.ReadSQLState(err); state.Is(pgerrcode.UniqueViolation) && state.PgError().ConstraintName == projectRankOrdersKeyIndex {
			writeError(w, r, apicode.ProjectExists, "a delivery-rank setting is already stored for this key, which no project held")
			return createdProject{}, false
		}
		s.writeHandlerError(w, r, err)
		return createdProject{}, false
	}
	// project.created's row carries the project's visibility after the create, which Legion's event
	// store reads (model.ProjectCreatedPayload); the answer carries none, as a project read does.
	event, err := s.appendEvent(r.Context(), tx, projectOwner(created.Key).event("project.created", actor,
		model.ProjectCreatedPayload{Project: created.Project, Visibility: visibility}))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return createdProject{}, false
	}
	// The answer carries the rank revision project.created stored, which the broker read in the
	// event's own statement, as a project read answers it.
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

// projectKeyRefusal refuses a project key, trimmed, that is not a project key: 400 INVALID_PROJECT.
func projectKeyRefusal(key string) error {
	if !projectKeyPattern.MatchString(key) {
		return errorf(apicode.InvalidProject, "%s", projectKeyProblem("key", key))
	}
	return nil
}

// projectNameRefusal refuses a project name, trimmed, that is empty, over the cap, or misleads its
// reader (projectNameProblem).
func projectNameRefusal(name string) error {
	if name == "" {
		return errorf(apicode.InvalidProject, "project name is required")
	}
	// Any bearer writes a name into the project list every dashboard reads, and no route renames a
	// project, so a name is capped as an issue title is and shows a reader what it says.
	if length := itemblocks.Units16(name); length > contracts.ProjectNameMax {
		return capExceededError("name", length, contracts.ProjectNameMax)
	}
	if problem := projectNameProblem(name); problem != "" {
		return errorf(apicode.InvalidProject, "%s", problem)
	}
	return nil
}

// projectDefaultAssigneeOf is the default assignee a project created by actor stores, read on q:
// the login named, trimmed, else the person actor acts for, each held to somebody who has signed
// in, or the refusal.
//
// Every project names a person. The column refuses nothing
// (store/migrations/20261111210103_projects_default_assignee_not_null.up.sql) because the chain
// that decides who an issue's question reaches ends here, so the default is resolved in two steps:
// the login the call names, then the person the creating credential acts for, which is
// actorPerson (issue_assignee.go), the step defaultAssignee opens with, read off the same actor.
//
// actingPerson is deliberately not called for it: it refuses a caller holding no `person` scope
// (server.go), and the create is scopeDeployment (its route file) - the deployment's own token
// creates projects, and that token holds no scope at all. Such a caller acts for nobody, so it must
// name the person itself, which is the refusal below. Whichever step answers, the login is held to
// somebody who has signed in, as PUT /api/v1/projects/{key}/default-assignee holds one: a typo
// never becomes a stored default, and neither does the owner a broker-issued token names, which the
// broker decides rather than the people table. A login the call names is quoted back in its refusal
// (allowedLogin); the person the credential acts for is not (allowedActingPerson), since that is the
// request's own identity rather than anything the caller typed.
func projectDefaultAssigneeOf(ctx context.Context, q queryer, actor model.Actor, named string) (string, error) {
	named = strings.TrimSpace(named)
	person, acts := actorPerson(actor)
	switch {
	case named != "":
		return allowedLogin(ctx, q, named)
	case acts && person != "":
		return allowedActingPerson(ctx, q, person)
	}
	return "", errorf(apicode.InvalidProject,
		"default_assignee is required: this credential acts for no person, so the call must name "+
			"the person a project's unowned work lands on")
}

// projectsKeyIndex and projectRankOrdersKeyIndex are the unique indexes a project create's inserts
// meet, the primary keys of projects (migration 0001_init) and project_rank_orders (migration
// 20261201141645_project_rank_order): each table's only unique index.
const (
	projectsKeyIndex          = "projects_pkey"
	projectRankOrdersKeyIndex = "project_rank_orders_pkey"
)

// heldProjectKeyRefusal refuses a project create of key, read on q, where a project holds it or a
// delivery-rank setting is stored for it, which no project held: the two rows whose unique indexes
// the create's inserts meet, 409 PROJECT_EXISTS.
func heldProjectKeyRefusal(ctx context.Context, q queryer, key string) error {
	var project, setting bool
	if err := q.QueryRow(ctx, `select exists (select 1 from projects where key = $1),
		exists (select 1 from project_rank_orders where project_key = $1)`, key).Scan(&project, &setting); err != nil {
		return fmt.Errorf("read whether the project key %s is held: %w", key, err)
	}
	switch {
	case project:
		return errorf(apicode.ProjectExists, "a project with this key already exists")
	case setting:
		return errorf(apicode.ProjectExists, "a delivery-rank setting is already stored for this key, which no project held")
	}
	return nil
}

// projectNameProblem refuses a project name that would mislead its reader: one holding a control
// character, one holding a bidi embedding, override or isolate (U+202A-U+202E, U+2066-U+2069), the
// controls a Trojan Source spoof reorders text with, and one with no visible character: no letter,
// number, punctuation or symbol other than the blank fillers U+115F, U+1160, U+3164, U+FFA0 and
// U+2800, and no code point Go's Unicode tables leave unassigned other than a noncharacter or a
// reserved default-ignorable (visibleCharacter). Every other format character and combining mark
// does visible work in real names and stays beside a visible one: the joiner inside an emoji, a
// flag's tag characters, a direction mark (U+200E, U+200F, U+061C) in mixed-direction text, a soft
// hyphen, an accent written as a combining mark. It answers "" for a name it takes.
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

// blankGlyphs are characters Unicode files as letters or symbols that render as blank space: the
// Hangul fillers (U+115F, U+1160, U+3164, U+FFA0, category Lo) and the Braille pattern blank
// (U+2800, So). A name of only these looks empty wherever it is shown.
var blankGlyphs = map[rune]bool{0x115F: true, 0x1160: true, 0x3164: true, 0xFFA0: true, 0x2800: true}

// visibleCharacter reports whether the character is one a reader sees: a letter, number,
// punctuation or symbol (Unicode L, N, P, S) other than the blank fillers, or a code point Go's
// Unicode tables leave unassigned (Cn), since a Unicode release newer than those tables may have
// made it a character the reader's device draws. Two kinds of unassigned code point are not
// visible: a noncharacter (U+FDD0-U+FDEF and each code point ending in FFFE or FFFF), which
// Unicode's stability policy guarantees is never assigned, and a reserved default-ignorable
// (U+2065, U+FFF0-U+FFF8, U+E0000-U+E0FFF), the ranges Unicode sets aside for characters that
// render as nothing; that reservation is Unicode's allocation practice, not a
// stability guarantee. The two property tables hold exactly those unassigned code points. A code
// point a future Unicode assigns outside them as whitespace or a format character counts as visible
// here until Go's tables learn it. Combining marks, format characters, private-use characters (Co)
// and whitespace are not visible. A surrogate (Cs) never reaches here: ranging over a Go string
// yields U+FFFD for invalid UTF-8, which an encoded surrogate is, and JSON decoding writes a lone
// surrogate escape as U+FFFD too.
func visibleCharacter(character rune) bool {
	switch {
	case unicode.In(character, unicode.L, unicode.N, unicode.P, unicode.S):
		return !blankGlyphs[character]
	case unicode.Is(unicode.Cn, character):
		return !unicode.In(character, unicode.Noncharacter_Code_Point, unicode.Other_Default_Ignorable_Code_Point)
	}
	return false
}
