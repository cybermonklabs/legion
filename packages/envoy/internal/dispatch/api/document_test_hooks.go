package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

type documentTestHooks interface {
	ResidentRooms() []string
	AskBlockAttributes(ctx context.Context, artifactID string) (map[string]map[string]any, error)
	RoomCounters(artifactID string) (docs.RoomCounters, error)
	HoldVerdicts(artifactID string) ([]docs.HoldVerdict, error)
	YjsState(ctx context.Context, artifactID string) (docs.YjsState, error)
	HoldRoomPersistence(artifactID string, duration time.Duration) error
	HoldRoomPersistenceUntilFlush(artifactID string, duration time.Duration) error
	ArmLiveWritePause(artifactID string, point docs.LiveWritePausePoint) error
	AwaitLiveWriteParked(ctx context.Context, artifactID string, point docs.LiveWritePausePoint) error
	ReleaseLiveWritePause(artifactID string, point docs.LiveWritePausePoint) (bool, error)
	ArmSocketPause(artifactID string, point docs.SocketPausePoint) error
	AwaitSocketParked(ctx context.Context, artifactID string, point docs.SocketPausePoint) error
	ReleaseSocketPause(artifactID string, point docs.SocketPausePoint) (bool, error)
	ArmWritePause(artifactID string, point docs.WritePausePoint) error
	AwaitWriteParked(ctx context.Context, artifactID string, point docs.WritePausePoint) error
	ReleaseWritePause(artifactID string, point docs.WritePausePoint) (bool, error)
	PauseWrite(ctx context.Context, artifactID string, point docs.WritePausePoint)
	ReadTaskProgressWorker() (docs.TaskProgressWorkerState, error)
	PauseTaskProgressWorker(ctx context.Context) (docs.TaskProgressWorkerState, error)
	ResumeTaskProgressWorker() (docs.TaskProgressWorkerState, error)
	SchemaRechecks() (docs.SchemaRecheckCounts, error)
}

// pauseParkedWait is how long a GET of a pause (.../_test/live-write-pauses/{point},
// .../_test/socket-pauses/{point}, .../_test/write-pauses/{point}) waits for a caller to park when
// the request names no ?wait.
const pauseParkedWait = 10 * time.Second

// pauseWait is how long a GET of a pause waits for a caller to park: ?wait, a positive Go
// duration, or pauseParkedWait where the request names none. Any other ?wait is answered 400
// WAIT_INPUT, and ok is false.
func pauseWait(w http.ResponseWriter, r *http.Request) (wait time.Duration, ok bool) {
	raw := r.URL.Query().Get("wait")
	if raw == "" {
		return pauseParkedWait, true
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed <= 0 {
		writeError(w, r, apicode.WaitInput, `wait must be a positive Go duration, such as "10s"`)
		return 0, false
	}
	return parsed, true
}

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
		writeError(w, r, apicode.PausePointInput, err.Error()+`; want "after-first-append" or "after-commit"`)
	case errors.Is(err, docs.ErrSocketPausePoint):
		writeError(w, r, apicode.PausePointInput, err.Error()+`; want "before-token" or "after-token-read"`)
	case errors.Is(err, docs.ErrWritePausePoint):
		writeError(w, r, apicode.PausePointInput, err.Error()+`; want "after-read"`)
	case errors.Is(err, docs.ErrLiveWritePauseArmed), errors.Is(err, docs.ErrSocketPauseArmed), errors.Is(err, docs.ErrWritePauseArmed),
		errors.Is(err, docs.ErrTaskProgressPauseArmed):
		writeError(w, r, apicode.PauseArmed, err.Error())
	case errors.Is(err, docs.ErrLiveWritePauseNotArmed), errors.Is(err, docs.ErrSocketPauseNotArmed), errors.Is(err, docs.ErrWritePauseNotArmed),
		errors.Is(err, docs.ErrTaskProgressPauseNotArmed):
		writeError(w, r, apicode.PauseNotArmed, err.Error())
	default:
		writeError(w, r, apicode.TestHookFailed, err.Error())
	}
}

type residentRooms struct {
	Rooms []string `json:"rooms"`
}

type liveAskAttributes struct {
	Blocks map[string]map[string]any `json:"blocks"`
}

type liveWritePauseState struct {
	Parked bool `json:"parked"`
}

func (s *server) listResidentRooms(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, residentRooms{Rooms: hooks.ResidentRooms()})
}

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

// holdVerdicts is the body GET /api/v1/artifacts/{id}/_test/hold-verdicts answers.
type holdVerdicts struct {
	Verdicts []docs.HoldVerdict `json:"verdicts"`
}

// getHoldVerdicts answers {"verdicts": [{"socket": n, "offer": n, "verdict": "held" | "released" |
// "dropped by close"}, ...]}: what the store hold of this process decided for each SyncStatus it
// was offered for a socket of the document, in the order offered (docs.Service.HoldVerdicts).
func (s *server) getHoldVerdicts(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	verdicts, err := hooks.HoldVerdicts(r.PathValue("id"))
	if err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, holdVerdicts{Verdicts: verdicts})
}

func (s *server) getSchemaRechecks(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	counts, err := hooks.SchemaRechecks()
	if err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, counts)
}

func (s *server) getYjsState(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.YjsState(r.Context(), r.PathValue("id"))
	if err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, state)
}

type holdPersistenceInput struct {
	Duration   string `json:"duration" required:"true"`
	UntilFlush bool   `json:"until_flush,omitempty"`
}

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
	hold := hooks.HoldRoomPersistence
	if input.UntilFlush {
		hold = hooks.HoldRoomPersistenceUntilFlush
	}
	if err := hold(r.PathValue("id"), duration); err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// The three handlers of a kind of pause - a live write's, a document socket's token step's
// (safe_delete_test_hooks.go), a write of caller content's (write_pause_test_hooks.go) - differ
// only in the point type they read {point} as, the hooks' method they call and the body they
// answer, so each kind's are the three below with its own.

// armPauseHook arms a pause of the document {id} at {point} through arm: 204 once armed; 409
// PAUSE_ARMED when one already is.
func armPauseHook[P ~string](s *server, w http.ResponseWriter, r *http.Request, arm func(documentTestHooks, string, P) error) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	if err := arm(hooks, r.PathValue("id"), P(r.PathValue("point"))); err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// awaitPauseHook waits up to ?wait (pauseWait) for a caller to park at the pause armed for {id}
// and {point} through await, and answers state(true), or state(false) when none did in that time.
func awaitPauseHook[P ~string](s *server, w http.ResponseWriter, r *http.Request, await func(documentTestHooks, context.Context, string, P) error, state func(parked bool) any) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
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
		WriteJSON(w, http.StatusOK, state(true))
	case errors.Is(err, context.DeadlineExceeded):
		WriteJSON(w, http.StatusOK, state(false))
	default:
		writeDocumentTestHookError(w, r, err)
	}
}

// releasePauseHook disarms the pause armed for {id} and {point} through release, lets the caller
// parked there go on, and answers state(parked): whether one had parked.
func releasePauseHook[P ~string](s *server, w http.ResponseWriter, r *http.Request, release func(documentTestHooks, string, P) (bool, error), state func(parked bool) any) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	parked, err := release(hooks, r.PathValue("id"), P(r.PathValue("point")))
	if err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, state(parked))
}

func liveWritePauseBody(parked bool) any { return liveWritePauseState{Parked: parked} }

func (s *server) armLiveWritePause(w http.ResponseWriter, r *http.Request) {
	armPauseHook(s, w, r, documentTestHooks.ArmLiveWritePause)
}

// awaitLiveWriteParked waits up to ?wait (pauseWait) for a write to park at the armed pause and
// answers {"parked": true}, or {"parked": false} when none did in that time.
func (s *server) awaitLiveWriteParked(w http.ResponseWriter, r *http.Request) {
	awaitPauseHook(s, w, r, documentTestHooks.AwaitLiveWriteParked, liveWritePauseBody)
}

func (s *server) releaseLiveWritePause(w http.ResponseWriter, r *http.Request) {
	releasePauseHook(s, w, r, documentTestHooks.ReleaseLiveWritePause, liveWritePauseBody)
}

func (s *server) readTaskProgressWorker(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.ReadTaskProgressWorker()
	if err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, state)
}

func (s *server) pauseTaskProgressWorker(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.PauseTaskProgressWorker(r.Context())
	if err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, state)
}

func (s *server) resumeTaskProgressWorker(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.ResumeTaskProgressWorker()
	if err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, state)
}
