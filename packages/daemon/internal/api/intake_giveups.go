package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

type GiveUps interface {
	Replay(ctx context.Context, selector record.IntakeSelector, caller string) (intake.ReplayAnswer, error)
	Discard(ctx context.Context, selector record.IntakeSelector, caller, reason string) ([]int64, error)
}

const operatorCaller = "operator"

func controllerSessionCaller(session string) string {
	return "controller session " + session
}

type IntakeSelection struct {
	GiveUp     int64  `json:"giveUp,omitempty"`
	Consumer   string `json:"consumer,omitempty"`
	ThroughSeq uint64 `json:"throughSeq,omitempty"`
}

func (s IntakeSelection) selector() record.IntakeSelector {
	return record.IntakeSelector{ID: s.GiveUp, Consumer: s.Consumer, ThroughSeq: s.ThroughSeq}
}

type OperatorIntakeReplayRequest struct {
	IntakeSelection
}

type OperatorIntakeDiscardRequest struct {
	IntakeSelection
	Reason string `json:"reason"`
}

type IntakeReplayRequest struct {
	GrantID string `json:"grantId"`
	IntakeSelection
}

type IntakeDiscardRequest struct {
	GrantID string `json:"grantId"`
	IntakeSelection
	Reason string `json:"reason"`
}

type IntakeReplayResponse struct {
	Replayed  []ReplayedGiveUpView `json:"replayed"`
	Remaining int                  `json:"remaining"`
}

type ReplayedGiveUpView struct {
	ID        int64                `json:"id"`
	Consumer  string               `json:"consumer"`
	StreamSeq uint64               `json:"streamSeq"`
	Outcome   intake.ReplayOutcome `json:"outcome"`
	Error     string               `json:"error,omitempty"`
}

type IntakeDiscardResponse struct {
	Discarded []int64 `json:"discarded"`
}

const (
	giveUpRequestInvalid = "GIVE_UP_REQUEST_INVALID"
	giveUpNotFound       = "GIVE_UP_NOT_FOUND"
	giveUpClosed         = "GIVE_UP_CLOSED"
	giveUpBeingReplayed  = "GIVE_UP_BEING_REPLAYED"
	noIntake             = "NO_INTAKE"
	giveUpFailed         = "GIVE_UP_FAILED"
)

func (s *server) operatorIntakeReplay(w http.ResponseWriter, r *http.Request) {
	var req OperatorIntakeReplayRequest
	if s.readBody(w, r, &req, nil) {
		s.replayGiveUps(w, r, answerUnparsed, req.IntakeSelection, operatorCaller)
	}
}

func (s *server) operatorIntakeDiscard(w http.ResponseWriter, r *http.Request) {
	var req OperatorIntakeDiscardRequest
	if s.readBody(w, r, &req, nil) {
		s.discardGiveUps(w, r, answerUnparsed, req.IntakeSelection, operatorCaller, req.Reason)
	}
}

func (s *server) intakeReplay(w http.ResponseWriter, r *http.Request) {
	var req IntakeReplayRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) {
		return
	}
	if caller, ok := s.giveUpController(w, r, req.GrantID); ok {
		s.replayGiveUps(w, r, AnswerIntakeReplay, req.IntakeSelection, caller)
	}
}

func (s *server) intakeDiscard(w http.ResponseWriter, r *http.Request) {
	var req IntakeDiscardRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) {
		return
	}
	if caller, ok := s.giveUpController(w, r, req.GrantID); ok {
		s.discardGiveUps(w, r, AnswerIntakeDiscard, req.IntakeSelection, caller, req.Reason)
	}
}

func (s *server) giveUpController(w http.ResponseWriter, r *http.Request, grantID string) (string, bool) {
	by, ok := s.controllerActor(w, r, grantID, "a give-up's replay or discard requires a controller grant")
	if !ok {
		return "", false
	}
	if by.Kind == store.PauseByOperator {
		return operatorCaller, true
	}
	return controllerSessionCaller(by.Session), true
}

func (s *server) replayGiveUps(w http.ResponseWriter, r *http.Request, answer AnswerID, selection IntakeSelection, caller string) {
	if s.refusedGiveUps(w, r, "intake replay") {
		return
	}
	replay, err := s.giveUps.Replay(r.Context(), selection.selector(), caller)
	if err != nil {
		s.refuseGiveUps(w, r, "intake replay", selection, caller, err)
		return
	}
	response := IntakeReplayResponse{Replayed: make([]ReplayedGiveUpView, len(replay.Replayed)), Remaining: replay.Remaining}
	failed := 0
	for i, replayed := range replay.Replayed {
		response.Replayed[i] = ReplayedGiveUpView{ID: replayed.ID, Consumer: replayed.Consumer, StreamSeq: replayed.StreamSeq,
			Outcome: replayed.Outcome, Error: replayed.Error}
		if replayed.Outcome == intake.ReplayFailed {
			failed++
		}
	}
	s.log.Info("api: replayed intake give-ups", "caller", caller, "giveUp", selection.GiveUp, "consumer", selection.Consumer,
		"throughSeq", selection.ThroughSeq, "replayed", len(response.Replayed), "failed", failed, "remaining", response.Remaining)
	s.writeAnswer(w, r, answer, http.StatusOK, response)
}

func (s *server) discardGiveUps(w http.ResponseWriter, r *http.Request, answer AnswerID, selection IntakeSelection, caller, reason string) {
	if s.refusedGiveUps(w, r, "intake discard") {
		return
	}
	ids, err := s.giveUps.Discard(r.Context(), selection.selector(), caller, reason)
	if err != nil {
		s.refuseGiveUps(w, r, "intake discard", selection, caller, err)
		return
	}
	if ids == nil {
		ids = []int64{}
	}
	s.log.Info("api: discarded intake give-ups", "caller", caller, "giveUp", selection.GiveUp, "consumer", selection.Consumer,
		"throughSeq", selection.ThroughSeq, "discarded", ids)
	s.writeAnswer(w, r, answer, http.StatusOK, IntakeDiscardResponse{Discarded: ids})
}

func (s *server) refusedGiveUps(w http.ResponseWriter, r *http.Request, request string) bool {
	if s.giveUps == nil {
		s.writeFailure(w, r, http.StatusServiceUnavailable, noIntake, request+" refused: this daemon runs no intake, so it keeps no give-ups")
		return true
	}
	return s.stopped(w, r, request)
}

func (s *server) refuseGiveUps(w http.ResponseWriter, r *http.Request, request string, selection IntakeSelection, caller string, err error) {
	var invalid *intake.RequestError
	var closed *record.IntakeGiveUpClosedError
	switch {
	case errors.As(err, &invalid):
		s.writeFailure(w, r, http.StatusBadRequest, giveUpRequestInvalid, invalid.Error())
	case errors.Is(err, record.ErrIntakeGiveUpNotFound):
		s.writeFailure(w, r, http.StatusNotFound, giveUpNotFound, fmt.Sprintf("give-up %d: %v", selection.GiveUp, record.ErrIntakeGiveUpNotFound))
	case errors.As(err, &closed):
		s.writeFailure(w, r, http.StatusConflict, giveUpClosed, closed.Error())
	case errors.Is(err, record.ErrIntakeGiveUpBeingReplayed):
		s.writeFailure(w, r, http.StatusConflict, giveUpBeingReplayed, fmt.Sprintf("give-up %d: %v", selection.GiveUp, record.ErrIntakeGiveUpBeingReplayed))
	default:
		s.logRequestFailure(r, err, "api: a give-up request failed", "request", request, "caller", caller, "giveUp", selection.GiveUp,
			"consumer", selection.Consumer, "throughSeq", selection.ThroughSeq)
		s.writeFailure(w, r, http.StatusInternalServerError, giveUpFailed, request+" failed: the daemon could not record it")
	}
}
