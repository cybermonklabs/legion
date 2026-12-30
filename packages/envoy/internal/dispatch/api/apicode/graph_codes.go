package apicode

import (
	"net/http"
)

var (
	// BlockIndexOwed's Retry-After is the reconciliation period, not an indexing deadline.
	// Retry a keyed refusal as a new request under a new key; the old key replays its refusal.
	BlockIndexOwed = both("BLOCK_INDEX_OWED", http.StatusConflict)
)

var (
	InvalidReference = both("INVALID_REFERENCE", http.StatusBadRequest)
)

var (
	ReferencesTimeout = both("REFERENCES_TIMEOUT", http.StatusServiceUnavailable)
)

var (
	// AuthorNamesNobody rejects a shared bearer for author-only content because two holders
	// of that credential cannot be distinguished.
	AuthorNamesNobody = both("AUTHOR_NAMES_NOBODY", http.StatusForbidden)

	InvalidAttributeValue = both("INVALID_ATTRIBUTE_VALUE", http.StatusBadRequest)

	InvalidPointer = both("INVALID_POINTER", http.StatusBadRequest)
	// PointerAlreadyAsserted must reveal nothing beneath a lens the caller may not see.
	PointerAlreadyAsserted = both("POINTER_ALREADY_ASSERTED", http.StatusConflict)
	SupertagNotHeld        = both("SUPERTAG_NOT_HELD", http.StatusConflict)
	// VisibilityNotAdmitted keeps author-only nodes out of kinds whose readers do not all
	// enforce the author predicate.
	VisibilityNotAdmitted = both("VISIBILITY_NOT_ADMITTED", http.StatusBadRequest)

	VisibilityWiderThanParent = both("VISIBILITY_WIDER_THAN_PARENT", http.StatusBadRequest)
)

var (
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

var (
	// The refusal of GET /api/v2/issues/{key}/requirements?revision=<n> for a revision no approval
	// request and no review recorded (specanswer.ReadSnapshot).
	SnapshotNotStored = v2Only("SNAPSHOT_NOT_STORED", http.StatusNotFound)
	// The refusal of a review whose query_revision is not the revision of the issue's spec query
	// that the review would bind: the open approval request's, or with none the head's.
	SnapshotMoved = v2Only("SNAPSHOT_MOVED", http.StatusConflict)
)
