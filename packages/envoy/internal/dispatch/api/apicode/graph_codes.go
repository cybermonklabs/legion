package apicode

import (
	"net/http"
)

var (
	// BlockIndexOwed means a route named a block of a document whose newest version has no
	// recorded block index and whose document_block_versions rows hold no version.
	// A rebuild-refs mark alone does not refuse a current version already recorded in
	// document_indexed_versions. Reconciliation indexes the owed version; no request does.
	//
	// A visible decision or reading can resolve through its non-gone store node while the
	// index is owed (api.owedBlock, refs.OwedBlockNode). A write with no typed-node pass can
	// leave an earlier node standing or a newly added block unstated; a references read also
	// requires that the owed version hold the block's text (api.blockWithText). Every other
	// block refuses, naming the document and owed version, with the reconciliation's period
	// as Retry-After (api.blockIndexOwedRetryAfter), not an indexing deadline.
	//
	// A version pin reads its historical block records, so a pin to an unrecorded owed
	// version is missing until that version is indexed. An invisible document gets the
	// route's missing-block answer. An invisible block of a visible owed document gets
	// this same refusal as an unknown block id, and the route's missing answer once indexed.
	// A block in another issue is missing only where the caller holds it to the route's
	// issue (api.FindNodeUnderIssue and api.owedBlock); references and other cross-issue
	// targets can return this refusal for it.
	//
	// refs.KeepUnchangedVersion owns the last-change rule for text read from the owed
	// version; refs.VersionTexts owns the bounded per-process parse cache. Neither indexes.
	BlockIndexOwed = both("BLOCK_INDEX_OWED", http.StatusConflict)
)

var (
	InvalidReference = both("INVALID_REFERENCE", http.StatusBadRequest)
)

var (
	ReferencesTimeout = both("REFERENCES_TIMEOUT", http.StatusServiceUnavailable)
)

var (
	// The refusals writeHandlerError answers from graphstore's write checks: both versions'
	// write paths reach writeHandlerError, so both answer each code alike.
	// AuthorNamesNobody refuses author-only visibility when graphstore.ProvesAuthor cannot
	// distinguish the credential's author, as with the deployment's shared bearer.
	AuthorNamesNobody = both("AUTHOR_NAMES_NOBODY", http.StatusForbidden)
	// InvalidAttributeValue refuses a node state or visibility outside the values the
	// attribute takes. graphstore.InvalidAttributeValueError names the attribute and values.
	InvalidAttributeValue = both("INVALID_ATTRIBUTE_VALUE", http.StatusBadRequest)
	// InvalidPointer refuses a tuple whose ends or target violate graphstore.pointerRules.
	// graphstore.InvalidPointerError names the tuple and its admitted targets.
	InvalidPointer = both("INVALID_POINTER", http.StatusBadRequest)
	// PointerAlreadyAsserted refuses a second lens kind or a move away from pre-mortem.
	// graphstore.PointerAlreadyAssertedError reveals nothing beneath the lens.
	PointerAlreadyAsserted = both("POINTER_ALREADY_ASSERTED", http.StatusConflict)
	SupertagNotHeld        = both("SUPERTAG_NOT_HELD", http.StatusConflict)
	// VisibilityNotAdmitted refuses author-only visibility for a kind whose readers do not
	// all bind the author predicate (graphstore.AdmitAuthorOnly and refs.nodeRegistry).
	VisibilityNotAdmitted = both("VISIBILITY_NOT_ADMITTED", http.StatusBadRequest)
	// VisibilityWiderThanParent refuses a project-visible node under or on an author-only
	// node. graphstore.VisibilityWiderThanParentError names both nodes; nothing is written.
	VisibilityWiderThanParent = both("VISIBILITY_WIDER_THAN_PARENT", http.StatusBadRequest)
)

var (
	// The refusals of the reasoning and node-state /api/v1 routes (#4193), which await their
	// /api/v2 routes (testdata/v1-awaiting-v2-routes.txt), so only /api/v1 answers them until
	// those routes land.
	AskHoldsState        = v1Only("ASK_HOLDS_STATE", http.StatusConflict)
	ConstraintInput      = v1Only("CONSTRAINT_INPUT", http.StatusBadRequest)
	FindingInput         = v1Only("FINDING_INPUT", http.StatusBadRequest)
	LensInput            = both("LENS_INPUT", http.StatusBadRequest)
	LensKindRequired     = both("LENS_KIND_REQUIRED", http.StatusBadRequest)
	NodeGone             = both("NODE_GONE", http.StatusConflict)
	NodeNotProposed      = both("NODE_NOT_PROPOSED", http.StatusConflict)
	NodeStateNotWritable = v1Only("NODE_STATE_NOT_WRITABLE", http.StatusConflict)
	PointerInput         = v1Only("POINTER_INPUT", http.StatusBadRequest)
	RiskInput            = v1Only("RISK_INPUT", http.StatusBadRequest)
	SettleNotPermitted   = both("SETTLE_NOT_PERMITTED", http.StatusForbidden)
	StateNotPermitted    = v1Only("STATE_NOT_PERMITTED", http.StatusForbidden)
)

var (
	// The refusals of POST /api/v2/issues/{key}/node-operations, which writes an issue's
	// requirement and check nodes (conversationnodes.Apply).
	NodeOperationInput   = v2Only("NODE_OPERATION_INPUT", http.StatusBadRequest)
	NodeNeedsSource      = v2Only("NODE_NEEDS_SOURCE", http.StatusBadRequest)
	NodeChanged          = v2Only("NODE_CHANGED", http.StatusConflict)
	NodeNotSettled       = v2Only("NODE_NOT_SETTLED", http.StatusConflict)
	NodeNotGone          = v2Only("NODE_NOT_GONE", http.StatusConflict)
	DeleteNotPermitted   = v2Only("DELETE_NOT_PERMITTED", http.StatusForbidden)
	RequirementHasChecks = both("REQUIREMENT_HAS_CHECKS", http.StatusConflict)
)
