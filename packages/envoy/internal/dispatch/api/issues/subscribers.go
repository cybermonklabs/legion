package issues

import (
	"errors"

	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func issueSubjects(project, key string) []conversationkit.EventSubject {
	subjects := []conversationkit.EventSubject{func(typ string) string { return contracts.LegacyDispatchIssueSubject(key, typ) }}
	if project != "" {
		subjects = append(subjects, func(typ string) string { return contracts.DispatchIssueSubject(project, key, typ) })
	}
	return subjects
}

func (s *Server) listIssueSubscribers(w http.ResponseWriter, r *http.Request) {
	if subscribers, incomplete, ok := s.issueSubscribers(w, r, r.PathValue("key")); ok {
		conversationkit.Of(s.Server).WriteWholeSubscribers(w, r, subscribers, incomplete)
	}
}

func (s *Server) issueSubscribers(w http.ResponseWriter, r *http.Request, key string) (subscribers []conversationkit.Subscriber, incomplete, ok bool) {
	project, ok := s.RequireSeenIssue(w, r, key)
	if !ok {
		return nil, false, false
	}
	after, subscribers, incomplete, ok := conversationkit.Of(s.Server).OwnerSubscribersForAPI(w, r, core.IssueOwner(key), issueSubjects(project, key)...)
	if ok && after != r.Context() {
		ok = (&apiaccess.Server{Server: s.Server}).RequireSeenRow(w, r.WithContext(after), routing.ProjectPathIssue)
	}
	return subscribers, incomplete, ok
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
