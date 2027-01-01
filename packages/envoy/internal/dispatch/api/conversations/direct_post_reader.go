package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *Server) admitsCommentReadV2(w http.ResponseWriter, r *http.Request) (string, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return "", false
	}
	session, ok := s.DirectReader(w, r, caller)
	if !ok {
		return "", false
	}
	id := r.PathValue("id")
	replaced, err := s.readsPostAs(r, caller, session, id, missingCommentV2(id))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return "", false
	}
	return replaced, true
}

func (s *Server) readsPostAs(r *http.Request, caller model.Actor, session, id string, missing error) (replaced string, err error) {
	direct, owner, head, found, err := core.DirectPostOwner(r.Context(), s.Database(), id)
	if err != nil {
		return "", err
	}
	if !found {
		return "", missing
	}
	named := core.RequestSession(r)
	if person, _ := refs.DirectPostReader(caller); person || !direct {
		if named == "" {
			return "", nil
		}
		return "", s.ReadThroughSession(r, named, nil)
	}
	if session == "" {
		return "", missing
	}
	if err := s.RefuseNamedConversationSession(r.Context(), s.Database(), caller, session); err != nil {
		if core.RefusesAnotherPerson(err) {
			return "", missing
		}
		return "", err
	}
	in, successor, err := s.SeenInDirectConversation(r, owner, head, session, id, 0)
	if err != nil {
		return "", err
	}
	if !in {
		return "", missing
	}
	if successor {
		replaced = owner
	}
	if named != "" {
		err = s.ActThroughSession(r, named)
	}
	return replaced, err
}
