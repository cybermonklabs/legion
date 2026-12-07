package api

import "github.com/sjawhar/envoy/internal/contracts"

// historicalTreeMember is one member of an object of the issue tree answered at a stored version
// (model.HistoricalIssueTreeRead): its class (contracts.HistoricalTreeMember*), the shape of the
// object it holds, or of each element where it holds a list of them, and the reason the version's
// records may not give it.
//
// A member of class required is always written, null where its type takes null and the version
// records none. One of class unknown is written where the version's records give it, and
// otherwise left out and named, by its concrete pointer, in Dispatch-As-Of-Absent. One of class
// inapplicable is left out where it does not apply to its object, and never named. One of class
// unknown_or_inapplicable is either; where the object, or the answer around it, shows which of
// the two, such as a requirement's checks, packages/contracts' reader of the answer
// (historicalTreeAbsentProblems) holds the answer to that one. One of class excluded is a member
// of a Go type the answer reuses that the contract never carries. The reason says why a member
// that can be unknown may be unknown, and why an excluded member is never carried; the others
// carry none.
type historicalTreeMember struct {
	class  string
	shape  string
	list   bool
	reason string
}

// historicalTreeShape is one object of the answer, by the Go type that writes it: its members by
// their JSON names, or, for an object written as one of several forms, those forms' shapes (arms).
type historicalTreeShape struct {
	members map[string]historicalTreeMember
	arms    []string
}

// historicalTreeRoot is the shape of the whole answer.
const historicalTreeRoot = "HistoricalIssueTreeRead"

// The reasons of historicalTreeShapes. Each names the record the version does not hold, for a
// member of the historical tree contract (packages/contracts/src/dispatch-api-history.ts).
const (
	historyReasonViewOf        = "No record pinned to the version, and no ancestry proved at its recording event, gives the issue's view."
	historyReasonRoleDocuments = "No record of the issue's documents at the version's boundary gives this role's document, and today's kind and role are no record of it."
	historyReasonIssueMembers  = "No record of the issue's own members at the version is proved."
	historyReasonTuples        = "Some applicable relation class has no complete history at the version's boundary, so no complete set of tuples is known."
	historyReasonRemaining     = "The answer's membership is incomplete, so no count of the nodes after the page is exact."
	historyReasonOlderComments = "The answer's comments are incomplete and no older admitted comment remains, so no position names the end of the comments."
	historyReasonBlockCount    = "No pinned version of the document, or no proof of its membership, gives its block count."
	historyReasonSupertag      = "No pinned or event record gives the type of a node that is no block of the version."
	historyReasonOwnership     = "No pinned record gives the issue the node belonged to at the version."
	historyReasonPlacement     = "No record pins the node's placement at the version: stored nesting proves a block's place in its document alone."
	historyReasonAuthor        = "No record attributes the node to its authors at the version; the version's authors are the document version's, not each block's."
	historyReasonNodeValue     = "No value of the node proved within the version's cut gives this member, and a block of the version is no proof of it."
	historyReasonMadeAt        = "No creation record linked to the node's identity is proved; the version's time is no block's creation."
	historyReasonPostMarks     = "No historical edit or deletion record of the post is proved at the version."
	historyReasonAttributes    = "The node's whole value map at the version is not recorded; its saved attributes stay in its text."
	historyReasonWords         = "No record of the node's whole words at the version is proved."
	historyReasonChain         = "The node's parent chain at the version is not proved."
	historyReasonDocumentOrder = "The role document's identity or its block order at the version is not proved."
	historyReasonAskWording    = "No trustworthy record gives the ask's wording at the version: a restore with no event can change it."
	historyReasonAskParts      = "No writer recorded the ids of an ask's parts."
	historyReasonAskAnswer     = "No event proves the ask's answered state at the version."
	historyReasonOwnWords      = "The decision's own words at the version are not recorded."
	historyReasonDecisionValue = "No saved attribute or qualified value gives this decision value at the version."
	historyReasonWordsChanged  = "No run of saved versions of the same block proves the version its words last changed in."
	historyReasonSettledAsks   = "No recorded from_ask linkage proves the asks the decision settled."
	historyReasonLinks         = "No original shaped event and version proves the decision's links or this member of one."
	historyReasonKeep          = "No Keep event proved within the version's cut gives the Keep, and today's Keep is no record of it."
	historyReasonKeptAt        = "A Keep event gives no kept_at: only the original kept_by record does."
	historyReasonReview        = "A Keep event holds no sum, and no recorded sum of the kept words is proved."
	historyReasonWaitingChange = "The decision's comments, their parentage, their times or its last Keep at the version are not all proved."
	historyReasonCheckWords    = "No saved version history proves the check's words or the version they last changed in."
	historyReasonResult        = "No immutable result record, or no recording or retraction event within the version's cut, gives this member."
	historyReasonPlanOrder     = "The global dependency closure, order or closed state at the version is not proved."
	historyReasonPlanValues    = "The task's saved values at the version are not recorded."
	historyReasonCoverage      = "No common recorded cut proves the serving relations, the checks and their states across documents."
	historyReasonTitle         = "No provenance-qualified event gives the session's stamped title; today's title is no record of it."
	historyReasonAnchor        = "No anchor record of the comment pinned to the version, or proved within its cut, gives the anchor."
	historyReasonAnchorBlock   = "An undated backfill wrote the anchor's block, so no record gives whether it named a block at the version."
	historyReasonOrphaned      = "An undated mutation of the anchor leaves its orphaned state at the version unknown."
	historyReasonOccurrence    = "No saved mark, and no unique match of the quote in a pinned block, gives which occurrence the anchor named."
	historyReasonContainer     = "The ancestry or the id of the anchor's containing block at the version is not proved."
	historyReasonAnchorNode    = "No record gives the anchored node's state, or the anchor's segments, at the version; the live anchor pool is no record of it."
	historyReasonBlockAnchor   = "Only a later undated backfill gives the block the ask's anchor names."
	historyReasonLinkedNode    = "No original record, event or version gives this member of the linked node at the version."
	historyReasonPin           = "No comparison of the pinned version with the version's cut is proved."
	historyReasonFrames        = "Only a run of the command bar carries frames, and no run is a decision's link target."
)

// historicalTreeShapes is the inventory of the answer's members: every member of every object
// model.HistoricalIssueTreeRead writes, by the name of the Go type that writes it.
// TestHistoricalTreeFieldInventory holds it to the Go types, and packages/contracts' schema of the
// answer (HistoricalIssueTreeAnswerSchema) to the inventory, through the fixture the test writes.
var historicalTreeShapes = map[string]historicalTreeShape{
	historicalTreeRoot: {members: map[string]historicalTreeMember{
		"issue":           historyRequired(),
		"view":            historyRequired(),
		"version":         historyRequired(),
		"converted":       historyRequired(),
		"tree":            historyRequired(),
		"history":         historyRequired().of("HistoricalTreeHistory"),
		"view_of":         historyUnknown(historyReasonViewOf),
		"documents":       historyUnknown(historyReasonRoleDocuments).of("HistoricalTreeDocuments"),
		"nodes":           historyRequired().listOf("HistoricalTreeNode"),
		"document_nodes":  historyUnknownOrInapplicable(historyReasonBlockCount).listOf("HistoricalTreeDocumentNode"),
		"tuples":          historyUnknown(historyReasonTuples).listOf("HistoricalTreeTuple"),
		"cursor":          historyRequired(),
		"remaining":       historyUnknownOrInapplicable(historyReasonRemaining),
		"comments_before": historyUnknown(historyReasonOlderComments),
	}},
	"HistoricalTreeHistory": {members: map[string]historicalTreeMember{
		"content":    historyRequired(),
		"boundary":   historyRequired(),
		"membership": historyRequired(),
		"incomplete": historyRequired().listOf("HistoricalTreeIncomplete"),
	}},
	"HistoricalTreeIncomplete": {members: map[string]historicalTreeMember{
		"part":   historyRequired(),
		"reason": historyRequired(),
	}},
	"HistoricalTreeDocuments": {members: map[string]historicalTreeMember{
		"spec":         historyUnknown(historyReasonRoleDocuments),
		"verification": historyUnknown(historyReasonRoleDocuments),
		"plan":         historyUnknown(historyReasonRoleDocuments),
	}},
	"HistoricalTreeDocumentNode": {members: map[string]historicalTreeMember{
		"artifact_id": historyRequired(),
		"slug":        historyRequired(),
		"block_count": historyUnknown(historyReasonBlockCount),
	}},
	"HistoricalTreeTuple": {members: map[string]historicalTreeMember{
		"kind": historyRequired(),
		"from": historyRequired().of("HistoricalTreeEnd"),
		"to":   historyRequired().of("HistoricalTreeEnd"),
	}},
	"HistoricalTreeEnd": {members: map[string]historicalTreeMember{
		"kind": historyRequired(),
		"id":   historyRequired(),
	}},
	"HistoricalTreeNode": {members: map[string]historicalTreeMember{
		"kind":            historyRequired(),
		"id":              historyRequired(),
		"block_id":        historyInapplicable(),
		"supertag":        historyUnknown(historyReasonSupertag),
		"issue":           historyUnknownOrInapplicable(historyReasonOwnership),
		"read_only":       historyInapplicable(),
		"role":            historyRequired(),
		"parent":          historyUnknown(historyReasonPlacement).of("HistoricalTreeParent"),
		"rank":            historyUnknown(historyReasonPlacement),
		"placement_seq":   historyUnknown(historyReasonPlacement),
		"author":          historyUnknown(historyReasonAuthor).listOf("Actor"),
		"state":           historyUnknown(historyReasonNodeValue),
		"visibility":      historyUnknown(historyReasonNodeValue),
		"made_at":         historyUnknown(historyReasonMadeAt),
		"edited_at":       historyUnknownOrInapplicable(historyReasonPostMarks),
		"deleted_at":      historyUnknownOrInapplicable(historyReasonPostMarks),
		"deleted_by":      historyUnknownOrInapplicable(historyReasonPostMarks).of("Actor"),
		"attributes":      historyUnknown(historyReasonAttributes),
		"text":            historyUnknown(historyReasonWords),
		"text_tree":       historyUnknownOrInapplicable(historyReasonWords),
		"no_conversation": historyUnknownOrInapplicable(historyReasonChain),
		"document":        historyUnknownOrInapplicable(historyReasonDocumentOrder).of("HistoricalTreeDocument"),
		"ask":             historyUnknownOrInapplicable(historyReasonAskWording).of("HistoricalTreeAsk"),
		"decision":        historyUnknownOrInapplicable(historyReasonOwnWords).of("HistoricalTreeDecision"),
		"result":          historyUnknownOrInapplicable(historyReasonResult).of("HistoricalTreeResult"),
		"check":           historyUnknownOrInapplicable(historyReasonCheckWords).of("HistoricalTreeCheck"),
		"plan":            historyUnknownOrInapplicable(historyReasonPlanOrder).of("HistoricalTreePlan"),
		"checks":          historyUnknownOrInapplicable(historyReasonCoverage),
		"title":           historyUnknownOrInapplicable(historyReasonTitle),
		"anchor":          historyUnknownOrInapplicable(historyReasonAnchor).of("HistoricalTreeAnchor"),
		"block_anchor":    historyUnknownOrInapplicable(historyReasonBlockAnchor).of("HistoricalTreeBlockAnchor"),
		"converted":       historyUnknownOrInapplicable(historyReasonIssueMembers),
		"tree":            historyUnknownOrInapplicable(historyReasonIssueMembers),
		"view_of":         historyUnknownOrInapplicable(historyReasonViewOf),
		"documents":       historyUnknownOrInapplicable(historyReasonRoleDocuments).of("HistoricalTreeDocuments"),
	}},
	"HistoricalTreeParent": {members: map[string]historicalTreeMember{
		"kind":       historyRequired(),
		"id":         historyRequired(),
		"supertag":   historyUnknown(historyReasonSupertag),
		"first_line": historyUnknown(historyReasonWords),
		"issue":      historyUnknownOrInapplicable(historyReasonOwnership),
	}},
	"HistoricalTreeDocument": {members: map[string]historicalTreeMember{
		"artifact_id": historyRequired(),
		"slug":        historyRequired(),
		"position":    historyUnknown(historyReasonDocumentOrder),
	}},
	"HistoricalTreeAsk": {members: map[string]historicalTreeMember{
		"options":     historyUnknown(historyReasonAskWording).listOf("AskOption"),
		"urgency":     historyUnknown(historyReasonAskWording),
		"multiple":    historyUnknown(historyReasonAskWording),
		"answer":      historyUnknown(historyReasonAskAnswer),
		"answer_tree": historyUnknownOrInapplicable(historyReasonAskAnswer),
		"selected":    historyUnknown(historyReasonAskAnswer),
		"answered_by": historyUnknown(historyReasonAskAnswer),
		"answered_at": historyUnknown(historyReasonAskAnswer),
	}},
	"AskOption": {members: map[string]historicalTreeMember{
		"id":          historyUnknown(historyReasonAskParts),
		"label":       historyUnknown(historyReasonAskWording),
		"description": historyUnknownOrInapplicable(historyReasonAskWording),
	}},
	"HistoricalTreeDecision": {members: map[string]historicalTreeMember{
		"block_id":           historyRequired(),
		"heading":            historyRequired(),
		"ref":                historyRequired(),
		"text":               historyUnknown(historyReasonOwnWords),
		"text_tree":          historyUnknownOrInapplicable(historyReasonOwnWords),
		"text_sha256":        historyUnknown(historyReasonOwnWords),
		"kind":               historyRequired(),
		"unsure":             historyUnknown(historyReasonDecisionValue),
		"replaced":           historyUnknown(historyReasonDecisionValue),
		"asks":               historyUnknown(historyReasonSettledAsks),
		"links":              historyUnknown(historyReasonLinks).listOf("DecisionLink"),
		"changed_version":    historyUnknown(historyReasonWordsChanged),
		"changed_at":         historyUnknown(historyReasonWordsChanged),
		"kept":               historyUnknown(historyReasonKeep).of("DecisionKeep"),
		"waiting_review":     historyUnknown(historyReasonReview),
		"uncertainty":        historyUnknown(historyReasonDecisionValue),
		"uncertainty_reason": historyUnknown(historyReasonDecisionValue),
		"waiting_change":     historyUnknown(historyReasonWaitingChange).of("HistoricalTreeWaitingChange"),
	}},
	"DecisionLink": {members: map[string]historicalTreeMember{
		"from_block":         historyUnknown(historyReasonLinks),
		"to":                 historyRequired().of("GraphNode"),
		"created_version":    historyUnknown(historyReasonLinks),
		"created_at":         historyUnknown(historyReasonLinks),
		"stale":              historyUnknown(historyReasonLinks),
		"changed_since_tie":  historyUnknown(historyReasonLinks),
		"event":              historyUnknownOrInapplicable(historyReasonLinks),
		"text_changed_event": historyUnknownOrInapplicable(historyReasonLinks),
		"text_changed_at":    historyUnknownOrInapplicable(historyReasonLinks),
	}},
	"GraphNode": {members: map[string]historicalTreeMember{
		"kind":            historyRequired(),
		"id":              historyRequired(),
		"block_id":        historyUnknownOrInapplicable(historyReasonLinkedNode),
		"issue_key":       historyUnknownOrInapplicable(historyReasonLinkedNode),
		"project":         historyUnknownOrInapplicable(historyReasonLinkedNode),
		"ref":             historyUnknownOrInapplicable(historyReasonLinkedNode),
		"document":        historyUnknownOrInapplicable(historyReasonLinkedNode),
		"changed_version": historyUnknownOrInapplicable(historyReasonLinkedNode),
		"made_by":         historyUnknown(historyReasonLinkedNode).listOf("Actor"),
		"made_at":         historyUnknown(historyReasonLinkedNode),
		"changed_by":      historyUnknown(historyReasonLinkedNode).listOf("Actor"),
		"changed_at":      historyUnknown(historyReasonLinkedNode),
		"edited_at":       historyUnknownOrInapplicable(historyReasonLinkedNode),
		"deleted_at":      historyUnknownOrInapplicable(historyReasonLinkedNode),
		"deleted_by":      historyUnknownOrInapplicable(historyReasonLinkedNode).of("Actor"),
		"parent":          historyUnknown(historyReasonLinkedNode).of("NodeParent"),
		"parent_version":  historyUnknown(historyReasonLinkedNode),
		"state":           historyUnknown(historyReasonLinkedNode),
		"visibility":      historyUnknown(historyReasonLinkedNode),
		"text":            historyUnknownOrInapplicable(historyReasonLinkedNode),
		"pin":             historyUnknownOrInapplicable(historyReasonPin).of("BlockPin"),
		"frames":          historyExcluded(historyReasonFrames),
	}},
	"NodeParent": {members: map[string]historicalTreeMember{
		"kind": historyRequired(),
		"id":   historyRequired(),
		"ref":  historyInapplicable(),
	}},
	"BlockPin": {members: map[string]historicalTreeMember{
		"version":         historyRequired(),
		"ref":             historyRequired(),
		"text":            historyUnknown(historyReasonLinkedNode),
		"state":           historyUnknown(historyReasonPin),
		"removed_version": historyUnknownOrInapplicable(historyReasonPin),
	}},
	"DecisionKeep": {members: map[string]historicalTreeMember{
		"artifact_id":     historyRequired(),
		"block_id":        historyRequired(),
		"changed_version": historyRequired(),
		"kept_by":         historyRequired(),
		"kept_at":         historyUnknown(historyReasonKeptAt),
	}},
	"HistoricalTreeWaitingChange": {members: map[string]historicalTreeMember{
		"comment_id": historyRequired(),
		"created_at": historyRequired(),
	}},
	"HistoricalTreeResult": {members: map[string]historicalTreeMember{
		"verdict":       historyUnknown(historyReasonResult),
		"retracted":     historyUnknownOrInapplicable(historyReasonResult).of("CheckResultRetracted"),
		"check_version": historyUnknown(historyReasonResult),
		"check_sha256":  historyUnknown(historyReasonResult),
	}},
	"CheckResultRetracted": {members: map[string]historicalTreeMember{
		"reason":     historyRequired(),
		"actor":      historyRequired().of("Actor"),
		"created_at": historyRequired(),
	}},
	"HistoricalTreeCheck": {members: map[string]historicalTreeMember{
		"text_sha256":     historyUnknown(historyReasonCheckWords),
		"changed_version": historyUnknown(historyReasonCheckWords),
	}},
	"HistoricalTreePlan": {members: map[string]historicalTreeMember{
		"position": historyUnknown(historyReasonPlanOrder),
		"needs":    historyUnknown(historyReasonPlanOrder).listOf("HistoricalTreeNeed"),
		"size":     historyUnknownOrInapplicable(historyReasonPlanValues),
		"skills":   historyUnknown(historyReasonPlanValues),
		"docs":     historyUnknown(historyReasonPlanValues),
		"cycle":    historyUnknown(historyReasonPlanOrder),
		"start":    historyUnknownOrInapplicable(historyReasonPlanOrder).of("HistoricalTreePlan"),
		"done":     historyUnknownOrInapplicable(historyReasonPlanOrder).of("HistoricalTreePlan"),
	}},
	"HistoricalTreeNeed": {members: map[string]historicalTreeMember{
		"kind": historyRequired(),
		"id":   historyRequired(),
		"half": historyUnknownOrInapplicable(historyReasonPlanOrder),
	}},
	"HistoricalTreeAnchor": {arms: []string{"HistoricalTreeDocumentAnchor", "HistoricalTreeNodeAnchor"}},
	"HistoricalTreeDocumentAnchor": {members: map[string]historicalTreeMember{
		"artifact_id":       historyRequired(),
		"block_id":          historyUnknown(historyReasonAnchorBlock),
		"mark_id":           historyRequired(),
		"version":           historyRequired(),
		"quote":             historyRequired(),
		"orphaned":          historyUnknown(historyReasonOrphaned),
		"occurrence":        historyUnknownOrInapplicable(historyReasonOccurrence),
		"container_node_id": historyUnknownOrInapplicable(historyReasonContainer),
	}},
	"HistoricalTreeNodeAnchor": {members: map[string]historicalTreeMember{
		"node":       historyRequired().of("HistoricalTreeAnchorNode"),
		"quote":      historyRequired(),
		"occurrence": historyUnknown(historyReasonAnchorNode),
		"orphaned":   historyUnknown(historyReasonAnchorNode),
		"segments":   historyUnknownOrInapplicable(historyReasonAnchorNode).listOf("HistoricalTreeSegment"),
	}},
	"HistoricalTreeAnchorNode": {members: map[string]historicalTreeMember{
		"kind":  historyRequired(),
		"id":    historyRequired(),
		"state": historyUnknown(historyReasonAnchorNode),
	}},
	"HistoricalTreeSegment": {members: map[string]historicalTreeMember{
		"block": historyRequired(),
		"from":  historyRequired(),
		"to":    historyRequired(),
	}},
	"HistoricalTreeBlockAnchor": {members: map[string]historicalTreeMember{
		"artifact_id": historyRequired(),
		"block_id":    historyRequired(),
	}},
	// An actor is copied as it was recorded: each optional member it lacks stays left out, and none
	// is ever unknown on its own; an actor no record gives is the unknown member holding it.
	"Actor": {members: map[string]historicalTreeMember{
		"kind":    historyRequired(),
		"id":      historyRequired(),
		"origin":  historyInapplicable().of("ActorOrigin"),
		"owner":   historyInapplicable(),
		"service": historyInapplicable(),
		"project": historyInapplicable(),
		"act":     historyInapplicable().of("ActorAct"),
		"proven":  historyInapplicable(),
	}},
	"ActorOrigin": {members: map[string]historicalTreeMember{
		"host":          historyInapplicable(),
		"machine":       historyInapplicable(),
		"cwd":           historyInapplicable(),
		"tmux":          historyInapplicable(),
		"pane":          historyInapplicable(),
		"session_title": historyInapplicable(),
	}},
	"ActorAct": {members: map[string]historicalTreeMember{
		"session":        historyInapplicable(),
		"session_proven": historyInapplicable(),
		"token_id":       historyInapplicable(),
		"token_name":     historyInapplicable(),
		"scopes":         historyInapplicable(),
	}},
}

func historyRequired() historicalTreeMember {
	return historicalTreeMember{class: contracts.HistoricalTreeMemberRequired}
}

func historyUnknown(reason string) historicalTreeMember {
	return historicalTreeMember{class: contracts.HistoricalTreeMemberUnknown, reason: reason}
}

func historyInapplicable() historicalTreeMember {
	return historicalTreeMember{class: contracts.HistoricalTreeMemberInapplicable}
}

func historyUnknownOrInapplicable(reason string) historicalTreeMember {
	return historicalTreeMember{class: contracts.HistoricalTreeMemberUnknownOrInapplicable, reason: reason}
}

func historyExcluded(reason string) historicalTreeMember {
	return historicalTreeMember{class: contracts.HistoricalTreeMemberExcluded, reason: reason}
}

// of is the member holding an object of shape.
func (m historicalTreeMember) of(shape string) historicalTreeMember {
	m.shape = shape
	return m
}

// listOf is the member holding a list of objects of shape.
func (m historicalTreeMember) listOf(shape string) historicalTreeMember {
	m.shape, m.list = shape, true
	return m
}
