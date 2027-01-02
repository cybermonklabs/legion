package issues

import (
	"context"
	"errors"

	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// IssueSubjects are the subjects on which the events of an issue go out.
func IssueSubjects(project, key string) []conversationkit.EventSubject {
	subjects := []conversationkit.EventSubject{func(typ string) string { return contracts.LegacyDispatchIssueSubject(key, typ) }}
	if project != "" {
		subjects = append(subjects, func(typ string) string { return contracts.DispatchIssueSubject(project, key, typ) })
	}
	return subjects
}

func (s *Server) listIssueSubscribers(w http.ResponseWriter, r *http.Request) {
	if subscribers, ok := s.issueSubscribers(w, r, r.PathValue("key")); ok {
		routing.WriteJSON(w, http.StatusOK, subscribers)
	}
}

func (s *Server) issueSubscribers(w http.ResponseWriter, r *http.Request, key string) ([]conversationkit.Subscriber, bool) {
	subscribers, err := s.IssueSubscribers(r.Context(), w, key)
	if err != nil {
		s.WriteEnvoyError(w, r, err)
	}
	return subscribers, err == nil
}

// IssueSubscribers lists the sessions whose programs subscribe to an issue that the request's caller may read, and that
// the caller may see.
func (s *Server) IssueSubscribers(ctx context.Context, w http.ResponseWriter, key string) ([]conversationkit.Subscriber, error) {
	project, err := s.SeenIssueProject(ctx, key)
	if err != nil {
		return nil, err
	}
	after, subscribers, err := conversationkit.Of(s.Server).OwnerSubscribers(ctx, w, core.IssueOwner(key), IssueSubjects(project, key)...)
	if err == nil && after != ctx {
		err = (&apiaccess.Server{Server: s.Server}).RefuseUnseenRow(after, routing.ProjectPathIssue, core.StepPath{"key": key})
	}
	return subscribers, err
}

var errNoSeenIssue = errors.New("api: an issue's subscriber removal reached its handler with no issue its caller rule held the caller to")

func (s *Server) seenIssueProject(w http.ResponseWriter, r *http.Request, key string) (project string, ok bool) {
	seen, carried := r.Context().Value(core.SeenIssueKey{}).(core.SeenIssueRow)
	if !carried || seen.Key != key {
		s.WriteHandlerError(w, r, errNoSeenIssue)
		return "", false
	}
	return seen.Project, true
}

func (s *Server) removesAsPerson(w http.ResponseWriter, r *http.Request) (person, ok bool) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return false, false
	}
	return human || caller.Credential.Holds(model.ScopePerson), true
}
