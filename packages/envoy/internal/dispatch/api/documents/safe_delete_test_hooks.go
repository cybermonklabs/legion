//go:build testhooks

package documents

import (
	"context"

	"fmt"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type safeDeleteSwitchesInput safedeletehooks.Settings

func (s *Server) setSafeDeleteSwitches(w http.ResponseWriter, r *http.Request) {
	if s.Deps.TestHooks.SafeDelete == nil {
		core.WriteError(w, r, apicode.TestHooksOff, "this server holds no switches of the safe delete")
		return
	}
	var input safeDeleteSwitchesInput
	if err := core.DecodeJSONTestHook(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for _, span := range []struct {
		member string
		value  int64
	}{
		{"store_delay_ms", input.StoreDelayMS},
		{"observer_delay_ms", input.ObserverDelayMS},
	} {
		if span.value < 0 {
			core.WriteError(w, r, apicode.InvalidBody, span.member+" must be 0 or more")
			return
		}
	}
	for _, document := range []struct {
		member string
		id     *string
	}{
		{"hold_off_artifact", &input.HoldOffArtifact},
		{"fail_next_append", &input.FailNextAppend},
		{"settlement_commit_pause", &input.SettlementCommitPause},
		{"parked_append_pause", &input.ParkedAppendPause},
	} {
		if *document.id == "" {
			continue
		}
		parsed, err := uuid.Parse(*document.id)
		if err != nil {
			core.WriteError(w, r, apicode.InvalidBody, document.member+" must be a uuid, a document's id, or empty for none")
			return
		}
		*document.id = parsed.String()
	}
	s.Deps.TestHooks.SafeDelete.Set(safedeletehooks.Settings(input))
	w.WriteHeader(http.StatusNoContent)
}

type deleteMarkInput struct {
	Action string `json:"action" required:"true" enum:"mark,clear"`
}

const deleteMarkHookStatement = `
	insert into artifact_deletions as d (artifact_id, deleted_at, deleted_by, delete_count)
	values ($1, now(), $2::jsonb, 1)
	on conflict (artifact_id) do update
		set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by, delete_count = d.delete_count + 1`

const clearMarkHookStatement = `
	with cleared as (
		update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1
		returning artifact_id
	)
	update doc_room_state as state set removed = false, removed_at = null
	from cleared where state.artifact_id = cleared.artifact_id`

func (s *Server) writeDeleteMarkHook(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	var input deleteMarkInput
	if err := core.DecodeJSONTestHook(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	tx, artifact, _, _, ok := s.openArtifactWrite(w, r, true)
	if !ok {
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if artifact.Kind != "doc" || (artifact.IssueKey == nil && artifact.Project == "") {
		core.WriteError(w, r, apicode.ArtifactKindMismatch, fmt.Sprintf(
			"artifact %s (%s) is no document of an issue or a project; only such a document is marked deleted", artifact.Slug, artifact.Name))
		return
	}
	if input.Action != "mark" && input.Action != "clear" {
		core.WriteError(w, r, apicode.InvalidBody, `action must be "mark" or "clear"`)
		return
	}
	mark := input.Action == "mark"
	if mark == (artifact.DeletedAt != nil) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var signals docs.RoomSignals
	if mark {
		deletedBy, err := core.EncodeJSON(actor)
		if err == nil {
			_, err = tx.Exec(ctx, deleteMarkHookStatement, artifact.ID, deletedBy)
		}
		if err == nil {
			signals, err = docs.AnnounceDocumentRemoved(ctx, tx, artifact.ID)
		}
		if err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("mark the document %s deleted: %w", artifact.ID, err))
			return
		}
	} else if _, err := tx.Exec(ctx, clearMarkHookStatement, artifact.ID); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("clear the delete mark of the document %s: %w", artifact.ID, err))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Deps.Docs.PublishRoomSignals(signals)
	if !mark {
		s.Deps.Docs.Reread()
	}
	if mark {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), store.ServerTransactionBound)
		err := s.Deps.Docs.CloseDeletedRoom(closing, artifact.ID)
		cancel()
		if err != nil {
			slog.Error("dispatch: close the editor room of a document the delete-mark hook marked", "artifact", artifact.ID, "error", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

type socketPauseState struct {
	Parked bool `json:"parked"`
}

func socketPauseBody(parked bool) any { return socketPauseState{Parked: parked} }

func (s *Server) armSocketPause(w http.ResponseWriter, r *http.Request) {
	armPauseHook(s.Server, w, r, documentkit.DocumentTestHooks.ArmSocketPause)
}

func (s *Server) awaitSocketParked(w http.ResponseWriter, r *http.Request) {
	awaitPauseHook(s.Server, w, r, documentkit.DocumentTestHooks.AwaitSocketParked, socketPauseBody)
}

func (s *Server) releaseSocketPause(w http.ResponseWriter, r *http.Request) {
	releasePauseHook(s.Server, w, r, documentkit.DocumentTestHooks.ReleaseSocketPause, socketPauseBody)
}
