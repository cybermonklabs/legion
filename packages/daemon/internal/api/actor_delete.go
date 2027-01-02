package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

// OperatorActorDeleteRoute deletes an issue's actor and its volume on the operator's word that the
// issue's work is rescued (`legion actor delete --issue KEY --rescued`).
const OperatorActorDeleteRoute = "/legion/v1/operator/actors/delete"

// OperatorActorDeleteRequest names the issue whose actor goes. Rescued must be true: the operator
// says the issue's work is saved elsewhere, so nobody deletes an actor by accident.
type OperatorActorDeleteRequest struct {
	Issue   string `json:"issue"`
	Rescued bool   `json:"rescued"`
}

// OperatorActorDeleteResponse says the issue's actor is deleted.
type OperatorActorDeleteResponse struct {
	Issue   string `json:"issue"`
	Deleted bool   `json:"deleted"`
}

// The refusal codes of the route.
const (
	ActorDeleteInvalid     = "INVALID_ACTOR_DELETE"
	ActorDeleteNotRescued  = "ACTOR_DELETE_NOT_RESCUED"
	ActorDeleteUnsupported = "ACTOR_DELETE_UNSUPPORTED"
	ActorDeleteNone        = "NO_ACTOR"
	ActorDeleteHeld        = "ACTOR_HELD"
	ActorDeleteFailed      = "ACTOR_DELETE_FAILED"
)

func (s *server) operatorActorDelete(w http.ResponseWriter, r *http.Request) {
	var req OperatorActorDeleteRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	switch {
	case !claim.IsIssueKey(req.Issue):
		s.writeFailure(w, r, http.StatusBadRequest, ActorDeleteInvalid, "give the key of the issue whose actor goes, as PROJECT-123")
		return
	case !s.ownDispatchIssue(req.Issue):
		s.writeFailure(w, r, http.StatusNotFound, ActorDeleteNone, fmt.Sprintf(
			"%s is an issue of another project than this daemon's %s, so this daemon runs no actor of it", req.Issue, s.dispatchProject))
		return
	case !req.Rescued:
		s.writeFailure(w, r, http.StatusBadRequest, ActorDeleteNotRescued,
			"the delete takes rescued: true, the operator's word that "+req.Issue+"'s work is saved elsewhere: the actor's volume goes with it")
		return
	}
	deleter, ok := s.releaser.(runtime.ActorDeleter)
	if !ok {
		s.writeFailure(w, r, http.StatusNotImplemented, ActorDeleteUnsupported, "this daemon's runtime runs no actors")
		return
	}
	err := deleter.DeleteRescuedIssueActor(r.Context(), req.Issue)
	var held *runtime.ActorHeldError
	switch {
	case errors.As(err, &held):
		s.writeFailure(w, r, http.StatusConflict, ActorDeleteHeld, held.Error())
	case errors.Is(err, runtime.ErrNoActor):
		s.writeFailure(w, r, http.StatusNotFound, ActorDeleteNone, "this daemon runs no actor of "+req.Issue+" and holds no volume of one: check the key")
	case err != nil:
		s.logRequestFailure(r, err, "api: delete the rescued issue's actor", "issue", req.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, ActorDeleteFailed, "the daemon could not delete "+req.Issue+"'s actor: "+err.Error())
	default:
		s.writeAnswer(w, r, answerUnparsed, http.StatusOK, OperatorActorDeleteResponse{Issue: req.Issue, Deleted: true})
	}
}
