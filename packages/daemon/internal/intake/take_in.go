package intake

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type TakeIn struct {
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
	Operation string
	Architect claim.Token
	Taken     bool
	Refusal   *Refusal
	Readings  []DispatchIssue
	Issues    []string
}

func (TakeIn) namedIssue() (string, bool)               { return "", false }
func (TakeInSettled) namedIssue() (string, bool)        { return "", false }
func (TakeoverAcknowledged) namedIssue() (string, bool) { return "", false }
func (TakeoverClaimEnded) namedIssue() (string, bool)   { return "", false }

func TakeInRefused(issue, tree, code, reason string) *Refusal {
	return &Refusal{Status: 409, Code: code, Message: fmt.Sprintf("%s cannot join the tree of %s: %s", issue, tree, reason)}
}
