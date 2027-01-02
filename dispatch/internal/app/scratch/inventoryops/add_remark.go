package inventoryops

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

type NewRemark struct {
	Body string `json:"body"`
}

type Remark struct {
	ID    string `json:"id"`
	Issue string `json:"issue"`
	Body  string `json:"body"`
	By    string `json:"by"`
}

type AddRemarkInput struct {
	routing.Chain
	Issue string `path:"key"`
	Body  NewRemark
}

type AddRemarkOutput struct{ Body Remark }

var AddRemark = routing.Declare(Operations, routing.Operation[AddRemarkInput, AddRemarkOutput]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/issues/{key}/scratch-remarks", Description: "Add a remark to an issue.",
		DefaultStatus: http.StatusCreated,
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindCollection,
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: []apicode.Refusal{undeclaredKey, issueMissing},
	},
})
