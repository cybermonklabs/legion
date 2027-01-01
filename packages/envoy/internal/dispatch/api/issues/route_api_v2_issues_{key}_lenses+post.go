package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/lenses", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Invoke a lens on one visible node under its canonical owning issue: " +
			"{on, kind, verdict?, findings?, triggered_by?, visibility?}. The kind is an id from GET /api/v2/lens-kinds. " +
			"on is a dispatch:// address or a store address, including result/<uuid> for a recorded result. " +
			"A child issue and another issue's node use their own issue's key. A result uses its check's issue. " +
			"The answer carries the invocation, its findings and its author. An omitted visibility inherits the target's. " +
			"An unreadable target or trigger is 404 NOT_FOUND; a gone target is 409 NODE_GONE. " +
			"A document an earlier build marked deleted, and a node that stands on it or on one of its blocks, are " +
			"410 ARTIFACT_DELETED, naming who deleted the document and when; a lens invoked on the document before " +
			"its delete stays. " +
			"No event is appended and no delivery is sent.",
		Going:   goingapi.Declared{Row: "Run a lens on", Words: map[string]string{"kind": "lens", "on": "part", "triggered_by": "trigger"}, Example: "run the security lens on this issue"},
		Handler: (&Server{Server: s}).invokeLensV2, Resource: "lenses", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: LensInvocationInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: lensInvoked{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		WithholdsStoredSuccess: func(r *http.Request, stored []byte) (bool, error) {
			return withholdsStoredLensInvocation(s, r, stored)
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal,
			core.DocumentDeletedRefusal,
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound},
			{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
			{Condition: apicode.LensInputInvalid, Code: apicode.LensInput},
			{Condition: apicode.LensKindMissing, Code: apicode.LensKindRequired},
			{Condition: apicode.LensPointerInvalid, Code: apicode.InvalidPointer},
			{Condition: apicode.LensPointerAlreadyHeld, Code: apicode.PointerAlreadyAsserted},
			{Condition: apicode.LensTargetGone, Code: apicode.NodeGone},
			{Condition: apicode.LensVisibilityWider, Code: apicode.VisibilityWiderThanParent},
			{Condition: apicode.LensVisibilityInvalid, Code: apicode.InvalidAttributeValue},
			{Condition: apicode.AuthorProvedByNobody, Code: apicode.AuthorNamesNobody},
		},
		RefusalForm: core.RefusalProblem,
	}
})
