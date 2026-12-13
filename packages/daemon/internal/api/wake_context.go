package api

import (
	"net/http"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type ContextRequest struct {
	ClaimToken claim.Token `json:"claimToken"`
	SessionID  string      `json:"sessionId"`
	Secret     string      `json:"secret"`
	Saved      []string    `json:"saved,omitempty"`
}

type WakeContext struct {
	ID       string `json:"id"`
	Content  string `json:"content"`
	WakeKind string `json:"wakeKind"`
	EventID  string `json:"eventId,omitempty"`
}

type ContextResponse struct {
	Contexts []WakeContext `json:"contexts"`
}

func (s *server) claimContext(w http.ResponseWriter, r *http.Request) {
	var req ContextRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) || !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"sessionId", req.SessionID}, field{"secret", req.Secret},
	) {
		return
	}
	_, c, ok := s.authenticated(req.ClaimToken, req.Secret)
	if !ok || !c.HoldsSession(req.SessionID) {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return
	}
	if s.refuseIfStaleClaim(w, r, c) {
		return
	}
	ids := make([]int64, len(req.Saved))
	for i, id := range req.Saved {
		parsed, err := strconv.ParseInt(id, 10, 64)
		if err != nil || parsed <= 0 || strconv.FormatInt(parsed, 10) != id {
			s.refuse(w, r, http.StatusBadRequest, "saved["+strconv.Itoa(i)+"] must be a positive decimal context ID")
			return
		}
		ids[i] = parsed
	}
	if s.pool == nil {
		s.refuse(w, r, http.StatusInternalServerError, "the daemon has no wake context store")
		return
	}
	saved, err := store.SaveWakeContexts(r.Context(), s.pool, c.Token, ids)
	if err != nil {
		s.logRequestFailure(r, err, "api: saved wake contexts could not be acknowledged", "claim", c.Token)
		s.refuse(w, r, http.StatusInternalServerError, "the daemon could not acknowledge saved wake contexts")
		return
	}
	for _, row := range saved {
		s.log.Info("api: a host acknowledged a wake context", "issue", row.Issue, "role", row.Role,
			"wakeKind", row.WakeKind, "contextId", row.ID, "eventId", row.EventID, "eventIdAbsent", row.EventID == "")
	}
	rows, err := store.ReadWakeContexts(r.Context(), s.pool, c.Token)
	if err != nil {
		s.logRequestFailure(r, err, "api: wake contexts could not be read", "claim", c.Token)
		s.refuse(w, r, http.StatusInternalServerError, "the daemon could not read wake contexts")
		return
	}
	answer := ContextResponse{Contexts: make([]WakeContext, len(rows))}
	for i, row := range rows {
		answer.Contexts[i] = WakeContext{ID: strconv.FormatInt(row.ID, 10), Content: row.Content, WakeKind: row.WakeKind, EventID: row.EventID}
	}
	s.writeAnswer(w, r, AnswerWakeContext, http.StatusOK, answer)
}
