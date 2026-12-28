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

	// InvalidAttributeValue refuses a node state or visibility outside the values the
	// attribute takes. graphstore.InvalidAttributeValueError names the attribute and values.
	InvalidAttributeValue = both("INVALID_ATTRIBUTE_VALUE", http.StatusBadRequest)

	// InvalidPointer refuses a tuple whose ends or target violate graphstore.pointerRules.
	// graphstore.InvalidPointerError names the tuple and its admitted targets.
	InvalidPointer = both("INVALID_POINTER", http.StatusBadRequest)
	// PointerAlreadyAsserted must reveal nothing beneath a lens the caller may not see.
	PointerAlreadyAsserted = both("POINTER_ALREADY_ASSERTED", http.StatusConflict)
	// SupertagNotHeld refuses a node of a type the store holds no supertag row of: the message
	// names each type, and nothing of the write is stored.
	SupertagNotHeld = both("SUPERTAG_NOT_HELD", http.StatusConflict)
	// VisibilityNotAdmitted keeps author-only nodes out of kinds whose readers do not all
	// enforce the author predicate.
	VisibilityNotAdmitted = both("VISIBILITY_NOT_ADMITTED", http.StatusBadRequest)

	// VisibilityWiderThanParent refuses a project-visible node under or on an author-only
	// node. graphstore.VisibilityWiderThanParentError names both nodes; nothing is written.
	VisibilityWiderThanParent = both("VISIBILITY_WIDER_THAN_PARENT", http.StatusBadRequest)
)

var (
	AskHoldsState        = v1Only("ASK_HOLDS_STATE", http.StatusConflict)
	ConstraintInput      = v1Only("CONSTRAINT_INPUT", http.StatusBadRequest)
	FindingInput         = v1Only("FINDING_INPUT", http.StatusBadRequest)
	LensInput            = both("LENS_INPUT", http.StatusBadRequest)
	LensKindRequired     = both("LENS_KIND_REQUIRED", http.StatusBadRequest)
	NodeGone             = both("NODE_GONE", http.StatusConflict)
	NodeNotProposed      = v1Only("NODE_NOT_PROPOSED", http.StatusConflict)
	NodeStateNotWritable = v1Only("NODE_STATE_NOT_WRITABLE", http.StatusConflict)
	PointerInput         = v1Only("POINTER_INPUT", http.StatusBadRequest)
	RiskInput            = v1Only("RISK_INPUT", http.StatusBadRequest)
	SettleNotPermitted   = v1Only("SETTLE_NOT_PERMITTED", http.StatusForbidden)
	StateNotPermitted    = v1Only("STATE_NOT_PERMITTED", http.StatusForbidden)
)
