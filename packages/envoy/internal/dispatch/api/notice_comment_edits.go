package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/dispatchbody"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	noticeShortestParty = len("dispatch://role/a")
	noticeEditBytes     = maxJSONRequestBytes +
		6*(maxJSONRequestBytes/int64(noticeShortestParty)) + 6*int64(dispatchbody.NoticeRefusalBytes)
)

var noticeEditDescription = fmt.Sprintf(
	" Only a header credential proving legion-daemon:<PROJECT> and its project selects a %d-byte request ceiling on this edit route; all other callers keep %d bytes. "+
		"Within that ceiling, only the daemon's own unanchored root comment on its own project's issue may edit past ordinary bounds under that single sent-request byte limit, with no block count and no unit count, whether or not it has a notice marker. "+
		"Submitted source is stored unchanged after ordinary line-ending normalization, with its own decision checks, references, block offsets, author/deletion rules and preconditions. "+
		"An outer policy refusal within the selected ceiling stands; ineligible placement or authorship keeps its ordinary bound refusal, a body that is itself beyond the selected ceiling is 413 REQUEST_TOO_LARGE on all three routes, and on v1 bytes after the JSON value past that ceiling answer 400 INVALID_JSON.",
	noticeEditBytes, maxJSONRequestBytes,
)

type commentEditLimitKey struct{}
type noticeEditCredential struct {
	session, project string
	limit            routeBodyLimit
}

func (s *server) noticeDaemonCredential(r *http.Request) (session, project string, ok bool) {
	if held, found := r.Context().Value(commentEditLimitKey{}).(noticeEditCredential); found {
		return held.session, held.project, held.session != ""
	}
	session, proved := s.callerSession(r)
	project, scoped := s.callerProject(r)
	return session, project, proved && scoped && session == legionDaemonSessionPrefix+project
}

func (s *server) permitsNoticeEdit(r *http.Request, actor model.Actor, comment model.Comment) bool {
	session, project, ok := s.noticeDaemonCredential(r)
	if !ok || actor.Kind != "session" || actor.ID != session || !comment.Author.SameAs(actor) || comment.DeletedAt != nil || comment.IssueKey == nil || comment.ArtifactID != nil || comment.ReplyTo != nil || comment.Anchor != nil || comment.AskID != nil {
		return false
	}
	issueProject, _, _ := strings.Cut(*comment.IssueKey, "-")
	return issueProject == project
}

func (s *server) withCommentEditReadLimit(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	if name != "PATCH /api/v1/comments/{id}" && name != "PATCH /api/v2/comments/{id}" && name != "PUT /api/v2/comments/{id}/body" {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		r = s.withResolvedCaller(r)
		identity := noticeEditCredential{limit: route.BodyLimit}
		if session, project, ok := s.noticeDaemonCredential(r); ok {
			identity.session, identity.project = session, project
			identity.limit = routeBodyLimit{Bytes: noticeEditBytes, TooLarge: errorf(errJSONTooLarge.code, "request body exceeds %d bytes", noticeEditBytes)}
		}
		next(w, r.WithContext(context.WithValue(r.Context(), commentEditLimitKey{}, identity)))
	}
}

func commentEditReadLimit(r *http.Request, ordinary routeBodyLimit) routeBodyLimit {
	if identity, ok := r.Context().Value(commentEditLimitKey{}).(noticeEditCredential); ok {
		return identity.limit
	}
	return ordinary
}
