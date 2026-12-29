package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type askAskedOfInput struct {
	AskedOf string `json:"asked_of" required:"true"`
}

func (s *server) putAskAskedOf(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	askID, err := parseAskID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var input askAskedOfInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, ok := s.handAskOn(w, r, actor, askID, input.AskedOf, nil)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, newShapedAsk(answer, wantsDisplayTrees(r)))
}

func (s *server) handAskOn(w http.ResponseWriter, r *http.Request, actor model.Actor, askID, named string, readBack askReadBack) (model.Ask, bool) {
	if s.refusePersonPodDecision(w, r, "handing the ask to another person") {
		return model.Ask{}, false
	}
	if named == "" {
		writeError(w, r, apicode.InvalidAsk, "asked_of must be a person's email")
		return model.Ask{}, false
	}
	askedOf, err := s.allowedProjectLogin(r.Context(), named, func() (string, error) {
		if hidesID(r.Context(), askID) {
			return "", nil
		}
		project, _, err := askProject(r.Context(), s.deps.Store.Pool, askID)
		return project, err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}

	var answer model.Ask
	if readBack == nil {
		readBack = func(ctx context.Context, q queryer, id string) (err error) {
			answer, err = s.loadAsk(ctx, q, id)
			return err
		}
	}
	written, err := s.askUses().HandTo(r.Context(), askID, askedOf, actor, readBack.inUse())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	s.publish(r.Context(), written.Events...)
	return answer, true
}
