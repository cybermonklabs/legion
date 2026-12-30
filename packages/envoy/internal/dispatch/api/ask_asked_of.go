package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type askAskedOfInput struct {
	AskedOf string `json:"asked_of" required:"true"`
}

func (s *server) putAskAskedOf(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	askID, err := core.ParseAskID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var input askAskedOfInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, ok := s.handAskOn(w, r, actor, askID, input.AskedOf, nil)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewShapedAsk(r.Context(), answer, core.WantsDisplayTrees(r)))
}

func (s *server) handAskOn(w http.ResponseWriter, r *http.Request, actor model.Actor, askID, named string, readBack core.AskReadBack) (model.Ask, bool) {
	if s.refusePersonPodDecision(w, r, "handing the ask to another person") {
		return model.Ask{}, false
	}
	if err := askedOfRefusal(named); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	askedOf, err := core.AllowedProjectLogin(r.Context(), s.Deps.Store.Pool, named, func() (string, error) {
		if core.HidesID(r.Context(), askID) {
			return "", nil
		}
		project, _, err := askProject(r.Context(), s.Deps.Store.Pool, askID)
		return project, err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}

	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	defer tx.Rollback(r.Context())
	unlockedAsk, err := s.loadAsk(r.Context(), tx, askID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if err := s.RequireOpenOwner(r.Context(), tx, core.OwnerOf(unlockedAsk.IssueKey, unlockedAsk.ArtifactID)); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	ask, _, scope, err := s.readAskForTransition(r.Context(), tx, askID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if err := handOnRefusal(ask); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	var waitedOn string
	var assignee *string
	if err := tx.QueryRow(r.Context(), `
		select `+inboxsql.AskedOfPersonExpression+`, i.assignee
		from asks a`+inboxsql.AskedOfPersonJoins+`
		where a.id = $1
	`, ask.ID).Scan(&waitedOn, &assignee); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	stored := &askedOf
	if assignee != nil && *assignee == askedOf {
		stored = nil
	}
	handedOnBy := model.CanonicalLogin(actor.ID)
	var handedOnAt time.Time
	if err := tx.QueryRow(r.Context(), `
		update asks
		set asked_of = $2, asked_of_by = $3, asked_of_at = now()
		where id = $1
		returning asked_of_at
	`, ask.ID, stored, handedOnBy).Scan(&handedOnAt); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	ask.AskedOf = stored
	ask.AskedOfBy = &handedOnBy
	ask.AskedOfAt = &handedOnAt

	payload := model.NewAskEventPayload(ask, model.ReferenceChanges{}, scope)
	payload.ThreadLogins = core.MovedLogins(nil, waitedOn, askedOf)
	event, err := s.AppendEvent(r.Context(), tx, core.OwnerOf(ask.IssueKey, ask.ArtifactID).Event(
		"ask.asked_of", actor, payload,
	))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	var answer model.Ask
	if readBack == nil {
		answer, err = s.loadAsk(r.Context(), tx, ask.ID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Ask{}, false
		}
	} else if err := readBack.Read(r.Context(), tx, ask.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	s.Publish(r.Context(), event)
	return answer, true
}

func askedOfRefusal(named string) error {
	if named == "" {
		return core.Errorf(apicode.InvalidAsk, "asked_of must be a person's email")
	}
	return nil
}

func handOnRefusal(ask model.Ask) error {
	if ask.State != "open" {
		return core.Errorf(apicode.AskNotOpen, "only open asks may be handed to another person")
	}
	return nil
}
