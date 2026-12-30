//go:build testhooks

package issues

import (
	"encoding/json"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type testEventInput struct {
	Type    string          `json:"type" required:"true"`
	Payload json.RawMessage `json:"payload"`
}

const (
	testEventArtifactRemoved  = "artifact.removed"
	testEventArtifactRestored = "artifact.restored"
)

func (s *Server) appendTestEvent(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	var input testEventInput
	if err := core.DecodeJSONTestHook(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var eventType string
	switch input.Type {
	case testEventArtifactRemoved:
		eventType = testEventArtifactRemoved
	case testEventArtifactRestored:
		eventType = testEventArtifactRestored
	default:
		core.WriteError(w, r, apicode.InvalidBody, `type must be "artifact.removed" or "artifact.restored"`)
		return
	}
	payload := input.Payload
	if len(payload) == 0 || string(payload) == "null" {
		payload = json.RawMessage(`{}`)
	}
	ctx := r.Context()
	key := r.PathValue("key")
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	err = core.RefuseMissingIssue(ctx, tx, key)
	if err == nil {
		_, _, err = core.IssueStatus(ctx, key, core.LockedOwnerRead(tx))
	}
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return
	}
	event, err := s.AppendEvent(ctx, tx, core.IssueOwner(key).Event(eventType, actor, payload))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, event)
	routing.WriteJSON(w, http.StatusCreated, event)
}
