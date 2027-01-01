//go:build testhooks

package documents

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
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

type roomLimitInput struct {
	Full bool `json:"full" required:"true"`
}

func (s *Server) holdRoomLimit(w http.ResponseWriter, r *http.Request) {
	hooks, ok := documentkit.Of(s.Server).RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	var input roomLimitInput
	if err := core.DecodeJSONTestHook(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := hooks.HoldRoomLimit(input.Full); err != nil {
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type liveAskAttributes struct {
	Blocks map[string]pmdoc.BlockValues `json:"blocks"`
}

type liveWritePauseState struct {
	Parked bool `json:"parked"`
}

func (s *Server) listResidentRooms(w http.ResponseWriter, r *http.Request) {
	hooks, ok := documentkit.Of(s.Server).RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, residentRooms{Rooms: hooks.ResidentRooms()})
}

func (s *Server) getLiveAskAttributes(w http.ResponseWriter, r *http.Request) {
	hooks, ok := documentkit.Of(s.Server).RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	blocks, err := hooks.AskBlockAttributes(r.Context(), r.PathValue("id"))
	if err != nil {
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, liveAskAttributes{Blocks: blocks})
}

func (s *Server) getRoomCounters(w http.ResponseWriter, r *http.Request) {
	hooks, ok := documentkit.Of(s.Server).RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	counters, err := hooks.RoomCounters(r.PathValue("id"))
	if err != nil {
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, counters)
}

type holdVerdicts struct {
	Verdicts []docs.HoldVerdict `json:"verdicts"`
}

func (s *Server) getHoldVerdicts(w http.ResponseWriter, r *http.Request) {
	hooks, ok := documentkit.Of(s.Server).RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	verdicts, err := hooks.HoldVerdicts(r.PathValue("id"))
	if err != nil {
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, holdVerdicts{Verdicts: verdicts})
}

func (s *Server) getSchemaRechecks(w http.ResponseWriter, r *http.Request) {
	hooks, ok := documentkit.Of(s.Server).RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	counts, err := hooks.SchemaRechecks()
	if err != nil {
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	if plantSchemaRechecksCalls.Add(1) > 1 { // PLANT field-renamed-after-first
		core.WriteJSON(w, http.StatusOK, map[string]int64{"passes": counts.Passes, "closed_sockets": counts.Closed, "live_window_ms": counts.LiveWindowMs})
		return
	}
	core.WriteJSON(w, http.StatusOK, counts)
}

var plantSchemaRechecksCalls atomic.Int64

func (s *Server) getYjsState(w http.ResponseWriter, r *http.Request) {
	hooks, ok := documentkit.Of(s.Server).RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.YjsState(r.Context(), r.PathValue("id"))
	if err != nil {
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, state)
}

type holdPersistenceInput struct {
	Duration string `json:"duration,omitempty"`
	Release  bool   `json:"release,omitempty"`
}

func (s *Server) holdRoomPersistence(w http.ResponseWriter, r *http.Request) {
	hooks, ok := documentkit.Of(s.Server).RequireDocumentTestHooks(w, r)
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
			documentkit.WriteDocumentTestHookError(w, r, err)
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
	if err := hooks.HoldRoomPersistence(r.PathValue("id"), duration); err != nil {
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func armPauseHook[P ~string](s *core.Server, w http.ResponseWriter, r *http.Request, arm func(documentkit.DocumentTestHooks, string, P) error) {
	hooks, ok := documentkit.Of(s).RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	if err := arm(hooks, r.PathValue("id"), P(r.PathValue("point"))); err != nil {
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func awaitPauseHook[P ~string](s *core.Server, w http.ResponseWriter, r *http.Request, await func(documentkit.DocumentTestHooks, context.Context, string, P) error, state func(parked bool) any) {
	hooks, ok := documentkit.Of(s).RequireDocumentTestHooks(w, r)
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
		documentkit.WriteDocumentTestHookError(w, r, err)
	}
}

func releasePauseHook[P ~string](s *core.Server, w http.ResponseWriter, r *http.Request, release func(documentkit.DocumentTestHooks, string, P) (bool, error), state func(parked bool) any) {
	hooks, ok := documentkit.Of(s).RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	parked, err := release(hooks, r.PathValue("id"), P(r.PathValue("point")))
	if err != nil {
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, state(parked))
}

func liveWritePauseBody(parked bool) any { return liveWritePauseState{Parked: parked} }

func (s *Server) armLiveWritePause(w http.ResponseWriter, r *http.Request) {
	armPauseHook(s.Server, w, r, documentkit.DocumentTestHooks.ArmLiveWritePause)
}

func (s *Server) awaitLiveWriteParked(w http.ResponseWriter, r *http.Request) {
	awaitPauseHook(s.Server, w, r, documentkit.DocumentTestHooks.AwaitLiveWriteParked, liveWritePauseBody)
}

func (s *Server) releaseLiveWritePause(w http.ResponseWriter, r *http.Request) {
	releasePauseHook(s.Server, w, r, documentkit.DocumentTestHooks.ReleaseLiveWritePause, liveWritePauseBody)
}
