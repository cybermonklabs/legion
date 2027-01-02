// Package accessreads declares the reads with which the services beside Dispatch ask what a person or a project may reach.
package accessreads

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("access-reads", routing.Policy{})

var (
	writesNothing = routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}

	undeclaredKey        = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	valueInvalid         = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}
	projectMissing       = apicode.Refusal{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound}
	accessAccountMissing = apicode.Refusal{Condition: apicode.AccessAccountMissing, Code: apicode.AccessAccountRequired}
)

var Person = routing.Declare(Operations, routing.Operation[PersonInput, PersonAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/access/person",
		Description: "The member kind of a person: full, restricted, or none for a person whom Dispatch holds no row of. " +
			"held is false, since Dispatch holds no person's credentials, and as_of is the database's time of the read. " +
			"Only a service account that DISPATCH_ACCESS_ACCOUNTS names reads it.",
	},
	Policy: routing.Policy{
		Versions: routing.OnlyInternal,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.SecretsBroker}},
		Resource: "person", Kind: routing.KindSingleton,
		Caller:    routing.Caller{Kind: routing.CallerAccessAccount},
		Sight:     routing.SightOpenOnly,
		Read:      writesNothing,
		NoCommand: "program-only:access-reads",
		Refusals:  []apicode.Refusal{undeclaredKey, accessAccountMissing, {Condition: apicode.AccessPersonMissing, Code: apicode.InvalidInput}},
	},
	Answers: routing.AnswerForm{NoETag: "Its as_of is the database's now() of the read's own statement."},
})

var Membership = routing.Declare(Operations, routing.Operation[MembershipInput, MembershipAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/projects/{key}/membership",
		Description: "Whether a person may see the project, with the person's member kind and the project's owner, visibility and Slack channels. " +
			"Only a service account that DISPATCH_ACCESS_ACCOUNTS names reads it, of every project.",
	},
	Policy: routing.Policy{
		Versions: routing.OnlyInternal,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.SecretsBroker, routing.CtxMemory}},
		Resource: "membership", Kind: routing.KindSingleton,
		Caller: routing.Caller{Kind: routing.CallerAccessAccount},
		Sight:  routing.SightPath, FullMembersOnly: true, AccessAccountsReach: true,
		Read:      writesNothing,
		NoCommand: "program-only:access-reads",
		Refusals:  []apicode.Refusal{undeclaredKey, valueInvalid, projectMissing, accessAccountMissing},
	},
})

var Repositories = routing.Declare(Operations, routing.Operation[ProjectInput, RepositoriesAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/projects/{key}/repositories",
		Description: "The repositories that the project's issues and their pull requests are in. " +
			"The secrets broker holds a GitHub credential of the project to them. " +
			"Where a chain of parent issues is too deep or loops, the whole answer is an error, never a shorter list. " +
			"Only a service account that DISPATCH_PROJECT_REPOSITORY_READERS names reads it.",
	},
	Policy: routing.Policy{
		Versions: routing.OnlyInternal,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.SecretsBroker}},
		Resource: "repositories", Kind: routing.KindReport,
		Caller: routing.Caller{Kind: routing.CallerProjectRepositoryReader},
		Sight:  routing.SightPath, FullMembersOnly: true,
		Read:      writesNothing,
		NoCommand: "program-only:access-reads",
		Refusals: []apicode.Refusal{undeclaredKey, valueInvalid, projectMissing,
			{Condition: apicode.CallerReadsNoProjectRepositories, Code: apicode.ProjectRepositoryReaderRequired}},
	},
})

var Privacy = routing.Declare(Operations, routing.Operation[ProjectInput, PrivacyAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/projects/{key}/privacy",
		Description: "Whether the project is public, private, or about to become private, with the revision that a store acknowledges. " +
			"Only a service account that DISPATCH_PRIVACY_STORES names reads it.",
	},
	Policy: routing.Policy{
		Versions: routing.OnlyInternal,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.SessionDatabaseGuard}},
		Resource: "privacy", Kind: routing.KindSingleton,
		Caller: routing.Caller{Kind: routing.CallerPrivacyStore},
		Sight:  routing.SightPath, FullMembersOnly: true, PrivacyStoresReach: true,
		Read:         writesNothing,
		CacheControl: "no-store",
		NoCommand:    "program-only:access-reads",
		Refusals:     []apicode.Refusal{undeclaredKey, valueInvalid, projectMissing, {Condition: apicode.PrivacyStoreMissing, Code: apicode.PrivacyStoreRequired}},
	},
	Answers: routing.AnswerForm{NoETag: "A store needs the state of now."},
})

var ExclusionRoster = routing.Declare(Operations, routing.Operation[ProjectInput, ExclusionRosterAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/projects/{key}/exclusion-roster",
		Description: "The project's name and the emails of its explicit members: its owner, the people on its access list, and the members of the groups on it. " +
			"Only the service that DISPATCH_EXCLUSION_ROSTER_READERS names for the project reads it.",
	},
	Policy: routing.Policy{
		Versions: routing.OnlyInternal,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.CtxMemory}},
		Resource: "exclusion-roster", Kind: routing.KindReport,
		Caller: routing.Caller{Kind: routing.CallerExclusionRosterReader},
		Sight:  routing.SightPath, FullMembersOnly: true,
		Read:         writesNothing,
		CacheControl: "no-store",
		NoCommand:    "program-only:access-reads",
		Refusals: []apicode.Refusal{undeclaredKey, valueInvalid, projectMissing,
			{Condition: apicode.CallerProvesNoService, Code: apicode.ServiceCallerRequired},
			{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch}},
	},
	Answers: routing.AnswerForm{NoETag: "No cache may keep the members' addresses."},
})

type PersonInput struct {
	routing.Chain
	Person string `query:"person" doc:"The person's email. The read refuses a request that names none."`
}

type MembershipInput struct {
	routing.Chain
	Key    string `path:"key"`
	Person string `query:"person" allowEmptyValue:"true" doc:"The person's email. Without one, visible says whether the project is public."`
}

type ProjectInput struct {
	routing.Chain
	Key string `path:"key"`
}

type PersonAnswer struct{ Body model.PersonAnswer }

type MembershipAnswer struct{ Body model.AccessAnswer }

type RepositoriesAnswer struct{ Body ProjectRepositories }

type PrivacyAnswer struct{ Body ProjectPrivacy }

type ExclusionRosterAnswer struct{ Body ProjectExclusionRoster }

// ProjectRepositories are the repositories of a project.
type ProjectRepositories struct {
	Project      string   `json:"project"`
	Repositories []string `json:"repositories" nullable:"false" doc:"Each as owner/name in lower case, once, sorted byte by byte. An issue of any status counts with its own repository, or the nearest one above it in the project, or the project's default, and so does each pull request that is attributed to the issue or linked from it."`
}

// ProjectPrivacy is how far a project is on its way to private.
type ProjectPrivacy struct {
	Project  string `json:"project"`
	State    string `json:"state" enum:"public,preparing,private"`
	Revision int64  `json:"revision" doc:"The latest switch to private, or 0 where there was none."`
}

// ProjectExclusionRoster names the explicit members of a project. That a project is public adds nobody.
type ProjectExclusionRoster struct {
	Project string   `json:"project"`
	Name    string   `json:"name"`
	Emails  []string `json:"emails" nullable:"false" doc:"Each once, sorted byte by byte."`
}
