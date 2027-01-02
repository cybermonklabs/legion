//go:build linux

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

type noticeFollower interface {
	Follow(ctx context.Context, subscriber string) (<-chan sessionlog.Notice, error)
}

var _ noticeFollower = (*sessionlog.PG)(nil)

type sessionLifecycle interface {
	noticeFollower
	EndedFileSessions(context.Context, []uuid.UUID) ([]uuid.UUID, error)
	EndedOrSetAside(context.Context, []uuid.UUID) ([]uuid.UUID, error)
}

func (e *Executor) followSessionEnds() {
	follower, ok := e.cfg.Log.(noticeFollower)
	if !ok {
		return
	}
	lifecycle, scans := e.cfg.Log.(sessionLifecycle)
	if !scans && e.cfg.IdleRelease <= 0 {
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
				notices, err = follower.Follow(e.ctx, "executor")
				if err != nil && e.ctx.Err() == nil {
					e.cfg.Logf("executor: follow session ends: %v", err)
				}
			}
			if !scans {
				return
			}
			if err := e.sweepFileState(lifecycle); err != nil && e.ctx.Err() == nil {
				e.cfg.Logf("executor: scan closed session file state: %v", err)
			}
			if err := e.sweepTold(lifecycle); err != nil && e.ctx.Err() == nil {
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
				if ok && notice.Session != uuid.Nil {
					e.nudgeIdle(notice.Session)
				}
				switch {
				case !ok:
					notices = nil
				case notice.Session == uuid.Nil:
					refresh()
				case !scans:
				case notice.Ended:
					e.removeFileState(notice.Session)
					e.forgetSessions(notice.Session)
				case notice.StateChanged:
					e.forgetSessions(notice.Session)
				}
			}
		}
	}()
}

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
