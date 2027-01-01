//go:build testhooks

package issues

import (
	"encoding/json"

	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type testEventInput struct {
	Type    string          `json:"type" required:"true"`
	Payload json.RawMessage `json:"payload"`
}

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
	kind := model.ArtifactRemoved
	switch input.Type {
	case model.ArtifactRemoved.Type():
	case model.ArtifactRestored.Type():
		kind = model.ArtifactRestored
	default:
		core.WriteError(w, r, apicode.InvalidBody, `type must be "artifact.removed" or "artifact.restored"`)
		return
	}
	var payload model.ArtifactRemovalEventPayload
	if len(input.Payload) > 0 {
		if err := json.Unmarshal(input.Payload, &payload); err != nil {
			core.WriteError(w, r, apicode.InvalidBody, "payload is not that of "+kind.Type()+": "+err.Error())
			return
		}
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
	event, err := s.AppendEvent(ctx, tx, kind.New(core.IssueOwner(key).Event(actor), actor, payload))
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
