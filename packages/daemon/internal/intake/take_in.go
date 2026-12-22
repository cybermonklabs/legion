package intake

import (
	"fmt"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const SubWorkflowTakeIn = "sub_workflow"

var stagedPlanNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-staged-plan"))

func StagedPlanOperation(issue, artifact string, version int) string {
	return uuid.NewSHA1(stagedPlanNamespace, fmt.Appendf(nil, "%s/%s/%d", issue, artifact, version)).String()
}

type TakeIn struct {
	Kind                                   string
	SubWorkflowChildren                    []SubWorkflowChild
	Issue                                  dispatch.Issue
	Operation, Tree, Parent, Session, Task string
	Architect                              claim.Token
	IncludeChildren                        bool
	Chain                                  []string
	Descendants                            []dispatch.Issue
}

type TakeoverAcknowledged struct {
	Issue, Tree, Parent, Operation string
	Revision                       uint64
	Architect                      claim.Token
	Session                        string
	Chain                          []string
	Descendants                    []string
}

type TakeoverClaimEnded struct {
	Issue string
}

type TakeInSettled struct {
	Kind                string
	SubWorkflowChildren []SubWorkflowChildReceipt
	Operation           string
	Architect           claim.Token
	Taken               bool
	Refusal             *Refusal
	Readings            []DispatchIssue
	Issues              []string
}

type SubWorkflowChild struct {
	Child, Task, BlockID, ManagerRole string
}

type SubWorkflowChildReceipt struct {
	Child              string
	ManagementRevision int64
}

func (TakeIn) namedIssue() (string, bool)               { return "", false }
func (TakeInSettled) namedIssue() (string, bool)        { return "", false }
func (TakeoverAcknowledged) namedIssue() (string, bool) { return "", false }
func (TakeoverClaimEnded) namedIssue() (string, bool)   { return "", false }

func TakeInRefused(issue, tree, code, reason string) *Refusal {
	return &Refusal{Status: 409, Code: code, Message: fmt.Sprintf("%s cannot join the tree of %s: %s", issue, tree, reason)}
}
