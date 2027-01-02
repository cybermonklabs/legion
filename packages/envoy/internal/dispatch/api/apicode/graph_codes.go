package apicode

import (
	"net/http"
)

var (
	// BlockIndexOwed's Retry-After is the wait for the pass and for one run of it, not an indexing deadline.
	BlockIndexOwed = both("BLOCK_INDEX_OWED", http.StatusConflict, "The document's newest version is not indexed yet, so a block of it cannot be named now and nothing was written. Retry after the seconds Retry-After gives. Where the route's Idempotency-Key keeps a 4xx, retry as a new request, since the same key gets this answer again; where it keeps none, as on the graph writes, the same key runs the request again.")
)

var (
	InvalidReference = both("INVALID_REFERENCE", http.StatusBadRequest, "A reference is invalid: for example it is missing, both to and from are given, it is not a dispatch:// reference of a kind the route takes, it names a kind the reference graph holds no node for, or it pins a block of a message.")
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
	AskHoldsState        = both("ASK_HOLDS_STATE", http.StatusConflict, "The node is the block of a question in a document, and the ask holds the question's state; the error names the ask, or says that no ask holds the question yet, and nothing is written.")
	ConstraintInput      = both("CONSTRAINT_INPUT", http.StatusBadRequest, "A constraint is neither a standard with its reference nor a measurement with its value and where it was taken; the error names the fields.")
	FindingInput         = both("FINDING_INPUT", http.StatusBadRequest, "A finding holds no text.")
	LensInput            = v2Only("LENS_INPUT", http.StatusBadRequest, "A lens names no node it is invoked on, or a finding of it holds no text.")
	LensKindRequired     = v2Only("LENS_KIND_REQUIRED", http.StatusBadRequest, "A lens names no kind; it carries exactly one, the id of a lens_kind node.")
	NodeGone             = both("NODE_GONE", http.StatusConflict, "The node is gone, and no write writes on it.")
	NodeNotProposed      = both("NODE_NOT_PROPOSED", http.StatusConflict, "The node is not proposed, and only a proposed node is settled; the error names the state it holds.")
	NodeStateNotWritable = both("NODE_STATE_NOT_WRITABLE", http.StatusConflict, "The node does not take the state asked for, such as gone on a block of a document, or any state on a block of a comment or on a recorded result; the error names the node, its state and the state asked for.")
	PointerInput         = both("POINTER_INPUT", http.StatusBadRequest, "A pointer names a kind or an action the route does not write, or no far end, or a from with an action other than retarget; the error names what it admits.")
	RiskInput            = both("RISK_INPUT", http.StatusBadRequest, "A risk leaves out its lens, its heading, its early warning or its prevention; the error names the field.")
	SettleNotPermitted   = both("SETTLE_NOT_PERMITTED", http.StatusForbidden, "The credential may not settle the node or take its settlement back; on a requirement, a check or a supersession of an issue both need approve, and so does marking an issue requirements_as_nodes.")
	StateNotPermitted    = both("STATE_NOT_PERMITTED", http.StatusForbidden, "The credential may not move the node to the state: a person alone takes a node to gone, and any other caller moves only a node it wrote into or out of proposed or settled.")
)

var (
	// The refusals of POST /api/v2/issues/{key}/node-operations, which writes an issue's
	// requirement and check nodes (conversationnodes.Apply).
	NodeOperationInput   = v2Only("NODE_OPERATION_INPUT", http.StatusBadRequest, "An op of the write is malformed, such as an unknown op or kind, or a field that op does not take; the error names the op and the fault, and nothing of the write is stored.")
	NodeNeedsSource      = v2Only("NODE_NEEDS_SOURCE", http.StatusBadRequest, "A requirement or a check would stand under a node that cannot be its source, such as a deleted comment, or a check under a requirement it does not serve, or a supersession names as its head no ask or comment of the issue that every reader sees, or the answer of an ask that holds none; the error names the node.")
	NodeChanged          = both("NODE_CHANGED", http.StatusConflict, "The node changed since the revision the op names, or the op names none and would replace what a person last wrote with approve. The answer carries the node and its current_revision: read the node and send that revision. An edit of the words of a comment or an ask is refused with it too, where the words changed since the words_revision the edit names; its answer carries the node and current_words_revision: read the words again and send that words_revision.")
	NodeNotSettled       = v2Only("NODE_NOT_SETTLED", http.StatusConflict, "The node is not settled, and only a settled node is unsettled; the error names the state it holds.")
	NodeNotGone          = v2Only("NODE_NOT_GONE", http.StatusConflict, "The node is not gone, and only a gone node is restored; the error names the state it holds.")
	NodeUnderItself      = v2Only("NODE_UNDER_ITSELF", http.StatusConflict, "The move would put the node under itself or under a node that stands below it; the error names the node, so choose an under outside the node's own branch.")
	DeleteNotPermitted   = v2Only("DELETE_NOT_PERMITTED", http.StatusForbidden, "The credential does not hold approve, and the requirement, check or supersession is not one it wrote itself that was never settled, or its delete is not one it wrote itself.")
	SupersessionExists   = v2Only("SUPERSESSION_EXISTS", http.StatusConflict, "The head of the branch has a supersession that is not gone, and a head takes one. The error names it: settle it to agree to it, or delete it before you create or restore another.")
	RequirementHasChecks = both("REQUIREMENT_HAS_CHECKS", http.StatusConflict, "The write would leave a check serving no requirement that is not gone. The answer carries the checks: delete or move them in the same write, or keep a requirement they serve.")
	InformedByUnreadable = v2Only("INFORMED_BY_UNREADABLE", http.StatusBadRequest, "informed_by names an ask, comment, message or constraint that is not of this issue, or that the writer cannot read; the error names that address; name only nodes of the issue that you can read.")
)

var (
	// The refusals of an issue that holds its requirements and checks as nodes alone
	// (graphstore.AttributeRequirementsAsNodes).
	IssueHoldsRequirementBlocks = v2Only("ISSUE_HOLDS_REQUIREMENT_BLOCKS", http.StatusConflict, "A current document of the issue still holds a requirement or a check block, so the issue is not marked requirements_as_nodes; the error names each block. Write each as a node and take the block out of its document, then mark the issue.")
	RequirementIsANode          = both("REQUIREMENT_IS_A_NODE", http.StatusBadRequest, "The issue holds its requirements and checks as nodes, and the write adds a requirement or a check block to one of its documents, so nothing was written; the error names the block and the command that writes it as a node.")
)
