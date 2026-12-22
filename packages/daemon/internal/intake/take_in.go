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
	Tasks                                  []string
	Chain                                  []string
	Descendants                            []dispatch.Issue
}

func DistinctClaimTasks(tasks []string) []string {
	if len(tasks) < 2 {
		return tasks
	}
	seen := make(map[string]bool, len(tasks))
	unique := tasks[:0]
	for _, task := range tasks {
		if !seen[task] {
			seen[task] = true
			unique = append(unique, task)
		}
	}
	return unique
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
