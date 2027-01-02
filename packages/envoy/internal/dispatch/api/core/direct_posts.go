package core

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) InDirectConversation(r *http.Request, owner, head, session string) (in, successor bool, err error) {
	defer AuthTimeOf(r.Context()).Span()()
	if spoke, err := SpokeInDirectConversation(r.Context(), s.Database(), owner, head, session); err != nil || spoke {
		return spoke, false, err
	}
	return s.succeedsInDirectConversation(r, owner, session)
}

// SeenInDirectConversation is InDirectConversation by what SeenToSpeakInDirectConversation answers for
// the request's viewer.
func (s *Server) SeenInDirectConversation(
	r *http.Request, owner, head, session, post string, attempt int,
) (in, successor bool, err error) {
	ctx := r.Context()
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return false, false, ViewerReadRefusal(err)
	}
	defer AuthTimeOf(ctx).Span()()
	if spoke, err := SeenToSpeakInDirectConversation(ctx, s.Database(), owner, head, session, post, attempt, viewer); err != nil || spoke {
		return spoke, false, err
	}
	return s.succeedsInDirectConversation(r, owner, session)
}

func (s *Server) succeedsInDirectConversation(r *http.Request, owner, session string) (in, successor bool, err error) {
	actor, _, ok := AdmittedCallerOf(r)
	if !ok {
		return false, false, ErrNoAdmittedCaller
	}
	if actor.Proven && (actor.Kind != "session" || actor.ID != session) {
		return false, false, nil
	}
	actor.Kind, actor.ID = "session", session
	principal, err := s.CallerPrincipal(r)
	if err != nil {
		return false, false, err
	}
	route := "session:" + owner
	resolution, err := s.LookUpRoleHolderReply(r.Context(), route, &owner, actor, principal)
	if err != nil {
		return false, false, err
	}
	allowed := resolution.Allows(route)
	return allowed, allowed, nil
}

func (s *Server) ReplyOutsideOwner(r *http.Request, owner Owner, actor model.Actor, id string) error {
	if owner.SessionID != nil {
		return ErrReplyOutsideOwner
	}
	DropKeyedAnswer(r.Context())
	if actor.Kind != "session" {
		return ErrReplyOutsideOwner
	}
	reads, err := s.sessionReadsDirectPost(r, id, actor.ID)
	if err != nil {
		slog.Warn("dispatch: read whether a comment's reply_to names a direct post of its session; the refusal leaves out how to answer one",
			"post", id, "error", err)
	}
	if !reads {
		return ErrReplyOutsideOwner
	}
	place := "issue"
	if owner.ArtifactID != nil {
		place = "document"
	}
	return Errorf(apicode.InvalidComment,
		"%[1]s is a direct post to your session, not a comment on this %[2]s: answer it with dispatch message --in-reply-to %[1]s --body ...", id, place)
}

func (s *Server) sessionReadsDirectPost(r *http.Request, id, session string) (bool, error) {
	direct, owner, head, _, err := DirectPostOwner(r.Context(), s.Database(), id)
	if err != nil || !direct {
		return false, err
	}
	if in, _, err := s.SeenInDirectConversation(r, owner, head, session, id, 0); err != nil || !in {
		return false, err
	}
	_, viewer, resolved, err := s.RequestViewerOf(r)
	if err != nil || !resolved {
		return err == nil, err
	}
	return SeesDirectPost(r.Context(), s.Database(), id, viewer)
}

// SeesNamedDirectPost says whether the request's caller reads the direct post that a reply names. One
// that the caller does not read answers as an id that no post holds.
func (s *Server) SeesNamedDirectPost(ctx context.Context, q Queryer, id string) (bool, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return false, ViewerReadRefusal(err)
	}
	return SeesDirectPost(ctx, q, id, viewer)
}

// RefuseUnreadDirectPost answers missing where the request's caller may not read the direct post id.
func (s *Server) RefuseUnreadDirectPost(ctx context.Context, q Queryer, id string, missing error) error {
	sees, err := s.SeesNamedDirectPost(ctx, q, id)
	if err == nil && !sees {
		err = missing
	}
	return err
}

func AnswersSideQuestion(route ApiRoute) bool {
	return route.Caller.Refusal == apicode.ReplyForbidden
}
