package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type TurnAskRequest struct {
	ClaimToken claim.Token `json:"claimToken"`
	SessionID  string      `json:"sessionId"`
	Secret     string      `json:"secret"`
	Ask        string      `json:"ask"`
	Forget     bool        `json:"forget,omitempty"`
}

func (r *TurnAskRequest) UnmarshalJSON(data []byte) error {
	type wire TurnAskRequest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var body wire
	if err := decoder.Decode(&body); err != nil {
		return err
	}
	for _, f := range []field{{"claimToken", string(body.ClaimToken)}, {"sessionId", body.SessionID}, {"secret", body.Secret}, {"ask", body.Ask}} {
		if f.value == "" {
			return errors.New(f.name + " is required")
		}
	}
	*r = TurnAskRequest(body)
	return nil
}

type TurnAskResponse struct {
	Start bool `json:"start"`
}

func (s *server) claimTurnAsk(w http.ResponseWriter, r *http.Request) {
	var req TurnAskRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) {
		return
	}
	m, c, ok := s.askingClaim(w, r, req.ClaimToken, req.SessionID, req.Secret, AnswerTurnAsk, TurnAskResponse{},
		"a turn ask", "the turn ask")
	if !ok {
		return
	}
	if req.Forget {
		m.ForgetTurn(c, req.Ask)
		s.writeAnswer(w, r, AnswerTurnAsk, http.StatusOK, TurnAskResponse{})
		return
	}
	s.writeAnswer(w, r, AnswerTurnAsk, http.StatusOK, TurnAskResponse{Start: m.AskTurn(c, req.Ask)})
}
