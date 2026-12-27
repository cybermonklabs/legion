package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/dispatchbody"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const noticeEditBytes = 1419928

const noticeEditDescription = " Only a header credential proving legion-daemon:<PROJECT> and its project selects a 1419928-byte physical request ceiling on this edit route; all other callers keep 1048576 bytes. " +
	"Within that ceiling, only the daemon's own unanchored root comment on its own project's issue receives generated-source accounting, whether or not it has a notice marker. " +
	"Only recognized generated party backslashes and at most the last valid fixed artifact-refusal sentence are discounted against ordinary request, block-count and block-unit bounds. " +
	"Request accounting replaces only the effective body string token with its shortest JSON spelling; every other raw byte remains charged. " +
	"Submitted source is stored unchanged after ordinary line-ending normalization, with its own decision checks, block offsets, author/deletion rules and preconditions. " +
	"An outer policy refusal within the selected ceiling stands; ineligible placement or authorship keeps its ordinary bound refusal, and a request beyond the physical ceiling is 413 REQUEST_TOO_LARGE."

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

func measuredCommentEditBytes(raw []byte, measuredBody string) (int64, error) {
	start, end, found, err := effectiveJSONStringMember(raw, "body")
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, fmt.Errorf("comment edit has no effective body string")
	}
	width := int64(2)
	for _, char := range measuredBody {
		switch char {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			width += 2
		default:
			if char < 0x20 {
				width += 6
			} else {
				width += int64(utf8.RuneLen(char))
			}
		}
	}
	return int64(len(raw)-(end-start)) + width, nil
}

func checkNoticeEdit(raw []byte, wireBody, normalizedBody string, ordinary *apiError) error {
	wireMeasured := dispatchbody.NoticeMeasuredBody(wireBody)
	bytes, err := measuredCommentEditBytes(raw, wireMeasured)
	if err != nil {
		return err
	}
	if bytes > maxJSONRequestBytes {
		return errJSONTooLarge
	}
	normalizedMeasured := wireMeasured
	if wireBody != normalizedBody {
		normalizedMeasured = dispatchbody.NoticeMeasuredBody(normalizedBody)
	}
	if normalizedMeasured == normalizedBody && ordinary != nil {
		return ordinary
	}
	if refusal := blockBoundError(itemblocks.CheckMeasured("body", normalizedMeasured, normalizedBody)); refusal != nil {
		return refusal
	}
	return nil
}
