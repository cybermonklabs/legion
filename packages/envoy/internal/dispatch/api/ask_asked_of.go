package api

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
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
	if !s.requireHandOnReadsV1(w, r, input.AskedOf) {
		return
	}
	answer, ok := s.handAskOn(w, r, actor, askID, input.AskedOf, nil)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, newShapedAsk(answer, wantsDisplayTrees(r)))
}

func (s *server) requireHandOnReadsV1(w http.ResponseWriter, r *http.Request, named string) bool {
	if err := personPodDecisionRefusal(personPodRequest(r), "handing the ask to another person"); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if err := askedOfRefusal(named); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	readable, err := s.callerReadsRow(r, caller, projectPathAsk)
	if err == nil && !readable {
		if _, scoped := s.callerProject(r); scoped {
			err = s.hiddenRowRefusal(r, pgx.ErrNoRows)
		} else if err = namedPersonRefusal(r.Context(), s.deps.Store.Pool, named); err == nil {
			err = pgx.ErrNoRows
		}
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	markReadCheckPassed(r.Context())
	return true
}

func (s *server) handAskOn(w http.ResponseWriter, r *http.Request, actor model.Actor, askID, named string, readBack askReadBack) (model.Ask, bool) {
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}
	if err := personPodDecisionRefusal(personPodRequest(r), "handing the ask to another person"); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if err := askedOfRefusal(named); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	askedOf, err := allowedProjectLogin(r.Context(), s.deps.Store.Pool, named, func() (string, error) {
		project, _, err := askProject(r.Context(), s.deps.Store.Pool, askID)
		return project, err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	defer tx.Rollback(r.Context())
	unlockedAsk, err := s.loadAsk(r.Context(), tx, askID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if err := s.requireOpenOwner(r.Context(), tx, ownerOf(unlockedAsk.IssueKey, unlockedAsk.ArtifactID)); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	ask, _, scope, err := s.readAskForTransition(r.Context(), tx, askID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if err := handOnRefusal(ask); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	var waitedOn string
	var assignee *string
	if err := tx.QueryRow(r.Context(), `
		select `+inboxsql.AskedOfPersonExpression+`, i.assignee
		from asks a`+inboxsql.AskedOfPersonJoins+`
		where a.id = $1
	`, ask.ID).Scan(&waitedOn, &assignee); err != nil {
		s.writeHandlerError(w, r, err)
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
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	ask.AskedOf = stored
	ask.AskedOfBy = &handedOnBy
	ask.AskedOfAt = &handedOnAt

	payload := model.NewAskEventPayload(ask, model.ReferenceChanges{}, scope)
	payload.ThreadLogins = movedLogins(nil, waitedOn, askedOf)
	event, err := s.appendEvent(r.Context(), tx, ownerOf(ask.IssueKey, ask.ArtifactID).event(
		"ask.asked_of", actor, payload,
	))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	var answer model.Ask
	if readBack == nil {
		answer, err = s.loadAsk(r.Context(), tx, ask.ID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return model.Ask{}, false
		}
	} else if err := readBack.read(r.Context(), tx, ask.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	s.publish(r.Context(), event)
	return answer, true
}

func askedOfRefusal(named string) error {
	if named == "" {
		return errorf(apicode.InvalidAsk, "asked_of must be a person's email")
	}
	return nil
}

func handOnRefusal(ask model.Ask) error {
	if ask.State != "open" {
		return errorf(apicode.AskNotOpen, "only open asks may be handed to another person")
	}
	return nil
}
