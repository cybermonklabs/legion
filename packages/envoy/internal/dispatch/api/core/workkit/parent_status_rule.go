package workkit

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type Group string

const (
	groupNotStarted Group = "not started"
	groupInWork     Group = "in work"
	GroupDone       Group = "done"
)

func StatusGroup(status string) Group {
	switch status {
	case model.IssueStatusTriage, "icebox", "backlog":
		return groupNotStarted
	case "todo", "in_progress", "testing", "needs_review", "retro":
		return groupInWork
	case "done":
		return GroupDone
	}
	return ""
}

var ParentStatusRuleActor = model.Actor{Kind: "system", ID: contracts.DispatchStatusCommentActor}

type IssueWriter struct {
	Actor         model.Actor         `json:"-" dispatch:"private"`
	Credential    *model.Credential   `json:"-" dispatch:"private"`
	Caller        model.Actor         `json:"-" dispatch:"private"`
	CallerProject sightkit.ProjectTie `json:"-" dispatch:"private"`
}

type StatusChangeOptions struct {
	IncludeChildren bool `json:"-" dispatch:"private"`
	UnlinkChildren  bool `json:"-" dispatch:"private"`
}

type IssueWriteStep struct {
	Key          string  `json:"-" dispatch:"private"`
	Title        string  `json:"-" dispatch:"private"`
	Project      string  `json:"-" dispatch:"private"`
	StatusBefore string  `json:"-" dispatch:"private"`
	StatusAfter  *string `json:"-" dispatch:"private"`
	ParentBefore *string `json:"-" dispatch:"private"`
	Reparent     bool    `json:"-" dispatch:"private"`
	ParentAfter  *string `json:"-" dispatch:"private"`
	Fold         bool    `json:"-" dispatch:"private"`
}

func (step IssueWriteStep) ChangesStatus() bool {
	return step.StatusAfter != nil && *step.StatusAfter != step.StatusBefore
}

// Closes tells whether the step closes its issue. A done issue without a closing time is closed by
// a step that leaves its status as it is.
func (step IssueWriteStep) Closes() bool {
	return step.StatusAfter != nil && *step.StatusAfter == "done"
}

func (step IssueWriteStep) ChangesParent() bool {
	return step.Reparent && !StringPointersEqual(step.ParentBefore, step.ParentAfter)
}

func (step IssueWriteStep) Reaches(holds func(string) bool) (closes, moves bool) {
	closes = step.ChangesStatus() && *step.StatusAfter == "done" && holds(step.Project)
	moves = step.ChangesParent() && step.ParentAfter != nil
	return closes, moves
}

func (step IssueWriteStep) IssueWrite() IssueWriteStep { return step }

type RuleIssue struct {
	Key, Status string  `json:"-" dispatch:"private"`
	Parent      *string `json:"-" dispatch:"private"`
}

type IssueWriteRow struct {
	Key, Title, Status, Project string  `json:"-" dispatch:"private"`
	Parent                      *string `json:"-" dispatch:"private"`
	LastSeq                     int     `json:"-" dispatch:"private"`
	Private, ProvenSessions     bool    `json:"-" dispatch:"private"`
	Closed                      bool    `json:"-" dispatch:"private"`
}

const (
	RelationParent = "parent"

	RelationDescendant = "descendant"
)

type ParentStatusConflict struct {
	Issues []ParentStatusConflictIssue `json:"-" dispatch:"private"`
}

type ParentStatusConflictIssue struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Status   string `json:"status" closedset:"issue_status"`
	Relation string `json:"relation"`
	Of       string `json:"-" dispatch:"private"`
	Reason   string `json:"-" dispatch:"private"`
	Project  string `json:"-" dispatch:"private"`
	Private  bool   `json:"-" dispatch:"private"`
}

type ParentStatusConflictBody struct {
	Code   string                      `json:"code"`
	Error  string                      `json:"error"`
	Issues []ParentStatusConflictIssue `json:"issues"`
}

func (conflict *ParentStatusConflict) Error() string {
	var text, waysOn strings.Builder
	text.WriteString("this change would leave a parent's status out of line with its children's.")
	for _, issue := range conflict.Issues {
		of := issue.Of
		if of == "" {
			of = "the new issue"
		}
		kin := "a child of"
		switch issue.Relation {
		case RelationParent:
			kin = "the parent of"
			fmt.Fprintf(&waysOn, " Reopen %s first, or put the issue under an open parent or none.", issue.Key)
		case RelationDescendant:
			kin = "below"
		}
		fmt.Fprintf(&text, " %s (%s) is %s %s and %s.", issue.Key, issue.Status, kin, of, issue.Reason)
	}
	text.WriteString(" A closed issue has no open issue below it.")
	text.WriteString(waysOn.String())
	return text.String()
}

func (conflict *ParentStatusConflict) Body(name string) ParentStatusConflictBody {
	return ParentStatusConflictBody{
		Code:   name,
		Error:  conflict.Error(),
		Issues: conflict.Issues,
	}
}
