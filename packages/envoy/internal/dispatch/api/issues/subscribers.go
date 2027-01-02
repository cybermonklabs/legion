package issues

import (
	"errors"

	"net/http"
	"regexp"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

const githubUnsubscribeSuffix = `(?:\.(?:\*|[^.*>\s\p{Z}\p{Cc}]+))*\.(?:\*|>|[^.*>\s\p{Z}\p{Cc}]+)`

var githubUnsubscribePattern = regexp.MustCompile(
	`^notifications\.github\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.(?:pr\.[1-9][0-9]*(?:` +
		githubUnsubscribeSuffix + `)?|(?:pr_workflow|stream)\.[1-9][0-9]*` + githubUnsubscribeSuffix + `)$`)

func githubUnsubscribeTopics(topics []string) ([]string, error) {
	if len(topics) == 0 {
		return nil, core.InputErrorf("topics", apicode.InvalidBody, "send one or more GitHub pull request topics")
	}
	for _, topic := range topics {
		if len(topic) > contracts.SubjectMaxBytes || !githubUnsubscribePattern.MatchString(topic) {
			return nil, core.InputErrorf("topics", apicode.InvalidBody, "each topic must name a GitHub pull request")
		}
	}
	topics = slices.Clone(topics)
	slices.Sort(topics)
	return slices.Compact(topics), nil
}

func (s *Server) listIssueSubscribers(w http.ResponseWriter, r *http.Request) {
	if subscribers, ok := s.issueSubscribers(w, r, r.PathValue("key")); ok {
		routing.WriteJSON(w, http.StatusOK, subscribers)
	}
}

func (s *Server) issueSubscribers(w http.ResponseWriter, r *http.Request, key string) ([]conversationkit.Subscriber, bool) {
	project, ok := s.RequireSeenIssue(w, r, key)
	if !ok {
		return nil, false
	}
	after, subscribers, ok := conversationkit.Of(s.Server).OwnerSubscribersForAPI(w, r, core.IssueOwner(key), issueSubjects(project, key)...)
	if ok && after != r.Context() {
		ok = (&apiaccess.Server{Server: s.Server}).RequireSeenRow(w, r.WithContext(after), routing.ProjectPathIssue)
	}
	return subscribers, ok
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
