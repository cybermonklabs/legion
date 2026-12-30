//go:build testhooks

package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const pauseParkedWait = 10 * time.Second

func pauseWait(w http.ResponseWriter, r *http.Request) (wait time.Duration, ok bool) {
	raw := r.URL.Query().Get("wait")
	if raw == "" {
		return pauseParkedWait, true
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed <= 0 {
		core.WriteError(w, r, apicode.WaitInput, `wait must be a positive Go duration, such as "10s"`)
		return 0, false
	}
	return parsed, true
}

type residentRooms struct {
	Rooms []string `json:"rooms"`
}

type liveAskAttributes struct {
	Blocks map[string]pmdoc.BlockValues `json:"blocks"`
}

type liveWritePauseState struct {
	Parked bool `json:"parked"`
}

func (s *server) listResidentRooms(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, residentRooms{Rooms: hooks.ResidentRooms()})
}

func (s *server) getLiveAskAttributes(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	blocks, err := hooks.AskBlockAttributes(r.Context(), r.PathValue("id"))
	if err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, liveAskAttributes{Blocks: blocks})
}

func (s *server) getRoomCounters(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	counters, err := hooks.RoomCounters(r.PathValue("id"))
	if err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, counters)
}

type holdVerdicts struct {
	Verdicts []docs.HoldVerdict `json:"verdicts"`
}

func (s *server) getHoldVerdicts(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	verdicts, err := hooks.HoldVerdicts(r.PathValue("id"))
	if err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, holdVerdicts{Verdicts: verdicts})
}

func (s *server) getSchemaRechecks(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	counts, err := hooks.SchemaRechecks()
	if err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, counts)
}

func (s *server) getYjsState(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.YjsState(r.Context(), r.PathValue("id"))
	if err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, state)
}

func (s *server) compactDocument(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	artifact, err := core.LoadArtifactRowByID(ctx, s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		w.WriteHeader(http.StatusConflict)
		return
	}
	one, err := hooks.CompactDocument(ctx, artifact.ID)
	if err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	if !one {
		w.WriteHeader(http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type holdPersistenceInput struct {
	Duration   string `json:"duration,omitempty"`
	UntilFlush bool   `json:"until_flush,omitempty"`
	Release    bool   `json:"release,omitempty"`
}

func (s *server) holdRoomPersistence(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	var input holdPersistenceInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.Release {
		if err := hooks.ReleaseRoomPersistenceHold(r.PathValue("id")); err != nil {
			core.WriteDocumentTestHookError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	duration, err := time.ParseDuration(input.Duration)
	if err != nil || duration <= 0 {
		core.WriteError(w, r, apicode.DurationInput, `duration must be a positive Go duration, such as "300ms"`)
		return
	}
	hold := hooks.HoldRoomPersistence
	if input.UntilFlush {
		hold = hooks.HoldRoomPersistenceUntilFlush
	}
	if err := hold(r.PathValue("id"), duration); err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func armPauseHook[P ~string](s *server, w http.ResponseWriter, r *http.Request, arm func(core.DocumentTestHooks, string, P) error) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	if err := arm(hooks, r.PathValue("id"), P(r.PathValue("point"))); err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func awaitPauseHook[P ~string](s *server, w http.ResponseWriter, r *http.Request, await func(core.DocumentTestHooks, context.Context, string, P) error, state func(parked bool) any) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	wait, ok := pauseWait(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	err := await(hooks, ctx, r.PathValue("id"), P(r.PathValue("point")))
	switch {
	case err == nil:
		core.WriteJSON(w, http.StatusOK, state(true))
	case errors.Is(err, context.DeadlineExceeded):
		core.WriteJSON(w, http.StatusOK, state(false))
	default:
		core.WriteDocumentTestHookError(w, r, err)
	}
}

func releasePauseHook[P ~string](s *server, w http.ResponseWriter, r *http.Request, release func(core.DocumentTestHooks, string, P) (bool, error), state func(parked bool) any) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	parked, err := release(hooks, r.PathValue("id"), P(r.PathValue("point")))
	if err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, state(parked))
}

func liveWritePauseBody(parked bool) any { return liveWritePauseState{Parked: parked} }

func (s *server) armLiveWritePause(w http.ResponseWriter, r *http.Request) {
	armPauseHook(s, w, r, core.DocumentTestHooks.ArmLiveWritePause)
}

func (s *server) awaitLiveWriteParked(w http.ResponseWriter, r *http.Request) {
	awaitPauseHook(s, w, r, core.DocumentTestHooks.AwaitLiveWriteParked, liveWritePauseBody)
}

func (s *server) releaseLiveWritePause(w http.ResponseWriter, r *http.Request) {
	releasePauseHook(s, w, r, core.DocumentTestHooks.ReleaseLiveWritePause, liveWritePauseBody)
}

func (s *server) readTaskProgressWorker(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.ReadTaskProgressWorker()
	if err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, state)
}

func (s *server) pauseTaskProgressWorker(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.PauseTaskProgressWorker(r.Context())
	if err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, state)
}

func (s *server) resumeTaskProgressWorker(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.ResumeTaskProgressWorker()
	if err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, state)
}
