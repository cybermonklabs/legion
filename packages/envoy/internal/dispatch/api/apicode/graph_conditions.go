package apicode

var (
	// ReferenceNodeMissing is a node named by its address, under which an issue, an ask, a comment, a
	// document's block or a lens can stand, that nothing holds or that the caller may not see.
	ReferenceNodeMissing = Condition{"reference node missing"}
	// ReferencedBlockIndexOwed is a reference read that needs an owed block index, a document write
	// whose new pointer needs a target or type an owed index may provide, or a pinned result request
	// whose check cannot yet be stamped with its current words.
	ReferencedBlockIndexOwed = Condition{"referenced block index owed"}
)

var (
	// ReferencesBudgetSpent is a read of an issue's references that spent its statement budget.
	ReferencesBudgetSpent = Condition{"references read budget spent"}
)

var (
	// ReferenceQueryInvalid is a reference read that names no reference, names neither or both of
	// to and from, or names one that is no dispatch:// reference: GET /api/v2/references,
	// /reference-targets and /block-links.
	ReferenceQueryInvalid = Condition{"reference query invalid"}
	// ReferenceReadsUnnamed is a read of several records that names no single read: GET
	// /api/v2/reference-reads with no read.
	ReferenceReadsUnnamed = Condition{"reference reads naming no read"}
)

// The conditions of who may see a node a write makes.
var (
	// VisibilityNotAdmittedForKind is a write that names a visibility the kind of node it writes
	// does not take: `author` on a comment (POST /api/v2/issues/{key}/comments and
	// /api/v2/artifacts/{id}/comments), since not every read of a comment binds the visibility
	// predicate.
	VisibilityNotAdmittedForKind = Condition{"visibility not admitted for the kind"}
	// CommentVisibilityInvalid is a comment whose visibility is a word outside project and author.
	CommentVisibilityInvalid = Condition{"comment visibility invalid"}
	// AuthorProvedByNobody is a write that keeps a node for its author, from a credential that
	// proves no author: the deployment's shared agent bearer.
	AuthorProvedByNobody = Condition{"author proved by nobody"}
)

// Conditions specific to the lens write and its whole-chain read.
var (
	LensInputInvalid        = Condition{"lens input invalid"}
	LensKindMissing         = Condition{"lens kind missing"}
	LensPointerInvalid      = Condition{"lens pointer invalid"}
	LensPointerAlreadyHeld  = Condition{"lens pointer already held"}
	LensTargetGone          = Condition{"lens target gone"}
	LensVisibilityWider     = Condition{"lens visibility wider than parent"}
	LensVisibilityInvalid   = Condition{"lens visibility invalid"}
	LensReadSelectorInvalid = Condition{"lens read selector invalid"}
)

// Conditions specific to the write of an issue's requirement and check nodes (POST
// /api/v2/issues/{key}/node-operations).
var (
	NodeOperationInvalid      = Condition{"node operation input invalid"}
	NodeSourceIneligible      = Condition{"node source ineligible"}
	NodeRevisionMoved         = Condition{"node revision moved"}
	NodeHeadSuperseded        = Condition{"second supersession of a head"}
	NodeMissing               = Condition{"requirement or check missing"}
	NodeHeldGone              = Condition{"requirement or check gone"}
	NodeHeldNotProposed       = Condition{"requirement or check not proposed"}
	NodeHeldNotSettled        = Condition{"requirement or check not settled"}
	NodeHeldNotGone           = Condition{"requirement or check not gone"}
	NodeSettleWithoutApprove  = Condition{"settle, unsettle or settled restore without approve"}
	NodeDeleteNotOwn          = Condition{"delete or restore of another's node without approve"}
	NodeCheckFieldInvalid     = Condition{"check field value outside its choices"}
	NodeCheckControlMissing   = Condition{"before_merge check without negative control"}
	RequirementChecksStranded = Condition{"checks left serving no requirement"}
	NodeUnderItsOwnTree       = Condition{"move under the node itself or a node beneath it"}
	// NodePostMissing is the ask or the comment that a move places, named by its address.
	NodePostMissing          = Condition{"ask or comment missing"}
	NodePostDeleted          = Condition{"comment deleted"}
	NodePostNotMovable       = Condition{"op other than move on an ask or a comment, or a move of a reply or of a post on a document's text"}
	NodeInformedByUnreadable = Condition{"informed_by names no node of the issue the writer reads"}
)

// Conditions specific to an issue that holds its requirements and checks as nodes alone (POST
// /api/v2/issues/{key}/requirements-as-nodes, and the document writes of such an issue).
var (
	RequirementsAsNodesWithoutApprove = Condition{"requirements-as-nodes mark without approve"}
	RequirementBlocksLeft             = Condition{"requirement or check block left in a current document"}
	RequirementBlockAdded             = Condition{"requirement or check block added to a document of an issue marked requirements_as_nodes"}
)

// Conditions specific to the writes of an issue's constraints, risks, findings, pointers and node
// states.
var (
	ConstraintInputInvalid  = Condition{"constraint input invalid"}
	RiskInputInvalid        = Condition{"risk input invalid"}
	FindingInputInvalid     = Condition{"finding input invalid"}
	PointerInputInvalid     = Condition{"pointer input invalid"}
	PointerRuleBroken       = Condition{"pointer outside the rule of its kind"}
	PointerAlreadyStands    = Condition{"pointer already standing"}
	WrittenNodeGone         = Condition{"written node or its parent gone"}
	VisibilityWiderThanLens = Condition{"visibility wider than the lens"}
	NodeAttributeInvalid    = Condition{"node state or visibility outside its values"}
	NodeNotAtProposed       = Condition{"settled node not at proposed"}
	SettleByOther           = Condition{"settle by neither a person nor the node's author"}
	StateMoveByOther        = Condition{"state move by neither a person nor the node's author"}
	NodeStateFixed          = Condition{"node state not writable"}
	AskBlockState           = Condition{"state of an ask block held by its ask"}
	NodeListStateUnnamed    = Condition{"node list without its state"}
)
