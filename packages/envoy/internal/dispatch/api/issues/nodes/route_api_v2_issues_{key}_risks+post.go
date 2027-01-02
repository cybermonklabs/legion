package nodes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{
			Row:     "Record a pre-mortem risk on",
			Records: map[string]string{"lens": "GET /lenses?on=dispatch://{key}"},
			Example: "add a pre-mortem risk: the migration could lock the orders table, seen coming by slow checkouts, kept off by running it at night",
			Words: map[string]string{
				"lens": "pre-mortem lens", "heading": "risk", "early_warning": "early warning sign", "prevention": "prevention",
				"prevented_by": "check that prevents it",
			},
		},

		Method: http.MethodPost, Pattern: "/issues/{key}/risks", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Write one risk under a pre-mortem lens of the issue {lens, heading, early_warning, prevention, " +
			"prevented_by?, visibility?}: the failure it names, the sign it is seen coming by and what keeps it from " +
			"happening. prevented_by is the address of a check block that covers the risk, of any issue of the issue's " +
			"project. A field left blank is 400 RISK_INPUT. A lens the caller may not see under the issue, or a check the " +
			"caller may not see in any issue, is 404 NOT_FOUND, as one that does not exist; a gone lens is 409 NODE_GONE, " +
			"naming it. A lens of any kind but pre-mortem, a node that is no lens, and a prevented_by at a block that is no " +
			"check, at a check of another project or at a check of a retired document are 400 INVALID_POINTER. A visibility " +
			"other than project and author is 400 INVALID_ATTRIBUTE_VALUE, and author is 403 AUTHOR_NAMES_NOBODY on a " +
			"credential that proves no author. " +
			core.BlockIndexOwedDescription("A lens or a prevented_by that is a block", core.BlockIndexOwedResolved) +
			". A lens that stands on a deleted document is 410 ARTIFACT_DELETED, naming who deleted the document and when. " +
			"With no visibility the risk takes its lens's; visibility project under a lens reserved for its author is 400 " +
			"VISIBILITY_WIDER_THAN_PARENT, naming the risk and the lens. An issue that does not exist, and one the caller " +
			"may not see, are the same 404 ISSUE_NOT_FOUND. A refused write stores nothing, and the write appends no event. " +
			"Answers 201 with the risk: its address dispatch://risk/<uuid>, lens, heading, early_warning, prevention, " +
			"prevented_by (each check's address), author, created_at, state and visibility. Dispatch-Trees: 1 adds " +
			"heading_tree, early_warning_tree and prevention_tree.",
		Handler:  (&Server{Server: s}).writeRiskV2,
		Resource: "risks", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: riskInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: issuekit.RiskWritten{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		WithholdsStoredSuccess: func(r *http.Request, stored []byte) (bool, error) {
			return withholdsStoredRisk(s, r, stored)
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.DocumentDeletedRefusal, documentkit.IssueMissingRefusal,
			{Condition: apicode.RiskInputInvalid, Code: apicode.RiskInput},
			nodeMissingRefusal, writtenNodeGoneRefusal, nodeBlockIndexOwedRefusal, pointerRuleRefusal,
			visibilityWiderRefusal, nodeAttributeInvalidRefusal, authorProvedRefusal,
		},
	}
})
