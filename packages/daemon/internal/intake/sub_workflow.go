package intake

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type PartsRead struct {
	Head    string
	Inputs  []PartInput
	Bound   []BoundPart
	Missing []string
}

type PartInput struct {
	Task, Repo, Head string
}

type BoundPart struct {
	Task, Child    string
	ReportRevision int64
}

// SubWorkflowReportBasis names the binding and report revision the route compared heads for.
type SubWorkflowReportBasis struct {
	BindingRevision int64
	ReportRevision  int64
}

type SubWorkflowReported struct {
	Issue      string
	Generation uint64
	Version    int
	By         claim.Token
	Basis      *SubWorkflowReportBasis
	Heads      map[string]string
	Inputs     []record.SubWorkflowInput
	Tasks      map[string]record.SubWorkflowTaskFence
	Nested     map[string]record.SubWorkflowNestedFence
}

func (f SubWorkflowReported) namedIssue() (string, bool) { return f.Issue, true }

type SubWorkflowBound struct {
	Issue      string
	Generation uint64
	Task       string
	BlockID    string
	Child      string
	Revision   int64
	View       bool
}

func (f SubWorkflowBound) namedIssue() (string, bool) { return f.Issue, true }

type SubWorkflowIncluded struct {
	Request  record.SubWorkflowInclusionRequest
	Children map[string]int64
}

func (f SubWorkflowIncluded) namedIssue() (string, bool) { return f.Request.Issue, true }

func SignOffNotTaskOwner(issue, task string) *Refusal {
	return &Refusal{Status: 409, Code: "SIGN_OFF_NOT_THE_OWNER", Message: fmt.Sprintf("Only the owner of task %s of %s can sign it off. Nothing was recorded.", task, issue)}
}
