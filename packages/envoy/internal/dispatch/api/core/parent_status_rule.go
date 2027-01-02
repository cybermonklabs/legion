package core

import (
	"context"
	"encoding/json"
	"iter"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type ParentStatusRule struct {
	Projects []string `json:"-" dispatch:"private"`
}

func (rule ParentStatusRule) On() bool { return len(rule.Projects) != 0 }

func (rule ParentStatusRule) Holds(project string) bool {
	_, listed := slices.BinarySearch(rule.Projects, project)
	return listed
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

func (call *IssueWriteCall) UnlinkFrom(parent string) {
	call.Fields.Parent = json.RawMessage("null")
	call.Step.Leaves = func(_ context.Context, _ Queryer, before model.Issue) (bool, error) {
		return before.Status == "done" || before.Parent == nil || *before.Parent != parent, nil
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
