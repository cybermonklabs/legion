package api

// access_answer.go is the two access answers the secrets broker reads with its own account's token
// (internal/cipher/projectaccess): GET /projects/{key}/membership, whether a person may see a
// project, and GET /access/person, a person's member kind, each a row served at /api/v1 and /api/v2.
// They name a private project's owner and Slack channels and any person's member kind, whatever the
// broker's account sees, so they answer the verified service accounts DISPATCH_ACCESS_ACCOUNTS
// names and no other caller (callerAccessAccount).

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// projectAccessAnswerQuery is GET /projects/{key}/membership's query: the person asked about, or
// none to ask whether the project is public.
type projectAccessAnswerQuery struct {
	Person string `query:"person"`
}

// personAccessAnswerQuery is GET /access/person's query: the person asked about.
type personAccessAnswerQuery struct {
	Person string `query:"person" required:"true"`
}

// accessAnswerRoutes are the access answers' mounts, by the name routeName gives a request's
// route, at both versions: the routes a service-account token DISPATCH_ACCESS_ACCOUNTS lists is
// accepted on while DISPATCH_PROJECT_REPOSITORY_READERS or DISPATCH_ACCESS_ACCOUNTS lists any
// entry (serviceSubjectLists, servesServiceToken).
var accessAnswerRoutes = []string{
	http.MethodGet + " /api/v1/projects/{key}/membership",
	http.MethodGet + " /api/v2/projects/{key}/membership",
	http.MethodGet + " /api/v1/access/person",
	http.MethodGet + " /api/v2/access/person",
}

// getProjectAccessAnswer answers GET /projects/{key}/membership (access.Answer): the project's
// owner and visibility, the person's member kind and whether they see the project, and the
// project's Slack channels; with no person, whether the project is public. A key no project holds
// is 404 PROJECT_NOT_FOUND, the one 404 the broker reads as an answer about a project.
func (s *server) getProjectAccessAnswer(w http.ResponseWriter, r *http.Request) {
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	person := strings.TrimSpace(v2Query[projectAccessAnswerQuery](r).Person)
	answer, err := access.Answer(r.Context(), pool, r.PathValue("key"), person)
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// getPersonAccessAnswer answers GET /access/person (access.PersonAnswer): the person's member kind
// and the database time the answer rests on, with held false, since this Dispatch holds no
// person's credentials, which the broker's hold gate reads (projectaccess.Client.Person). A query
// that names no person is 400 INVALID_QUERY.
func (s *server) getPersonAccessAnswer(w http.ResponseWriter, r *http.Request) {
	person := strings.TrimSpace(v2Query[personAccessAnswerQuery](r).Person)
	if person == "" {
		writeError(w, r, apicode.InvalidQuery, "person is required: the email of the person whose member kind is asked")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, err := access.PersonAnswer(r.Context(), pool, person)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	held := false
	answer.Held = &held
	WriteJSON(w, http.StatusOK, answer)
}
