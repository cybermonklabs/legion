// Package projects declares the operations on one project of Dispatch and on its sources, the repositories
// that it reads its architecture and its spec from. Package usecases of internal/dispatch/api holds the
// handlers (ProjectOperations).
package projects

import (
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("projects", routing.Policy{Versions: routing.OnlyV2})

var Read = routing.Declare(Operations, routing.Operation[ReadInput, Answer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/projects/{key}",
		Description: "One project. include adds its sources, its labels and its Legion daemon. " +
			"left_out names each member that the caller may not read: a limited member reads the key and what include adds, " +
			"and default_assignee needs the person scope, since it names a person.",
	},
	Policy: routing.Policy{
		Resource:      "projects",
		Kind:          routing.KindItem,
		Key:           "{key}",
		Caller:        routing.Caller{Kind: routing.CallerSignedIn},
		Sight:         routing.SightPath,
		OnRequestPool: true,
		Read:          routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Refusals:      []apicode.Refusal{undeclaredKey, projectMissing},
	},
})

var SetSource = routing.Declare(Operations, routing.Operation[SetSourceInput, SourceAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/projects/{key}/sources/{owner}/{repo}",
		Description: "Say what the project reads from a repository: its architecture, its spec or both, each from a branch. " +
			"The body names both, and null takes one away and leaves the other. Both null is 400 SOURCE_INPUT: DELETE takes the whole source away. " +
			"A part that is on and has the branch already stays as it is. For each other branch Dispatch first asks GitHub whether its app can read it: " +
			"a missing branch, a commit SHA, a relative ref (main~1, HEAD) and a refs/ path are 409 SOURCE_ACCESS, as a credential problem is, and then neither part is written. " +
			"A new branch for the architecture starts its imports afresh and keeps the components. An architecture that is taken away takes its components with it. " +
			"Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
	},
	Policy: sourceWrite(projectMissing, sourceInvalid, sourceUnreadable),
})

var RemoveSource = routing.Declare(Operations, routing.Operation[RemoveSourceInput, struct{}]{
	Huma: huma.Operation{
		Method:        http.MethodDelete,
		Path:          "/projects/{key}/sources/{owner}/{repo}",
		DefaultStatus: http.StatusNoContent,
		Description: "Take a repository away from the project's sources, its architecture with the components and its spec. " +
			"A bearer names its session in actor or in the key session. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
	},
	Policy: sourceWrite(projectMissing, sourceInvalid, sourceMissing, namesNoSession, sessionMismatch),
})

var (
	undeclaredKey    = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	ownerBusy        = apicode.Refusal{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull}
	projectMissing   = apicode.Refusal{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound}
	sourceInvalid    = apicode.Refusal{Condition: apicode.SourceInputInvalid, Code: apicode.SourceInput}
	sourceMissing    = apicode.Refusal{Condition: apicode.SourceMissing, Code: apicode.SourceNotFound}
	sourceUnreadable = apicode.Refusal{Condition: apicode.SourceUnreadable, Code: apicode.SourceAccess}
	namesNoSession   = apicode.Refusal{Condition: apicode.BearerNamesNoSession, Code: apicode.ActorKind}
	sessionMismatch  = apicode.Refusal{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch}
)

func sourceWrite(refusals ...apicode.Refusal) routing.Policy {
	return routing.Policy{
		Resource:  "sources",
		Kind:      routing.KindItem,
		Key:       "{owner}/{repo}",
		Caller:    routing.Caller{Kind: routing.CallerSettingsOrController},
		Sight:     routing.SightProjectSettings,
		Scope:     routing.ScopeProject,
		ProjectOf: routing.ProjectPathProject,
		Refusals:  append([]apicode.Refusal{undeclaredKey, ownerBusy}, refusals...),
	}
}

type ReadInput struct {
	routing.Chain
	Key     string   `path:"key"`
	Include []string `query:"include" enum:"sources,labels,daemon" doc:"Adds each member that it names."`
}

type SetSourceInput struct {
	routing.Chain
	Key   string `path:"key"`
	Owner string `path:"owner"`
	Repo  string `path:"repo"`
	Body  SourceChange
}

type RemoveSourceInput struct {
	routing.Chain
	Key   string `path:"key"`
	Owner string `path:"owner"`
	Repo  string `path:"repo"`
	Body  *SourceRemoval
}

type Answer struct{ Body Project }

type SourceAnswer struct{ Body Source }

type SourceChange struct {
	Architecture *SourceBranch `json:"architecture" required:"true" ornull:"true" doc:"The branch that the project imports its architecture from, or null for none."`
	Spec         *SourceBranch `json:"spec" required:"true" ornull:"true" doc:"The branch whose approved spec the project holds, or null for none."`
	Actor        *model.Actor  `json:"actor" doc:"The session that writes, for a caller with a bearer token."`
}

type SourceBranch struct {
	Branch string `json:"branch" required:"true" doc:"The name of a branch. The space around it is not kept."`
}

type SourceRemoval struct {
	Actor *model.Actor `json:"actor" doc:"The session that writes, for a caller with a bearer token."`
}

type Project struct {
	Key string `json:"key"`
	*Facts
	DefaultAssignee *string   `json:"default_assignee,omitempty" doc:"The email of the person a project's unowned work lands on: who an issue goes to that is created without an assignee and without unassigned=true, under no parent or under a parent with nobody on it, and who a question without a recipient on an unassigned issue reaches."`
	Sources         *[]Source `json:"sources,omitempty" nullable:"false" doc:"With include=sources, the repositories that the project reads, by name."`
	Labels          *[]string `json:"labels,omitempty" nullable:"false" doc:"With include=labels, each label of an open or closed issue of the project once, in the order of the project's issue list."`
	*DaemonPart
	LeftOut []string `json:"left_out,omitempty" nullable:"false" enum:"name,open_asks,gated_steps,default_repository,proven_sessions,created_at,default_assignee" doc:"The members that the caller may not read, which the answer does not hold. Absent where there are none."`
}

// Facts is embedded, so that the answer to a limited member can leave it out whole.
type Facts struct {
	Name              string    `json:"name" required:"false"`
	OpenAsks          int       `json:"open_asks" required:"false" doc:"The open asks on the project's open issues and its documents."`
	GatedSteps        []string  `json:"gated_steps" required:"false" nullable:"false" doc:"The steps of the design gate that the Legion deployment of the project gates, in its order."`
	DefaultRepository *string   `json:"default_repository,omitempty" doc:"The repository, owner/name, that an issue of the project resolves to when neither the issue nor an issue above it names one. Absent for none."`
	ProvenSessions    bool      `json:"proven_sessions" required:"false" doc:"Whether a role counts a writer's session only on a credential that proves it."`
	CreatedAt         time.Time `json:"created_at" required:"false"`
}

// DaemonPart is embedded, so that an answer can leave daemon out and can give it as null too.
type DaemonPart struct {
	Daemon *Daemon `json:"daemon" required:"false" ornull:"true" doc:"With include=daemon, the Legion daemon that the project's state is read from, or null where the project names none."`
}

type Daemon struct {
	StateURL  string      `json:"state_url"`
	CreatedBy model.Actor `json:"created_by" doc:"Who first named a daemon for the project."`
	UpdatedAt time.Time   `json:"updated_at"`
}

// Source is one repository of a project. It always names both parts.
type Source struct {
	Repo         string              `json:"repo" doc:"owner/name"`
	Architecture *SourceArchitecture `json:"architecture" ornull:"true" doc:"null where the project imports no architecture from the repository."`
	Spec         *SourceSpec         `json:"spec" ornull:"true" doc:"null where the project holds no spec of the repository."`
}

type SourceArchitecture struct {
	Branch     string      `json:"branch"`
	Enabled    bool        `json:"enabled"`
	CreatedBy  model.Actor `json:"created_by"`
	CreatedAt  time.Time   `json:"created_at"`
	LastSyncAt *time.Time  `json:"last_sync_at" doc:"null until the branch is imported."`
	LastCommit *string     `json:"last_commit"`
	LastError  *string     `json:"last_error"`
	Components int         `json:"components" doc:"How many components the project holds from the repository."`
}

type SourceSpec struct {
	Branch    string      `json:"branch"`
	Enabled   bool        `json:"enabled"`
	CreatedBy model.Actor `json:"created_by"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}
