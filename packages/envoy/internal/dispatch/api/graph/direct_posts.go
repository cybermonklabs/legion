package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *Server) confirmedSuccessorOwner(r *http.Request, caller model.Actor, id string) (string, error) {
	person, session := refs.DirectPostReader(caller)
	if person || session == "" {
		return "", nil
	}
	direct, owner, head, _, err := core.DirectPostOwner(r.Context(), s.Database(), id)
	if err != nil || !direct {
		return "", err
	}
	_, successor, err := s.InDirectConversation(r, owner, head, session)
	if err != nil || !successor {
		return "", err
	}
	return owner, nil
}
