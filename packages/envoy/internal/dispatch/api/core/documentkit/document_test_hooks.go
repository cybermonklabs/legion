//go:build testhooks

package documentkit

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

type DocumentTestHooks interface {
	ResidentRooms() []string
	HoldRoomLimit(full bool) error
	AskBlockAttributes(ctx context.Context, artifactID string) (map[string]pmdoc.BlockValues, error)
	RoomCounters(artifactID string) (docs.RoomCounters, error)
	HoldVerdicts(artifactID string) ([]docs.HoldVerdict, error)
	YjsState(ctx context.Context, artifactID string) (docs.YjsState, error)
	HoldRoomPersistence(artifactID string, duration time.Duration) error
	ReleaseRoomPersistenceHold(artifactID string) error
	ArmLiveWritePause(artifactID string, point docs.LiveWritePausePoint) error
	AwaitLiveWriteParked(ctx context.Context, artifactID string, point docs.LiveWritePausePoint) error
	ReleaseLiveWritePause(artifactID string, point docs.LiveWritePausePoint) (bool, error)
	ArmSocketPause(artifactID string, point docs.SocketPausePoint) error
	AwaitSocketParked(ctx context.Context, artifactID string, point docs.SocketPausePoint) error
	ReleaseSocketPause(artifactID string, point docs.SocketPausePoint) (bool, error)
	ArmWritePause(artifactID string, point docs.WritePausePoint) error
	AwaitWriteParked(ctx context.Context, artifactID string, point docs.WritePausePoint) error
	ReleaseWritePause(artifactID string, point docs.WritePausePoint) (bool, error)
	ArmCompactionPause(artifactID string, point docs.CompactionPausePoint) error
	AwaitCompactionParked(ctx context.Context, artifactID string, point docs.CompactionPausePoint) error
	ReleaseCompactionPause(artifactID string, point docs.CompactionPausePoint) (bool, error)
	ForceCompaction(ctx context.Context, artifactID string, hold time.Duration) (docs.ForcedCompaction, error)
	PauseWrite(ctx context.Context, artifactID string, point docs.WritePausePoint)
	HoldFailedEviction(artifactID string, hold func()) error
	ReadTaskProgressWorker() (docs.TaskProgressWorkerState, error)
	PauseTaskProgressWorker(ctx context.Context) (docs.TaskProgressWorkerState, error)
	ResumeTaskProgressWorker() (docs.TaskProgressWorkerState, error)
	SchemaRechecks() (docs.SchemaRecheckCounts, error)
	SetRoomFaults(settings roombus.FaultSettings) error
	RoomFaultState() roombus.FaultState
}

func (s *Server) RequireDocumentTestHooks(w http.ResponseWriter, r *http.Request) (DocumentTestHooks, bool) {
	hooks, ok := s.Deps.Docs.(DocumentTestHooks)
	if !ok {
		WriteDocumentTestHookError(w, r, docs.ErrTestHooksOff)
		return nil, false
	}
	return hooks, true
}

func WriteDocumentTestHookError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, docs.ErrTestHooksOff):
		core.WriteError(w, r, apicode.TestHooksOff, err.Error())
	case errors.Is(err, docs.ErrLiveWritePausePoint):
		core.WriteError(w, r, apicode.PausePointInput, err.Error()+`; want "before-lock", "after-first-append" or "after-commit"`)
	case errors.Is(err, docs.ErrSocketPausePoint):
		core.WriteError(w, r, apicode.PausePointInput, err.Error()+`; want "before-token" or "after-token-read"`)
	case errors.Is(err, docs.ErrWritePausePoint):
		core.WriteError(w, r, apicode.PausePointInput, err.Error()+`; want "after-read"`)
	case errors.Is(err, docs.ErrCompactionPausePoint):
		core.WriteError(w, r, apicode.PausePointInput, err.Error()+`; want "after-fold"`)
	case errors.Is(err, docs.ErrLiveWritePauseArmed), errors.Is(err, docs.ErrSocketPauseArmed), errors.Is(err, docs.ErrWritePauseArmed),
		errors.Is(err, docs.ErrTaskProgressPauseArmed), errors.Is(err, docs.ErrCompactionPauseArmed):
		core.WriteError(w, r, apicode.PauseArmed, err.Error())
	case errors.Is(err, docs.ErrLiveWritePauseNotArmed), errors.Is(err, docs.ErrSocketPauseNotArmed), errors.Is(err, docs.ErrWritePauseNotArmed),
		errors.Is(err, docs.ErrTaskProgressPauseNotArmed), errors.Is(err, docs.ErrCompactionPauseNotArmed):
		core.WriteError(w, r, apicode.PauseNotArmed, err.Error())
	default:
		slog.Warn("dispatch: a document test hook failed", apirefusal.LogFields(err)...)
		core.WriteError(w, r, apicode.TestHookFailed, cmp.Or(core.UnreadableDocumentWords(err), "the document test hook failed"))
	}
}
