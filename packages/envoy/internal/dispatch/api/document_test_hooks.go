package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// The document test hooks: mounted by routes() only when Deps.TestHooksEnabled is set, so the
// multiprocess suite (cmd/dispatch) can read and steer one process's rooms. Each answers 404
// TEST_HOOKS_OFF when the document service carries no test hooks (docs.Deps.TestHooks).

// documentTestHooks is the document service's test hook surface (docs.Service). It is reached by
// assertion rather than through docs.API, so the API every handler and test double implements
// does not carry test hooks.
type documentTestHooks interface {
	ResidentRooms() []string
	AskBlockAttributes(ctx context.Context, artifactID string) (map[string]map[string]any, error)
	RoomCounters(artifactID string) (docs.RoomCounters, error)
	HoldRoomPersistence(artifactID string, duration time.Duration) error
	ArmLiveWritePause(artifactID string, point docs.LiveWritePausePoint) error
	AwaitLiveWriteParked(ctx context.Context, artifactID string, point docs.LiveWritePausePoint) error
	ReleaseLiveWritePause(artifactID string, point docs.LiveWritePausePoint) (bool, error)
	ArmOwedVersionFaultForTest(artifactID string, fault docs.OwedVersionFault) error
	ArmDeferredWriteFault(artifactID string, fault docs.DeferredWriteFault) error
}

// liveWriteParkedWait is how long GET .../_test/live-write-pauses/{point} waits for a write to
// park when the request names no ?wait.
const liveWriteParkedWait = 10 * time.Second

// requireDocumentTestHooks authenticates the caller, as every test hook does, and answers the
// document service's test hooks.
func (s *server) requireDocumentTestHooks(w http.ResponseWriter, r *http.Request) (documentTestHooks, bool) {
	if !s.requireAuthenticated(w, r) {
		return nil, false
	}
	hooks, ok := s.deps.Docs.(documentTestHooks)
	if !ok {
		writeDocumentTestHookError(w, r, docs.ErrTestHooksOff)
		return nil, false
	}
	return hooks, true
}

func writeDocumentTestHookError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, docs.ErrTestHooksOff):
		writeError(w, r, apicode.TestHooksOff, err.Error())
	case errors.Is(err, docs.ErrLiveWritePausePoint):
		writeError(w, r, apicode.PausePointInput, err.Error()+"; want one of "+quotedNames(docs.LiveWritePausePoints))
	case errors.Is(err, docs.ErrLiveWritePauseArmed):
		writeError(w, r, apicode.PauseArmed, err.Error())
	case errors.Is(err, docs.ErrLiveWritePauseNotArmed):
		writeError(w, r, apicode.PauseNotArmed, err.Error())
	case errors.Is(err, docs.ErrOwedVersionFault):
		writeError(w, r, apicode.FaultInput, fmt.Sprintf("%v; want one of %q", err, docs.OwedVersionFaults))
	case errors.Is(err, docs.ErrDeferredWriteFault):
		writeError(w, r, apicode.FaultInput, err.Error()+"; want one of "+quotedNames(docs.DeferredWriteFaults))
	case errors.Is(err, docs.ErrDeferredWriteFaultArmed):
		writeError(w, r, apicode.FaultArmed, err.Error())
	default:
		writeError(w, r, apicode.TestHookFailed, err.Error())
	}
}

// quotedNames is names as a refusal lists them: each quoted, comma-separated.
func quotedNames[S ~string](names []S) string {
	quoted := make([]string, len(names))
	for index, name := range names {
		quoted[index] = `"` + string(name) + `"`
	}
	return strings.Join(quoted, ", ")
}

// residentRooms is the body GET /api/v1/artifacts/_test/rooms answers.
type residentRooms struct {
	Rooms []string `json:"rooms"`
}

// liveAskAttributes is the body GET /api/v1/artifacts/{id}/_test/ask-attributes answers: each ask
// block of the live document, by block id, with every attribute but its id.
type liveAskAttributes struct {
	Blocks map[string]map[string]any `json:"blocks"`
}

// liveWritePauseState is the body the GET and the DELETE of
// /api/v1/artifacts/{id}/_test/live-write-pauses/{point} answer.
type liveWritePauseState struct {
	Parked bool `json:"parked"`
}

// listResidentRooms answers {"rooms": [artifact id, ...]}: the documents this process holds a
// room of now.
func (s *server) listResidentRooms(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, residentRooms{Rooms: hooks.ResidentRooms()})
}

// getLiveAskAttributes answers {"blocks": {block id: {attribute: value, ...}}}: the attributes
// each ask block holds in this process's live tree of the document
// (docs.Service.AskBlockAttributes).
func (s *server) getLiveAskAttributes(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	blocks, err := hooks.AskBlockAttributes(r.Context(), r.PathValue("id"))
	if err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, liveAskAttributes{Blocks: blocks})
}

// getRoomCounters answers {"room_failures": n, "lock_waiting_compactions": n, "room_closes": n,
// "notified_head": n, "swept_head": n, "listen_stands": n, "notified_issue_closes": n,
// "rechecked_issue_closes": n, "relayed_awareness": {client: {"states": n, "removals": n,
// "expired": n}, ...}, "settlement_resumptions": [time, ...], "awareness_clients": n}: what this
// process did with the document's rooms and owed settlement since it started (docs.RoomCounters),
// and how many awareness client entries its room of the document holds now.
func (s *server) getRoomCounters(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	counters, err := hooks.RoomCounters(r.PathValue("id"))
	if err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, counters)
}

// holdPersistenceInput is the body of POST /api/v1/artifacts/{id}/_test/hold-persistence.
type holdPersistenceInput struct {
	Duration string `json:"duration" required:"true"`
}

// holdRoomPersistence takes {"duration": "<Go duration>"} and holds, for that long from now, every
// append of a browser update this process's rooms of the document make. 204 once the hold is set.
func (s *server) holdRoomPersistence(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	var input holdPersistenceInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	duration, err := time.ParseDuration(input.Duration)
	if err != nil || duration <= 0 {
		writeError(w, r, apicode.DurationInput, `duration must be a positive Go duration, such as "300ms"`)
		return
	}
	if err := hooks.HoldRoomPersistence(r.PathValue("id"), duration); err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// armLiveWritePause arms a pause of the document's next live write at {point}
// (docs.LiveWritePausePoints). 204 once armed; 409 PAUSE_ARMED when one already is.
func (s *server) armLiveWritePause(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	if err := hooks.ArmLiveWritePause(r.PathValue("id"), docs.LiveWritePausePoint(r.PathValue("point"))); err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// awaitLiveWriteParked waits up to ?wait (a Go duration, default liveWriteParkedWait) for a write
// to park at the armed pause and answers {"parked": true}, or {"parked": false} when none did in
// that time.
func (s *server) awaitLiveWriteParked(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	wait := liveWriteParkedWait
	if raw := r.URL.Query().Get("wait"); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			writeError(w, r, apicode.WaitInput, `wait must be a positive Go duration, such as "10s"`)
			return
		}
		wait = parsed
	}
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	err := hooks.AwaitLiveWriteParked(ctx, r.PathValue("id"), docs.LiveWritePausePoint(r.PathValue("point")))
	switch {
	case err == nil:
		WriteJSON(w, http.StatusOK, liveWritePauseState{Parked: true})
	case errors.Is(err, context.DeadlineExceeded):
		WriteJSON(w, http.StatusOK, liveWritePauseState{Parked: false})
	default:
		writeDocumentTestHookError(w, r, err)
	}
}

// releaseLiveWritePause disarms the pause and lets the write parked there go on, answering
// {"parked": bool}: whether a write had parked.
func (s *server) releaseLiveWritePause(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	parked, err := hooks.ReleaseLiveWritePause(r.PathValue("id"), docs.LiveWritePausePoint(r.PathValue("point")))
	if err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, liveWritePauseState{Parked: parked})
}

// armOwedVersionFault arms {fault} (docs.OwedVersionFaults) on this process's version writes of the
// document and their payments of the block index its latest version owes
// (docs.Service.ArmOwedVersionFaultForTest). 204 once armed, an armed fault included; 400
// FAULT_INPUT for another fault.
func (s *server) armOwedVersionFault(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	if err := hooks.ArmOwedVersionFaultForTest(r.PathValue("id"), docs.OwedVersionFault(r.PathValue("fault"))); err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) armDeferredWriteFault(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	if err := hooks.ArmDeferredWriteFault(r.PathValue("id"), docs.DeferredWriteFault(r.PathValue("fault"))); err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
