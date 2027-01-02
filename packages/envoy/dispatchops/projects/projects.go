// Package projects declares the operations on one project of Dispatch, on its access and its people, and on its sources, the
// repositories that it reads its architecture and its spec from. In internal/dispatch/api package access holds the
// handlers of the patch, the access and the people, package checks those of the sources and package usecases the read of the project, each
// under ProjectOperations.
package projects

import (
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	projectwire "github.com/sjawhar/envoy/dispatchwire/projects"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// DefaultAssigneeText and DefaultRepositoryText are the words of each description that names these fields.
const DefaultAssigneeText = "the person a project's unowned work lands on: who an issue created without " +
	"unassigned=true or an assignee, by nobody, under no parent or under a parent with nobody on it, goes to, " +
	"and who a question without an explicit recipient on an unassigned issue reaches"

const DefaultRepositoryText = "the repository, owner/name, an issue of the project resolves to when neither " +
	"the issue nor an issue above it names one"

// Operations is the module's set.
var Operations = routing.NewSet("projects", routing.Policy{Versions: routing.OnlyV2})

var Read = routing.Declare(Operations, routing.Operation[ReadInput, Answer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/projects/{key}",
		Description: "One project. include adds its sources, its labels, its Legion daemon and the record of its Legion controller. " +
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
		Refusals:      []apicode.Refusal{inputInvalid, projectMissing},
	},
})

var SetSource = routing.Declare(Operations, routing.Operation[SetSourceInput, SourceAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/projects/{key}/sources/{owner}/{repo}",
		Description: "Say what the project reads from a repository: its architecture, its spec or both, each from a branch. " +
			"The body names both, and null takes one away and leaves the other. Both null is 400 INVALID_INPUT: DELETE takes the whole source away. " +
			"A part that is on and has the branch already stays as it is. For each other branch Dispatch first asks GitHub whether its app can read it: " +
			"a missing branch, a commit SHA, a relative ref (main~1, HEAD) and a refs/ path are 409 SOURCE_ACCESS, as a credential problem is, and then neither part is written. " +
			"502 GITHUB_UNREADABLE when GitHub does not answer that question, with Retry-After where a rate limit says how long, and then neither part is written. " +
			"A new branch for the architecture starts its imports afresh and keeps the components. An architecture that is taken away takes its components with it. " +
			"Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
	},
	Policy: sourceWrite(projectMissing, sourceUnreadable, githubUnanswered),
})

var RemoveSource = routing.Declare(Operations, routing.Operation[RemoveSourceInput, struct{}]{
	Huma: huma.Operation{
		Method:        http.MethodDelete,
		Path:          "/projects/{key}/sources/{owner}/{repo}",
		DefaultStatus: http.StatusNoContent,
		Description: "Take a repository away from the project's sources, its architecture with the components and its spec. " +
			"A bearer names its session in actor or in the key session. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
	},
	Policy: sourceWrite(projectMissing, sourceMissing, sessionMismatch),
})

var Patch = routing.Declare(Operations, routing.Operation[PatchInput, PatchedAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPatch,
		Path:   "/projects/{key}",
		Description: "Change a project, a " +
			"bearer naming its session in actor; a patch naming default_assignee or proven_sessions false from a " +
			"credential that holds the person scope is written as the person the credential acts for instead, with " +
			"the session that credential proved or the session query parameter names, and its actor is ignored. " +
			"default_assignee, default_repository, proven_sessions and daemon " +
			"are settings, so a body naming any of them at all, null included, needs the settings scope (403 " +
			"OAUTH_SCOPE_REQUIRED otherwise). Where the project's daemon runs under dispatch_token_broker with controller_p0 on, " +
			"which binds the controller for P0 and settings writes, the project's registered Legion controller writes default_assignee and " +
			"proven_sessions without the settings scope, on a broker credential that proves the controller's session, " +
			"for its own project alone; a controller replaced or cleared before the write commits is refused 403 " +
			"OAUTH_SCOPE_REQUIRED and nothing is written. default_assignee moves " + DefaultAssigneeText + " to another " +
			"person, the email of a person who has signed in (400 ASSIGNEE_NOT_ALLOWED otherwise), and appends " +
			"settings.project_default_assignee.updated naming the people; since a project always names a " +
			"person, the default cannot be cleared (null leaves it as it stands). gated_steps publishes the " +
			"design-gate steps the Legion deployment that serves the project gates, a list of decisions, criteria and " +
			"spec in the order it gates them or [] for none, which needs no scope: the deployment's daemon writes it at " +
			"every boot. default_repository sets " + DefaultRepositoryText + ": \"owner/name\" sets it, read " +
			"lowercase with one trailing .git trimmed, and null clears it. daemon names the Legion daemon that the " +
			"project's state is read from: {state_url} sets it, an absolute http(s) URL with a host, no path and no user, " +
			"password, query or fragment (400 INVALID_INPUT otherwise), and null takes it away and keeps what was " +
			"already read. A write of daemon appends no event, and the address that the project already has is a " +
			"write too: it sets updated_at, and the daemon's state is read whole again, unless a message already " +
			"holds that read. So it asks for a new read, as PUT /projects/{key}/legion/daemon does. " +
			"proven_sessions turns the project's " +
			"proven-sessions setting on (true) or off (false): with it on, a role-holder publication passes only on " +
			"a credential that proves legion-daemon:<project>, or legion-daemon:<P> of another project's daemon on a " +
			"broker token that names P (403 ROLE_HOLDER_NOT_PROVEN otherwise). Where the child-status rule applies, " +
			"setting a child to todo as architect requires both the architect's own credential and a holder published " +
			"with the daemon's proof. The same proof is needed for the architect exception when a child inherits " +
			"priority zero, and to record a result with a role. " +
			"After every Dispatch replica runs this release, restart the project's Legion daemon with its own " +
			"broker token. Wait for its boot publications to record proof for each issue with a live role claim " +
			"before enabling the setting. A token scoped to one project gets 403 PROJECT_SCOPE for a project that " +
			"does not exist and for a private project that it does not name or that the person it acts for does not see. The event of proven_sessions false names " +
			"its writer. A list, a default repository or a setting other than daemon that the project already holds changes " +
			"nothing and appends no event; another appends project.updated. A body that names none of the " +
			"fields with a value (a null default_assignee, gated_steps or proven_sessions names nothing; a null " +
			"default_repository or daemon clears it), a blank default_assignee, a step that is named twice and a " +
			"default_repository that is not a repository GitHub could hold are 400 INVALID_PROJECT. A field of another name, and a " +
			"value of another type or outside its list, are 400 INVALID_INPUT, which names the field. Every field is " +
			"written in one transaction. Answers the project as GET /api/v2/projects lists it, with default_assignee " +
			"and daemon each where the patch named it, daemon null where the project has none. 404 PROJECT_NOT_FOUND for a project that does not exist.",
	},
	Policy: routing.Policy{
		Resource: "projects",
		Kind:     routing.KindItem,
		Key:      "{key}",
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightProjectSettings,
		Authorities: append(routing.AnyoneChanges("gated_steps"),
			setting("default_assignee", routing.ControllerRule),
			setting("default_repository", routing.NoScopeRule),
			setting("proven_sessions", routing.ControllerRule),
			setting("daemon", routing.NoScopeRule)),
		Scope:     routing.ScopeProject,
		ProjectOf: routing.ProjectPathProject,
		Refusals:  []apicode.Refusal{inputInvalid, ownerBusy, projectMissing, projectInvalid, assigneeNotSignedIn},
	},
})

var ReadAccess = routing.Declare(Operations, routing.Operation[AccessInput, AccessAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/projects/{key}/access",
		Description: "Read who may see the project and who changes that: its owner, its visibility (public or private), " +
			"the people and groups its list names, the people it names who have not signed in, and its Slack channels. " +
			"A restricted member reads only their own entry and the owner's: `people` names at most the two of them, " +
			"and `groups`, `not_signed_in` and `slack_channels` are empty. `slack_channels_changed_at` is null. " +
			"A project the caller does not see is 404 PROJECT_NOT_FOUND, as a key no project holds. An administrator " +
			"(DISPATCH_ADMINS) signed in as themselves reads every project's record; an agent credential acting for one " +
			"reads the record of a project its own list names, and of any public project, as every full member's " +
			"credential does. The record is not the content: an administrator reads none of a private project's issues, " +
			"documents or sessions unless its list names them.",
	},
	Policy: routing.Policy{
		Resource:    "access",
		Kind:        routing.KindSingleton,
		Caller:      routing.Caller{Kind: routing.CallerPerson},
		Sight:       routing.SightPath,
		AdminsReach: true,
		Read:        routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Refusals:    []apicode.Refusal{projectMissing},
	},
})

var ChangeAccess = routing.Declare(Operations, routing.Operation[ChangeAccessInput, AccessAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/projects/{key}/access",
		Description: "Change the project's visibility, its owner, or both, in one write, as its owner or an administrator " +
			"(DISPATCH_ADMINS), each a full member. An administrator's agent credential writes only a project its own list " +
			"names, whatever its visibility; any other caller who sees the project is 403 PROJECT_OWNER_REQUIRED. " +
			"visibility public shows the project to every full member. visibility private hides it at once from everyone its list does not name, " +
			"and answers once Envoy holds the project as private too, some seconds later. When Envoy's list of private projects does not hold it " +
			"within 10 seconds, the project is private and the answer is 409 PRIVATE_LIST_BEHIND; the same request with a new Idempotency-Key waits again. " +
			"visibility private is refused 409 PRIVATE_SWITCH_UNAVAILABLE, with nothing changed, unless DISPATCH_PRIVATE_SWITCH names the project. " +
			"owner gives the project to a full member who has signed in (400 OWNER_NOT_ALLOWED otherwise). " +
			"A body that names neither is 400 PROJECT_ACCESS_INPUT. Each change appends project.access_changed naming the caller. " +
			"A value the project has already is no change and writes nothing, except that visibility public cancels a switch " +
			"to private that is not cancelled yet. Answers the project's access as the write left it.",
	},
	Policy: routing.Policy{
		Resource:    "access",
		Kind:        routing.KindSingleton,
		Caller:      routing.Caller{Kind: routing.CallerPersonApprove},
		Sight:       routing.SightPath,
		AdminsReach: true,
		OwnerRules:  []ownerrule.Rule{ownerrule.RecordsReachedProjects},
		Scope:       routing.ScopeProject,
		ProjectOf:   routing.ProjectPathProject,
		Refusals:    []apicode.Refusal{inputInvalid, ownerBusy, projectMissing, accessNotOwned, accessInvalid, ownerNotAllowed, switchUnavailable, privateListBehind},
	},
})

var ReadArchitecture = routing.Declare(Operations, routing.Operation[ArchitectureInput, ArchitectureAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/projects/{key}/architecture",
		Description: "A project's component tree with the work attached: " +
			"its sources' sync bookkeeping, each component with its source repository, " +
			"per-component counts and issue rows, the issues outside the model - unassigned or declared not " +
			"architectural - and in retired_links the issues whose links name a retired component, even one a live " +
			"component it links to still counts. With Dispatch-Trees: 1 each component's prose carries " +
			"its display tree. A read-only token may call it. 404 SOURCE_NOT_FOUND for a project with no architecture " +
			"source, 404 PROJECT_NOT_FOUND for a project that does not exist.",
	},
	Policy: routing.Policy{
		Resource: "architecture",
		Kind:     routing.KindReport,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightPath,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Refusals: []apicode.Refusal{projectMissing, projectHasNoSource},
	},
})

var SyncArchitecture = routing.Declare(Operations, routing.Operation[SyncArchitectureInput, SyncedArchitecture]{
	Huma: huma.Operation{
		Method: http.MethodPost,
		Path:   "/projects/{key}/architecture-syncs",
		Description: "Import a project's architecture sources now: repos names the sources to import, each " +
			"owner/name (400 SOURCE_INPUT for one that is not), and absent or [] imports the sources of the project. " +
			"Each source is imported whatever another's import recorded on its row, and each failure - an access " +
			"failure, a credential or branch problem, included - is on its own row's last_error, the previous " +
			"projection kept up; a failure that could not be recorded on its row is a 500, the sources after it not " +
			"imported where repos is named and the sources imported first where it is absent or []. " +
			"404 SOURCE_NOT_FOUND answers a named source the project " +
			"has no source from, naming it, before any is imported; a named source removed while the sync runs, naming " +
			"it, once the sources before it are imported; absent or [] on a project with none; and absent or [] on a " +
			"project whose every source is removed while the sync runs. An import stores the source's sync " +
			"bookkeeping and, on a change, its " +
			"components, and appends architecture.synced or architecture.sync_failed only when the source's state " +
			"changes. Answers 200 the sources imported in the order they were added: " +
			"components how many components the project holds from it. 404 PROJECT_NOT_FOUND for a project that does not exist.",
	},
	Policy: routing.Policy{
		Resource: "architecture-syncs",
		Kind:     routing.KindCollection,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightPath,
		// A second run finds what the first imported unchanged, and imports the rest.
		Resumes:   true,
		Scope:     routing.ScopeProject,
		ProjectOf: routing.ProjectPathProject,
		Refusals:  []apicode.Refusal{inputInvalid, projectMissing, syncInvalid, sourceMissing, projectHasNoSource},
	},
})

var AddPerson = routing.Declare(Operations, routing.Operation[PersonInput, AccessAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/projects/{key}/people/{email}",
		Description: "Name the person {email} on the project's list, as its owner or an administrator (DISPATCH_ADMINS), " +
			"each a full member; an administrator's agent credential writes only a project its own list names. " +
			"The person sees the project from then on, a restricted member included, once they have signed in. " +
			"A person the list names already stays as they were, and nothing is written. " +
			"An email that names nobody is 400 INVALID_INPUT, and a list of 500 already is 409 ACCESS_LIST_FULL. " +
			"Adding a person appends project.access_changed naming the caller. Answers the project's access.",
	},
	Policy: personWrite(accessListFull),
})

var RemovePerson = routing.Declare(Operations, routing.Operation[PersonInput, AccessAnswer]{
	Huma: huma.Operation{
		Method: http.MethodDelete,
		Path:   "/projects/{key}/people/{email}",
		Description: "Take the person {email} off the project's list, as its owner or an administrator (DISPATCH_ADMINS), " +
			"each a full member; an administrator's agent credential writes only a project its own list names. " +
			"A person the list does not name leaves it as it was. Taking off a restricted member owes the revocation of " +
			"their machine logins, which commits with the removal; while an approval of theirs is being relayed to the " +
			"secrets broker the removal is 409 MACHINE_LOGIN_APPROVAL_IN_FLIGHT and changes nothing. Appends " +
			"project.access_changed naming the caller, and answers the project's access.",
	},
	Policy: personRemoval(),
})

var (
	inputInvalid        = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}
	ownerBusy           = apicode.Refusal{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull}
	projectInvalid      = apicode.Refusal{Condition: apicode.ProjectInputInvalid, Code: apicode.InvalidProject}
	assigneeNotSignedIn = apicode.Refusal{Condition: apicode.AssigneeNotSignedIn, Code: apicode.AssigneeNotAllowed}
	projectMissing      = apicode.Refusal{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound}
	sourceMissing       = apicode.Refusal{Condition: apicode.SourceMissing, Code: apicode.SourceNotFound}
	githubUnanswered    = apicode.Refusal{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable}
	sourceUnreadable    = apicode.Refusal{Condition: apicode.SourceUnreadable, Code: apicode.SourceAccess}
	sessionMismatch     = apicode.Refusal{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch}
	accessNotOwned      = apicode.Refusal{Condition: apicode.AccessNotOwned, Code: apicode.ProjectOwnerRequired}
	accessListFull      = apicode.Refusal{Condition: apicode.AccessListAtCapacity, Code: apicode.AccessListFull}
	approvalInFlight    = apicode.Refusal{Condition: apicode.MachineApprovalPending, Code: apicode.MachineLoginApprovalInFlight}

	syncInvalid        = apicode.Refusal{Condition: apicode.SourceInputInvalid, Code: apicode.SourceInput}
	projectHasNoSource = apicode.Refusal{Condition: apicode.ProjectHasNoSource, Code: apicode.SourceNotFound}

	accessInvalid     = apicode.Refusal{Condition: apicode.AccessInputInvalid, Code: apicode.ProjectAccessInput}
	ownerNotAllowed   = apicode.Refusal{Condition: apicode.AccessOwnerNotAllowed, Code: apicode.OwnerNotAllowed}
	switchUnavailable = apicode.Refusal{Condition: apicode.PrivateSwitchOff, Code: apicode.PrivateSwitchUnavailable}
	privateListBehind = apicode.Refusal{Condition: apicode.PrivateListPending, Code: apicode.PrivateListBehind}
)

func setting(member string, alternative routing.ScopeRule) routing.AuthorityRule {
	return routing.AuthorityRule{
		Where: routing.AuthorityWhere{In: routing.PartBody, Name: member}, Scopes: routing.Scopes{model.ScopeSettings}, Alternative: alternative,
	}
}

func sourceWrite(refusals ...apicode.Refusal) routing.Policy {
	return routing.Policy{
		Resource:  "sources",
		Kind:      routing.KindItem,
		Key:       "{owner}/{repo}",
		Caller:    routing.Caller{Kind: routing.CallerSettingsOrController},
		Sight:     routing.SightProjectSettings,
		Scope:     routing.ScopeProject,
		ProjectOf: routing.ProjectPathProject,
		Refusals:  append([]apicode.Refusal{inputInvalid, ownerBusy}, refusals...),
	}
}

func personWrite(refusals ...apicode.Refusal) routing.Policy {
	return routing.Policy{
		Resource:    "people",
		Kind:        routing.KindItem,
		Key:         "{email}",
		Caller:      routing.Caller{Kind: routing.CallerPersonApprove},
		Sight:       routing.SightPath,
		AdminsReach: true,
		Scope:       routing.ScopeProject,
		ProjectOf:   routing.ProjectPathProject,
		Refusals:    append([]apicode.Refusal{inputInvalid, ownerBusy, projectMissing, accessNotOwned}, refusals...),
	}
}

func personRemoval() routing.Policy {
	policy := personWrite(approvalInFlight)
	policy.OwnerRules = []ownerrule.Rule{ownerrule.RecordsReachedProjects}
	return policy
}

type ReadInput struct {
	routing.Chain
	Key     string   `path:"key"`
	Include []string `query:"include" enum:"sources,labels,daemon,controller" doc:"Adds each member that it names."`
}

type PatchInput struct {
	routing.Chain
	Key  string `path:"key"`
	Body PatchProjectV2Input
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
	Body  *resource.ActorInput
}

type AccessInput struct {
	routing.Chain
	Key string `path:"key"`
}

type ChangeAccessInput struct {
	routing.Chain
	Key  string `path:"key"`
	Body ProjectAccessInput
}

type ArchitectureInput struct {
	routing.Chain
	Key string `path:"key"`
}

type SyncArchitectureInput struct {
	routing.Chain
	Key  string `path:"key"`
	Body *ArchitectureSyncV2Input
}

type PersonInput struct {
	routing.Chain
	Key   string `path:"key"`
	Email string `path:"email"`
}

type Answer struct{ Body Project }

type PatchedAnswer struct{ Body PatchedProjectV2 }

type SourceAnswer struct{ Body Source }

type AccessAnswer struct{ Body model.ProjectAccess }

type ArchitectureAnswer struct{ Body ArchitectureTreeRead }

type SyncedArchitecture struct{ Body SyncedSources }

// SyncedSources has a name of its own, since the list of the sources has the same page and is no write, whose answer can hold
// write_recipients.
type SyncedSources struct {
	dispatchwire.Page[model.ArchitectureSource]
}

// ArchitectureTreeRead is a project's component tree, with the display tree of each text beside the text.
type ArchitectureTreeRead struct {
	model.ArchitectureTree
	NotArchitectural []ArchitectureTreeNoneRead      `json:"not_architectural"`
	RetiredLinks     []model.ArchitectureTreeRetired `json:"retired_links"`
	Components       []ArchitectureComponentRead     `json:"components"`
}

type ArchitectureComponentRead struct {
	model.ArchitectureTreeComponent
	ProseTree displaymodel.DisplayTree `json:"prose_tree,omitempty"`
}

type ArchitectureTreeNoneRead struct {
	model.ArchitectureTreeNone
	ReasonTree displaymodel.DisplayTree `json:"reason_tree,omitempty"`
}

type ArchitectureSyncV2Input struct {
	// A body without repos imports every source, so a misspelled repos must be refused.
	_     struct{} `json:"-" additionalProperties:"false"`
	Repos []string `json:"repos"`
}

type ProjectAccessInput struct {
	_          struct{} `json:"-" additionalProperties:"false"`
	Owner      *string  `json:"owner,omitempty" doc:"The email of the full member, signed in, to give the project to."`
	Visibility *string  `json:"visibility,omitempty" enum:"public,private" doc:"public: every full member sees the project. private: its owner and the people its list names alone see it; refused 409 PRIVATE_SWITCH_UNAVAILABLE unless DISPATCH_PRIVATE_SWITCH names the project."`
}

type PatchProjectV2Input struct {
	// A misspelled field would be lost beside another one that is written.
	_ struct{} `json:"-" additionalProperties:"false"`
	projectwire.Patch
	DefaultAssignee   *string             `json:"default_assignee"`
	DefaultRepository *string             `json:"default_repository" doc:"A GitHub repository as \"owner/name\", or null for none."`
	ProvenSessions    *bool               `json:"proven_sessions"`
	Daemon            *ProjectDaemonInput `json:"daemon" ornull:"true" doc:"The Legion daemon that the project's state is read from, or null for none."`
	Actor             *model.Actor        `json:"actor"`
}

// ProjectDaemonInput is the Legion daemon that a patch of a project names.
type ProjectDaemonInput struct {
	StateURL string `json:"state_url" required:"true"`
}

// PatchedProjectV2 is a project after a patch, with its daemon where the patch names it.
type PatchedProjectV2 struct {
	ProjectV2
	*DaemonPart
}

// ProjectV2 is a project in the list of them.
type ProjectV2 struct {
	Key               string    `json:"key"`
	Name              string    `json:"name"`
	OpenAsks          int       `json:"open_asks"`
	GatedSteps        []string  `json:"gated_steps"`
	DefaultRepository *string   `json:"default_repository,omitempty"`
	ProvenSessions    bool      `json:"proven_sessions"`
	CreatedAt         time.Time `json:"created_at"`
	DefaultAssignee   *string   `json:"default_assignee,omitempty"`
}

type SourceChange struct {
	Architecture *SourceBranch `json:"architecture" required:"true" ornull:"true" doc:"The branch that the project imports its architecture from, or null for none."`
	Spec         *SourceBranch `json:"spec" required:"true" ornull:"true" doc:"The branch whose approved spec the project holds, or null for none."`
	Actor        *model.Actor  `json:"actor" doc:"The session that writes, for a caller with a bearer token."`
}

type SourceBranch struct {
	Branch string `json:"branch" required:"true" doc:"The name of a branch. The space around it is not kept."`
}

type Project struct {
	Key string `json:"key"`
	*Facts
	DefaultAssignee *string   `json:"default_assignee,omitempty" doc:"The email of the person a project's unowned work lands on: who an issue goes to that is created without an assignee and without unassigned=true, under no parent or under a parent with nobody on it, and who a question without a recipient on an unassigned issue reaches."`
	Sources         *[]Source `json:"sources,omitempty" nullable:"false" doc:"With include=sources, the repositories that the project reads, by name."`
	Labels          *[]string `json:"labels,omitempty" nullable:"false" doc:"With include=labels, each label of an open or closed issue of the project once, in the order of the project's issue list."`
	*DaemonPart
	*ControllerPart
	LeftOut []string `json:"left_out" nullable:"false" enum:"name,open_asks,gated_steps,default_repository,proven_sessions,created_at,default_assignee" doc:"The members that the caller may not read, which the answer does not hold."`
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

// LeftOutOfLimited is what left_out names for a limited member: each member of Facts, and default_assignee.
var LeftOutOfLimited = []string{"name", "open_asks", "gated_steps", "default_repository", "proven_sessions", "created_at", "default_assignee"}

// DaemonPart is embedded, so that an answer can leave daemon out and can give it as null too.
type DaemonPart struct {
	Daemon *Daemon `json:"daemon" required:"false" ornull:"true" doc:"With include=daemon, the Legion daemon that the project's state is read from, or null where the project names none."`
}

type Daemon struct {
	StateURL  string      `json:"state_url"`
	CreatedBy model.Actor `json:"created_by"`
	UpdatedAt time.Time   `json:"updated_at"`
}

// ControllerPart is embedded, so that an answer can leave controller out.
type ControllerPart struct {
	Controller Controller `json:"controller" required:"false" doc:"With include=controller, the record of the project's Legion controller."`
}

// Controller has the members of dispatchwire/legion.ProjectControllerRecord in its order, so that one converts to the other.
type Controller struct {
	Session       *string    `json:"session" doc:"The session that controls P0 writes, or null where no session holds that authority."`
	StatusSession *string    `json:"status_session" doc:"The registered controller for status writes, or null where no session holds that authority."`
	WrittenAt     *time.Time `json:"written_at" doc:"When session last changed, or null where it never has."`
	Revision      *int64     `json:"revision" minimum:"0" doc:"The highest daemon revision that was accepted, or null before the first publication. A manual clear does not change it."`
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
