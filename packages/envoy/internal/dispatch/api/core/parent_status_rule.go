package core

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type group string

const (
	groupNotStarted group = "not started"
	groupInWork     group = "in work"
	GroupDone       group = "done"
)

func StatusGroup(status string) group {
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

type ParentStatusRule struct {
	Projects []string `json:"-" dispatch:"private"`
}

func (rule ParentStatusRule) On() bool { return len(rule.Projects) != 0 }

func (rule ParentStatusRule) Holds(project string) bool {
	_, listed := slices.BinarySearch(rule.Projects, project)
	return listed
}

var ParentStatusRuleActor = model.Actor{Kind: "system", ID: contracts.DispatchStatusCommentActor}

type IssueWriter struct {
	Actor         model.Actor       `json:"-" dispatch:"private"`
	Credential    *model.Credential `json:"-" dispatch:"private"`
	Caller        model.Actor       `json:"-" dispatch:"private"`
	CallerProject ProjectTie        `json:"-" dispatch:"private"`
}

func (s *Server) RequestWriter(r *http.Request, supplied *model.Actor) (IssueWriter, error) {
	writer, noted, err := s.ResolveRequestWriter(r, supplied)
	if err != nil {
		return IssueWriter{}, err
	}
	if err := s.WriteAsSession(r, writer.Caller, noted, supplied); err != nil {
		return IssueWriter{}, err
	}
	return writer, nil
}

func (s *Server) ResolveRequestWriter(r *http.Request, supplied *model.Actor) (IssueWriter, string, error) {
	caller, human, ok := AdmittedCallerOf(r)
	if !ok {
		return IssueWriter{}, "", ErrNoAdmittedCaller
	}
	actor, noted, err := s.ResolveRecordedActor(r, caller, human, supplied)
	if err != nil {
		return IssueWriter{}, "", err
	}
	writer, err := s.IssueWriterAs(r, caller, actor)
	return writer, noted, err
}

func (s *Server) IssueWriterAs(r *http.Request, caller, actor model.Actor) (IssueWriter, error) {
	callerProject, err := s.CallerProject(r)
	if err != nil {
		return IssueWriter{}, err
	}
	return IssueWriter{Actor: actor, Credential: caller.Credential, Caller: caller, CallerProject: callerProject}, nil
}

// IssueWriterOf is the writer of a request for a handler that gets its callers and no request: the
// admitted caller, who is its own actor until the handler gives it the one that the body names.
func IssueWriterOf(callers routing.Callers) (IssueWriter, error) {
	admitted, _, err := callers.Admitted()
	if err != nil {
		return IssueWriter{}, err
	}
	tie, err := callers.Tie()
	if err != nil {
		return IssueWriter{}, err
	}
	caller := admitted.(model.Actor)
	return IssueWriter{Actor: caller, Credential: caller.Credential, Caller: caller, CallerProject: tie.(ProjectTie)}, nil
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

func (call *IssueWriteCall) UnlinkFrom(parent string) {
	call.Fields.Parent = json.RawMessage("null")
	call.Step.Leaves = func(_ context.Context, _ Queryer, before model.Issue) (bool, error) {
		return before.Status == "done" || before.Parent == nil || *before.Parent != parent, nil
	}
}

const (
	RelationParent = "parent"

	RelationDescendant = "descendant"
)

type ParentStatusConflict struct {
	Issues []ParentStatusConflictIssue `json:"-" dispatch:"private"`
}

type ParentStatusConflictIssue = displaymodel.ParentStatusConflictIssue

type ParentStatusConflictBody = displaymodel.ParentStatusConflictBody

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

func (rule ParentStatusRule) AncestorsToReopen(chain []string, rows map[string]IssueWriteRow) iter.Seq[IssueWriteRow] {
	return func(yield func(IssueWriteRow) bool) {
		for _, key := range chain {
			if row, found := rows[key]; found && row.Status == "done" && rule.Holds(row.Project) && !yield(row) {
				return
			}
		}
	}
}
