package projects

import (
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// List pages by offset, since its address was served before its operation and its callers page so.
var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/projects",
		Description: "The projects that the caller may read, by key. include=default_assignee adds who a project's unowned work lands on. " +
			"It needs the person scope (403 OAUTH_SCOPE_REQUIRED otherwise), since it names a person. limit=0 answers no project and how many there are.",
	},
	Policy: routing.Policy{
		Resource: "projects",
		Kind:     routing.KindCollection,
		Key:      "{key}",
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightOpenOnly,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		List:     resource.Bounds,
		Authorities: []routing.AuthorityRule{{
			Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "include"}, Value: "default_assignee", Scopes: routing.Scopes{model.ScopePerson},
		}},
		Refusals: resource.DecodedOffsetRefusals,
	},
})

type ListInput struct {
	routing.Chain
	resource.OffsetPage
	Include []string `query:"include" enum:"default_assignee" doc:"Adds each member that it names."`
}

type ListAnswer struct{ Body dispatchwire.Page[ProjectV2] }

// ProjectV2 is a project in the list, and the answer of a create and of a change. Project has the same members. It can
// leave them out for a limited member, who reads no list, so here each one that every project has is required.
type ProjectV2 struct {
	Key               string    `json:"key"`
	Name              string    `json:"name"`
	OpenAsks          int       `json:"open_asks" doc:"The open asks on the project's open issues and its documents."`
	GatedSteps        []string  `json:"gated_steps" doc:"The steps of the design gate that the Legion deployment of the project gates, in its order."`
	DefaultRepository *string   `json:"default_repository,omitempty" doc:"The repository, owner/name, that an issue of the project resolves to when neither the issue nor an issue above it names one. Absent for none."`
	ProvenSessions    bool      `json:"proven_sessions" doc:"Whether a role counts a writer's session only on a credential that proves it."`
	CreatedAt         time.Time `json:"created_at"`
	DefaultAssignee   *string   `json:"default_assignee,omitempty" doc:"The email of the person a project's unowned work lands on: who an issue goes to that is created without an assignee and without unassigned=true, under no parent or under a parent with nobody on it, and who a question without a recipient on an unassigned issue reaches."`
}
