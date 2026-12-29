package apicode

import (
	"net/http"
)

var (
	// BlockIndexOwed's Retry-After is the reconciliation period, not an indexing deadline.
	// Retry a keyed refusal as a new request under a new key; the old key replays its refusal.
	BlockIndexOwed = both("BLOCK_INDEX_OWED", http.StatusConflict, "The document's newest version is not indexed yet, so a block of it cannot be named now and nothing was written. Retry after the seconds Retry-After gives, as a new request: the same Idempotency-Key gets this answer again.")
)

var (
	InvalidReference = both("INVALID_REFERENCE", http.StatusBadRequest, "A reference is missing, both to and from are given, a reference is not a dispatch:// reference of a kind the route takes, names a kind the reference graph holds no node for, or pins a block of a message.")
)

var (
	ReferencesTimeout = both("REFERENCES_TIMEOUT", http.StatusServiceUnavailable, "The issue's reference closure ran past its time bound, so no reference was read. Try again later.")
)

var (
	// AuthorNamesNobody rejects a shared bearer for author-only content because two holders
	// of that credential cannot be distinguished.
	AuthorNamesNobody = both("AUTHOR_NAMES_NOBODY", http.StatusForbidden, "The write asks for author-only visibility under a credential that names nobody, such as the deployment's shared bearer, whose holders cannot be told apart.")

	InvalidAttributeValue = both("INVALID_ATTRIBUTE_VALUE", http.StatusBadRequest, "A node's state or visibility is outside the values that attribute takes; the error names the attribute and its values.")

	InvalidPointer = both("INVALID_POINTER", http.StatusBadRequest, "A pointer's ends or target break the graph's pointer rules, such as a lens kind that is no lens_kind node or a finding outside a lens; the error names what it admits.")
	// PointerAlreadyAsserted must reveal nothing beneath a lens the caller may not see.
	PointerAlreadyAsserted = both("POINTER_ALREADY_ASSERTED", http.StatusConflict, "The pointer is already held, such as a second kind for a lens, and the error reveals nothing beneath a lens the caller may not see.")
	SupertagNotHeld        = both("SUPERTAG_NOT_HELD", http.StatusConflict, "The store holds no supertag of a type the write's nodes have; the error names each type, and nothing of the write is stored.")
	// VisibilityNotAdmitted keeps author-only nodes out of kinds whose readers do not all
	// enforce the author predicate.
	VisibilityNotAdmitted = both("VISIBILITY_NOT_ADMITTED", http.StatusBadRequest, "Author-only visibility is not admitted for this kind of node, since not all of its readers enforce it.")

	VisibilityWiderThanParent = both("VISIBILITY_WIDER_THAN_PARENT", http.StatusBadRequest, "A project-visible node would stand under or on an author-only node; the error names both, and nothing is written.")
)

var (
	AskHoldsState        = v1Only("ASK_HOLDS_STATE", http.StatusConflict, "The node is an ask block, and its ask holds the question's state, not the block; write the state on the ask. Nothing was written.")
	ConstraintInput      = v1Only("CONSTRAINT_INPUT", http.StatusBadRequest, "The constraint's input does not have the shape a constraint takes.")
	FindingInput         = v1Only("FINDING_INPUT", http.StatusBadRequest, "A finding names no text.")
	LensInput            = both("LENS_INPUT", http.StatusBadRequest, "A lens names no node it is invoked on, or a finding of it holds no text.")
	LensKindRequired     = both("LENS_KIND_REQUIRED", http.StatusBadRequest, "A lens names no kind; it carries exactly one, the id of a lens_kind node.")
	NodeGone             = both("NODE_GONE", http.StatusConflict, "The node is gone, and no write writes on it.")
	NodeNotProposed      = v1Only("NODE_NOT_PROPOSED", http.StatusConflict, "Only a proposed node is settled, and this node is not proposed.")
	NodeStateNotWritable = v1Only("NODE_STATE_NOT_WRITABLE", http.StatusConflict, "The node takes no state of the kind asked: for example its state is live and the store keeps no node of it, it is a recorded result, or the store holds no row of it yet.")
	PointerInput         = v1Only("POINTER_INPUT", http.StatusBadRequest, "The pointer write is malformed: its kind is no pointer this route writes, its action is not append, retract or retarget, it names no far end, a retarget names no from, or an append or retract names one.")
	RiskInput            = v1Only("RISK_INPUT", http.StatusBadRequest, "A risk names no lens, heading, early_warning or prevention.")
	SettleNotPermitted   = v1Only("SETTLE_NOT_PERMITTED", http.StatusForbidden, "This credential may not settle the proposal: a person settles any proposal, and another caller only one whose author the credential proves.")
	StateNotPermitted    = v1Only("STATE_NOT_PERMITTED", http.StatusForbidden, "This credential may not make that move of the node's state: only a person moves a node to gone; into or out of proposed or settled, a person moves any node and another caller only a node whose author the credential proves.")
)
