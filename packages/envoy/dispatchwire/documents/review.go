package documents

import (
	"time"

	"github.com/sjawhar/envoy/dispatchwire/issues"
)

// SpecFormTerm is one term of the list of terms of a root of The Spec, with the document version
// that defines it.
type SpecFormTerm struct {
	Term       string `json:"term"`
	Definition string `json:"definition"`
	Document   string `json:"document"`
	Version    int    `json:"version"`
	Issue      string `json:"issue"`
}

// SpecFormUnread names a document whose text the check of the form did not read, with the line
// that says why.
type SpecFormUnread struct {
	Document   string `json:"document"`
	ArtifactID string `json:"artifact_id"`
	Issue      string `json:"issue"`
	Version    int    `json:"version"`
	Line       string `json:"line"`
}

// SpecFormFinding is one text of a document version that breaks the form of The Spec.
type SpecFormFinding struct {
	Document   string `json:"document"`
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
	Node       string `json:"node"`
	Kind       string `json:"kind"`
	Where      string `json:"where"`
	Rule       string `json:"rule"`
	Detail     string `json:"detail"`
	Excerpt    string `json:"excerpt"`
}

// SpecForm is the answer of the read of the form of The Spec in one version of a document: the
// scope that decides whether findings refuse an approval, the count of the texts read by kind, the
// findings with the lines that print them, the terms of the document's root and the documents the
// check did not read.
type SpecForm struct {
	ArtifactID      string            `json:"artifact_id"`
	Name            string            `json:"name"`
	Version         int               `json:"version"`
	InScope         bool              `json:"in_scope"`
	Scope           string            `json:"scope"`
	Plays           string            `json:"plays"`
	Root            *string           `json:"root"`
	Texts           map[string]int    `json:"texts"`
	Findings        []SpecFormFinding `json:"findings"`
	FindingsTotal   int               `json:"findings_total"`
	FindingLines    []string          `json:"finding_lines"`
	Terms           []SpecFormTerm    `json:"terms"`
	Unread          []SpecFormUnread  `json:"unread"`
	RefusesApproval bool              `json:"refuses_approval"`
}

// SpecFormSummary is the form of The Spec as an approval request answers it: the root, the count
// of the texts read by kind and the documents the check did not read.
type SpecFormSummary struct {
	Root   string           `json:"root"`
	Texts  map[string]int   `json:"texts"`
	Terms  int              `json:"terms"`
	Unread []SpecFormUnread `json:"unread"`
}

// The scopes of a document in the check of the form of The Spec.
const (
	SpecScopeNoRoot  = "no_root"
	SpecScopeRoot    = "root"
	SpecScopeOutside = "outside"
	SpecScopeNotSpec = "not_spec"
)

// The kinds of text that the check of the form of The Spec counts.
const (
	SpecTextStatement  = "statement"
	SpecTextClaim      = "claim"
	SpecTextPurpose    = "purpose"
	SpecTextDefinition = "definition"
)

// ReviewWrite records a person's verdict on the version of a document that they read. State is
// approved or changes_requested, and changes_requested carries a reason.
type ReviewWrite struct {
	Actor   *issues.Actor `json:"actor"`
	State   string        `json:"state"`
	Reason  *string       `json:"reason,omitempty"`
	Version int           `json:"version"`
}

// The verdicts of a review of a document version.
const (
	VerdictApproved         = "approved"
	VerdictChangesRequested = "changes_requested"
)

// PlanReviewWrite records the plan review's own approval of the plan version it read.
type PlanReviewWrite struct {
	Actor   *issues.Actor `json:"actor"`
	Version int           `json:"version"`
}

// ArtifactReview is one recorded review of one version of a document.
type ArtifactReview struct {
	ID             string        `json:"id"`
	ArtifactID     string        `json:"artifact_id"`
	Version        int           `json:"version"`
	State          string        `json:"state"`
	Kind           string        `json:"kind"`
	CarriesVersion *int          `json:"carries_version"`
	Actor          issues.Actor  `json:"actor"`
	ParentIssueKey *string       `json:"parent_issue_key,omitempty"`
	Reason         *string       `json:"reason"`
	AskID          *string       `json:"ask_id"`
	CreatedAt      time.Time     `json:"created_at"`
	ContentSHA256  *string       `json:"content_sha256"`
	SHA256Source   *string       `json:"content_sha256_source"`
	Recipients     []interface{} `json:"write_recipients,omitempty"`
}

// ParentApprovalWrite records the approval of a parent issue's architect for the spec of a child
// issue, its Verification document, or both. Divides maps the block id of each new or changed
// child statement to the approved parent statement it helps deliver, and Carries maps the block id
// of each check taken from the parent to that parent check.
type ParentApprovalWrite struct {
	SpecVersion         *int              `json:"spec_version,omitempty"`
	VerificationVersion *int              `json:"verification_version,omitempty"`
	Divides             map[string]string `json:"divides,omitempty"`
	Carries             map[string]string `json:"carries,omitempty"`
}

// ParentApprovalWritten is the answer of a parent approval: the reviews it recorded, or none with
// a notice that says why it recorded none.
type ParentApprovalWritten struct {
	Reviews []ArtifactReview `json:"reviews"`
	Notice  string           `json:"notice,omitempty"`
}

// ApprovalRequestWrite asks a person to approve the current version of a document, and with
// IncludeVerification the issue's Verification document at its current version too.
type ApprovalRequestWrite struct {
	Actor               *issues.Actor `json:"actor"`
	Summary             string        `json:"summary"`
	IncludeVerification bool          `json:"include_verification,omitempty"`
}

// ApprovalRequestAsk is the question that an approval request puts in a person's Inbox.
type ApprovalRequestAsk struct {
	ID              string  `json:"id"`
	Question        string  `json:"question"`
	IssueKey        *string `json:"issue_key"`
	ArtifactID      *string `json:"artifact_id"`
	WaitingOnPerson *string `json:"waiting_on_person,omitempty"`
}

// ApprovalBy names who approved a version.
type ApprovalBy struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// ApprovalRead is the approval that a document version already holds.
type ApprovalRead struct {
	Version *int        `json:"version,omitempty"`
	State   string      `json:"state,omitempty"`
	By      *ApprovalBy `json:"by,omitempty"`
}

// IndexOwedDocument names a document whose index is behind its text.
type IndexOwedDocument struct {
	Issue string `json:"issue"`
	Slug  string `json:"slug"`
}

// IndexOwed names the documents whose index is behind their text, and how many others there are.
type IndexOwed struct {
	Documents []IndexOwedDocument `json:"documents"`
	More      *int                `json:"more,omitempty"`
}

// ApprovalRequest is the answer of an approval request: the open question, the version it names,
// the approval the version already holds, the checks that the spec's statements lack, the form of
// The Spec and the documents whose index is behind their text.
type ApprovalRequest struct {
	Ask            *ApprovalRequestAsk `json:"ask"`
	ArtifactID     string              `json:"artifact_id"`
	Version        int                 `json:"version"`
	Approval       ApprovalRead        `json:"approval"`
	Coverage       []string            `json:"coverage"`
	CoverageUnread bool                `json:"coverage_unread,omitempty"`
	IndexOwed      *IndexOwed          `json:"index_owed,omitempty"`
	SpecForm       *SpecFormSummary    `json:"spec_form,omitempty"`
}
