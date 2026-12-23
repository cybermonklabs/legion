package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// The document test hooks: mounted by routes() only when Deps.TestHooksEnabled is set, so the
// multiprocess suite (cmd/dispatch) can read and steer one process's rooms, and the task progress
// rollout rows (cmd/dispatch's twobuild_task_progress_test.go) one process's task progress worker.
// Each answers 404 TEST_HOOKS_OFF when the document service carries no test hooks
// (docs.Deps.TestHooks).

// documentTestHooks is the document service's test hook surface (docs.Service). It is reached by
// assertion rather than through docs.API, so the API every handler and test double implements
// does not carry test hooks.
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
// "expired": n}, ...}, "settlement_resumptions": [time, ...], "awareness_clients": n,
// "flush_released_holds": n}: what this process did with the document's rooms and owed settlement
// since it started (docs.RoomCounters), and how many awareness client entries its room of the
// document holds now.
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

// getSchemaRechecks answers {"passes": n, "closed": n, "live_window_ms": n}: the passes this
// process's schema-admission re-check made since it started, the writable document sockets they
// closed, and the live window that paces them (docs.Service.SchemaRechecks).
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

// getYjsState answers {"live": base64, "stored": base64}: this process's live room of the
// document as an encoded Yjs state, and the state a fresh load of its stored history decodes to
// (docs.Service.YjsState), each null where there is none.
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

// holdPersistenceInput is the body of POST /api/v1/artifacts/{id}/_test/hold-persistence.
type holdPersistenceInput struct {
	Duration string `json:"duration" required:"true"`
	// UntilFlush also ends the hold as another process's flush query for the document reaches
	// this process, once that query has read the room's not-yet-stored updates
	// (docs.Service.HoldRoomPersistenceUntilFlush); the duration then bounds a hold no such query
	// ends.
	UntilFlush bool `json:"until_flush,omitempty"`
}

// holdRoomPersistence takes {"duration": "<Go duration>"} and holds, for that long from now, every
// append of a browser update this process's rooms of the document make, or with "until_flush"
// until another process's flush query for the document arrives, if that comes first. 204 once the
// hold is set.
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

// armLiveWritePause arms a pause of the document's next live write at {point}
// (after-first-append or after-commit). 204 once armed; 409 PAUSE_ARMED when one already is.
func (s *server) armLiveWritePause(w http.ResponseWriter, r *http.Request) {
	armPauseHook(s, w, r, documentTestHooks.ArmLiveWritePause)
}

// awaitLiveWriteParked waits up to ?wait (pauseWait) for a write to park at the armed pause and
// answers {"parked": true}, or {"parked": false} when none did in that time.
func (s *server) awaitLiveWriteParked(w http.ResponseWriter, r *http.Request) {
	awaitPauseHook(s, w, r, documentTestHooks.AwaitLiveWriteParked, liveWritePauseBody)
}

// releaseLiveWritePause disarms the pause and lets the write parked there go on, answering
// {"parked": bool}: whether a write had parked.
func (s *server) releaseLiveWritePause(w http.ResponseWriter, r *http.Request) {
	releasePauseHook(s, w, r, documentTestHooks.ReleaseLiveWritePause, liveWritePauseBody)
}

// readTaskProgressWorker answers what this process's task progress worker has done since the
// service started (docs.Service.ReadTaskProgressWorker): {"boot_done": bool, "pause":
// "running"|"pausing"|"paused", "rounds": n, "last_round": {"number": n, "cause":
// "boot"|"owed", "drift_left": bool} or null}.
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

// pauseTaskProgressWorker asks this process's task progress worker to pause and answers its state
// once the worker holds at rest under the pause: after the round it ran as the pause was asked
// has ended, with no transaction and no owner lock of its own open
// (docs.Service.PauseTaskProgressWorker). It waits for that as long as the request lasts, and a
// request that ends first withdraws the pause. 409 PAUSE_ARMED where a pause is asked or held
// already; 404 PAUSE_NOT_ARMED where a resume withdrew this one first.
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

// resumeTaskProgressWorker ends the pause of this process's task progress worker and answers its
// state (docs.Service.ResumeTaskProgressWorker): the held worker runs a round only for a
// notification that came with the pause or while it held, or for a due time that came, and none on
// the resume's account. 404 PAUSE_NOT_ARMED where no pause is asked or held.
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
