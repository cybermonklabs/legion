package issues

import (
	"errors"

	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func legacyIssueSubject(key string) core.EventSubject {
	return func(typ string) string { return contracts.LegacyDispatchIssueSubject(key, typ) }
}

func issueSubjects(project, key string) []core.EventSubject {
	subjects := []core.EventSubject{legacyIssueSubject(key)}
	if project != "" {
		subjects = append(subjects, func(typ string) string { return contracts.DispatchIssueSubject(project, key, typ) })
	}
	return subjects
}

func (s *Server) listIssueSubscribers(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	project, ok := s.RequireSeenIssue(w, r, key)
	if !ok {
		return
	}
	subscribers, ok := s.OwnerSubscribersForAPI(w, r, core.IssueOwner(key), issueSubjects(project, key)...)
	if !ok {
		return
	}
	routing.WriteJSON(w, http.StatusOK, subscribers)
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

func (s *Server) unsubscribeIssueSession(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	person, ok := s.removesAsPerson(w, r)
	if !ok {
		return
	}
	var project string
	if !person {
		project, ok = s.seenIssueProject(w, r, key)
		if !ok {
			return
		}
	}
	actor, ok := s.SubscriptionRemoverV1(w, r)
	if !ok {
		return
	}
	if person {
		project, ok = s.SubscriberIssueProject(w, r, key)
		if !ok {
			return
		}
	}
	s.UnsubscribeSession(w, r, actor, core.IssueOwner(key), issueSubjects(project, key)...)
}
