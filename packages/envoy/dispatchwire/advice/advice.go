// Package advice holds the advice that Dispatch puts beside the answer of a write: what the issue
// or document that the write changed asks of its writer next, and the related-item check of the
// write. The server encodes these types and the dispatch command decodes them.
package advice

import "github.com/sjawhar/envoy/dispatchwire/search"

// AdviceAsk is an ask that the advice names by its ID and question.
type AdviceAsk struct {
	ID       string `json:"id"`
	Question string `json:"question"`
}

// AdviceDeclinedAsk is a question of the issue that a person declined to answer, with their note.
type AdviceDeclinedAsk struct {
	ID       string `json:"id"`
	Question string `json:"question"`
	Note     string `json:"note"`
}

// WriteAdvice is the advice of a write. IssueStatus is set for the write of an issue and empty for
// the write of a document. Hit is the type of one related match of the related-item check.
type WriteAdvice[Hit any] struct {
	IssueStatus             string      `json:"issue_status" closedset:"issue_status"`
	SessionWritesSinceHuman *int        `json:"session_writes_since_human,omitempty" description:"Counts the caller's messages, comments and asks on this issue since the last event by a person or the last reminder for this session on this issue, whichever came later. A count of 100 means 100 or more. The count excludes merge train acceptance records. A merge train acceptance record omits this field."`
	YourOpenAsks            []AdviceAsk `json:"your_open_asks"`
	LegionManagedStatus     *bool       `json:"legion_managed_status,omitempty"`
	*DocumentBlocks
	*EditBlocks[Hit]
	SupersededApproval   *SupersededApproval      `json:"superseded_approval,omitempty"`
	MovedApprovalRequest *MovedApprovalRequest    `json:"moved_approval_request,omitempty"`
	DeclinedAsks         []AdviceDeclinedAsk      `json:"declined_asks,omitempty"`
	Suggestions          *search.Suggestions[Hit] `json:"suggestions,omitempty"`
}

// DocumentBlocks counts the ask blocks of the document that a write stored, and the typed-block
// openings that it holds as text.
type DocumentBlocks struct {
	DecisionBlocks  int              `json:"decision_blocks"`
	UnparsedOpeners *UnparsedOpeners `json:"unparsed_openers,omitempty"`
}

// UnparsedOpeners counts the typed-block openings that a document holds as text, with examples.
type UnparsedOpeners struct {
	Count    int      `json:"count"`
	Examples []string `json:"examples"`
}

// EditBlocks is what an edit did to the ask blocks of its document.
type EditBlocks[Hit any] struct {
	DecisionBlocksAdded   int                       `json:"decision_blocks_added"`
	DecisionBlockChecks   []DecisionBlockCheck[Hit] `json:"decision_block_checks,omitempty"`
	AnsweredAsksReverting []AdviceAsk               `json:"answered_asks_reverting,omitempty" description:"The answered asks whose question, options, urgency or multiple this edit changed in their blocks. The next settlement of the document writes back what the person answered, so the change does not last. A different question needs a new ask."`
}

// DecisionBlockCheck is the related-item check of the question of one new ask block.
type DecisionBlockCheck[Hit any] struct {
	BlockID     string                   `json:"block_id"`
	Question    string                   `json:"question"`
	Suggestions *search.Suggestions[Hit] `json:"suggestions"`
}

// SupersededApproval says that a write stored a version past the approved one.
type SupersededApproval struct {
	ApprovedVersion int                      `json:"approved_version"`
	CarriesVersion  *int                     `json:"carries_version"`
	Version         int                      `json:"version"`
	ApprovedBy      string                   `json:"approved_by"`
	DesignGates     []SupersededApprovalGate `json:"design_gates,omitempty"`
}

// SupersededApprovalGate is a Legion design gate that records the superseded document.
type SupersededApprovalGate struct {
	Issue string `json:"issue"`
	// kept for one release: steps-write-admits
	Step string `json:"step" enum:"decisions,criteria,spec"`
}

// MovedApprovalRequest says that a write moved an open approval request back to an agent.
type MovedApprovalRequest struct {
	AskID     string                  `json:"ask_id"`
	Issue     string                  `json:"issue,omitempty"`
	Project   string                  `json:"project,omitempty"`
	Documents []MovedApprovalDocument `json:"documents"`
}

// MovedApprovalDocument is one document of a moved approval request.
type MovedApprovalDocument struct {
	ArtifactID       string `json:"artifact_id"`
	Name             string `json:"name"`
	Primary          bool   `json:"primary"`
	Role             string `json:"role,omitempty"`
	RequestedVersion int    `json:"requested_version"`
	Version          int    `json:"version"`
}
