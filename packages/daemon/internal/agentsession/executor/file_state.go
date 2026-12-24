package executor

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

// sessionLifecycle is what the executor reads to drop what it keeps of a session beyond its calls:
// a file session's revision state when it ends, and the sessions told the group-only notice
// (Executor.told) when they end or are set aside.
type sessionLifecycle interface {
	Follow(ctx context.Context, subscriber string) (<-chan sessionlog.Notice, error)
	EndedFileSessions(context.Context, []uuid.UUID) ([]uuid.UUID, error)
	EndedOrSetAside(context.Context, []uuid.UUID) ([]uuid.UUID, error)
}

// followSessionEnds drops per-session state as sessions end or are set aside: on each commit notice
// that says so, and by a sweep at start, after a redial (which may have missed notices) and each
// minute.
func (e *Executor) followSessionEnds() {
	log, ok := e.cfg.Log.(sessionLifecycle)
	if !ok {
		return
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		var notices <-chan sessionlog.Notice
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		refresh := func() {
			if notices == nil {
				var err error
				notices, err = log.Follow(e.ctx, "executor")
				if err != nil && e.ctx.Err() == nil {
					e.cfg.Logf("executor: follow session ends: %v", err)
				}
			}
			if err := e.sweepFileState(log); err != nil && e.ctx.Err() == nil {
				e.cfg.Logf("executor: scan closed session file state: %v", err)
			}
			if err := e.sweepTold(log); err != nil && e.ctx.Err() == nil {
				e.cfg.Logf("executor: scan ended and set-aside sessions: %v", err)
			}
		}
		refresh()
		for {
			select {
			case <-e.ctx.Done():
				return
			case <-tick.C:
				refresh()
			case notice, ok := <-notices:
				switch {
				case !ok:
					notices = nil
				case notice.Session == uuid.Nil:
					refresh() // A listener reconnect may have missed a session end.
				case notice.Ended:
					e.removeFileState(notice.Session)
					e.forgetSessions(notice.Session)
				case notice.StateChanged:
					// Set aside or released: a released session's model is told again.
					e.forgetSessions(notice.Session)
				}
			}
		}
	}()
}

// sweepTold forgets the told sessions that ended or were set aside while no notice said so.
func (e *Executor) sweepTold(log sessionLifecycle) error {
	e.mu.Lock()
	told := slices.Collect(maps.Keys(e.told))
	e.mu.Unlock()
	if len(told) == 0 {
		return nil
	}
	gone, err := log.EndedOrSetAside(e.ctx, told)
	if err != nil {
		return err
	}
	e.forgetSessions(gone...)
	return nil
}

func (e *Executor) removeFileState(session uuid.UUID) {
	// SessionEnded is durable and there can be no new valid tool starts.
	// Remove only this cache, not the executor's recovery or output files.
	path := filepath.Join(sessionDir(e.cfg.Dir, session), toolwrap.FileState)
	if err := os.RemoveAll(path); err != nil {
		e.cfg.Logf("executor: remove closed session %s file state: %v", session, err)
	}
}

func (e *Executor) sweepFileState(log sessionLifecycle) error {
	dir, err := os.Open(e.cfg.Dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	for {
		entries, err := dir.ReadDir(256)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		var sessions []uuid.UUID
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			id, parseErr := uuid.Parse(entry.Name())
			if parseErr != nil || id.String() != entry.Name() {
				continue
			}
			if info, err := os.Lstat(filepath.Join(sessionDir(e.cfg.Dir, id), toolwrap.FileState)); err == nil && info.IsDir() {
				sessions = append(sessions, id)
			}
		}
		if len(sessions) > 0 {
			ended, err := log.EndedFileSessions(e.ctx, sessions)
			if err != nil {
				return err
			}
			for _, id := range ended {
				e.removeFileState(id)
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}
