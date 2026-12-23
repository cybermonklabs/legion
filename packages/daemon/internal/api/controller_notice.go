package api

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ControllerNoticeRequest is `POST /legion/v1/controller/notice`'s body: the controller's grant,
// and the outbox key a controller notice's Envoy delivery names (record.SendKey: the row's
// record.OutboxPublishKey, with the count of the listener's refusals after it from the first, or
// record.OutboxKey, the form of a release before it).
type ControllerNoticeRequest struct {
	GrantID string `json:"grantId"`
	Key     string `json:"key"`
}

// ControllerNoticeResponse is the notice the daemon published under the key, as the publish
// carried it (the outbox's markedNotice), and the issue its row was of. Notice is carried whole,
// a document whose keys are the notice's own, so no contract shapes it (identityAnswer).
type ControllerNoticeResponse struct {
	Issue  string          `json:"issue"`
	Notice json.RawMessage `json:"notice"`
}

func (s *server) controllerNoticeRead(w http.ResponseWriter, r *http.Request) {
	var req ControllerNoticeRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"key", req.Key}) {
		return
	}
	id, createdAt, _, ok := record.ParseOutboxKey(req.Key)
	if !ok {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_KEY", "key must be an outbox key, legion-outbox:<id>:<created_at>")
		return
	}
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return
	}
	if !grant.Controller {
		s.writeFailure(w, r, http.StatusForbidden, "CONTROLLER_REQUIRED", "a controller notice's read-back requires a controller grant")
		return
	}
	notice, found, err := store.PublishedControllerNotice(r.Context(), s.pool, s.dispatchProject, id, s.now())
	if err != nil {
		s.logRequestFailure(r, err, "api: read a published controller notice", "key", req.Key)
		s.writeFailure(w, r, http.StatusInternalServerError, "NOTICE_READ_FAILED", err.Error())
		return
	}
	// A key with the row's id and another created_at names a row of another store, restored or
	// cloned, whose ids count on from the same number; any attempt's count of refusals reads the
	// row's newest publish. A key of a release before names the id alone.
	if found && !createdAt.IsZero() {
		_, kept, _, read := record.ParseOutboxKey(notice.Key)
		found = read && kept.Equal(createdAt)
	}
	if !found {
		s.writeFailure(w, r, http.StatusNotFound, "NOTICE_NOT_FOUND",
			"this daemon published no notice to its project's controller under "+req.Key+", or no longer keeps it")
		return
	}
	s.writeAnswer(w, r, AnswerControllerNotice, http.StatusOK,
		ControllerNoticeResponse{Issue: notice.Issue, Notice: json.RawMessage(notice.Payload)})
}
