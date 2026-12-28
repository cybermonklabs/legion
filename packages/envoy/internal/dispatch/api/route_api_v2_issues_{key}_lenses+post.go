package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerStatesDerivedGraph},
		Method:     http.MethodPost, Pattern: "/issues/{key}/lenses", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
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
		Handler: s.invokeLensV2, Resource: "lenses", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: lensInvocationInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: lensInvoked{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,

		AuthorizeStoredAnswer: s.authorizeStoredLensInvocation,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			documentDeletedRefusal,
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
	}
})
