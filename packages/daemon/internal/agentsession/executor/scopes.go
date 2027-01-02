package executor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

// logLiveBoundaries reports what a graceful stop leaves for its successor.
// It never signals processes and does not acquire a session command slot.
func (e *Executor) logLiveBoundaries() {
	running, retained := 0, 0
	err := visitSessionFiles(e.cfg.Dir, func(sid uuid.UUID, name string) error {
		call, ok := strings.CutSuffix(name, ".json")
		if !ok || validCall(call) != nil {
			return nil
		}
		rec, err := toolwrap.ReadRecord(recordPath(e.cfg.Dir, sid, call))
		if err != nil || rec == nil {
			return err
		}
		supervisor := toolwrap.Alive(rec.Supervisor, rec.SupervisorStart)
		switch {
		case rec.State == toolwrap.StateExited && rec.Namespace && supervisor:
			retained++
		case rec.State != toolwrap.StateExited && (supervisor || toolwrap.Alive(rec.PID, rec.Start)):
			running++
		}
		return nil
	})
	if err != nil {
		e.cfg.Logf("executor: cannot count live tool boundaries at shutdown: %v", err)
		return
	}
	e.cfg.Logf("executor: leaving %d running calls and %d retained namespaces at shutdown", running, retained)
}

// stopScopes is called with the session command slot held. A normally exited
// call can still own an active namespace, so it must not be ignored here.
func (e *Executor) stopScopes(s *session) error {
	for _, cancel := range s.mcp {
		cancel()
	}
	var result error
	entries, err := readSessionRecords(e.cfg.Dir, s.sid)
	if err != nil {
		return err
	}
	for _, path := range entries {
		rec, err := toolwrap.ReadRecord(path)
		if err == nil && rec != nil {
			if s.mcp[rec.Call] != nil {
				continue
			}
			if rec.Namespace {
				err = e.stopNamespaceRecord(path, rec)
			} else if rec.State != toolwrap.StateExited || len(rec.GroupRemaining) != 0 {
				err = e.stopRecordedGroup(rec)
			}
		}
		result = errors.Join(result, err)
	}
	return result
}

func readSessionRecords(dir string, sid uuid.UUID) ([]string, error) {
	dir = sessionDir(dir, sid)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if name, ok := strings.CutSuffix(entry.Name(), ".json"); ok && validCall(name) == nil {
			paths = append(paths, filepath.Join(dir, entry.Name()))
		}
	}
	return paths, nil
}

func (e *Executor) stopNamespaceRecord(path string, rec *toolwrap.Record) error {
	if err := e.stopNamespaceProcess(rec); err != nil {
		return err
	}
	now, err := toolwrap.ReadRecord(path)
	if err == nil && now != nil && now.Published {
		e.removeCall(now.Session, now.Call, now.Output)
		return nil
	}
	if err != nil || now == nil || now.State == toolwrap.StateExited {
		return err
	}
	now.Ended = toolwrap.EndedCancelled
	if now.State == toolwrap.StateStarting {
		now.Ended = toolwrap.EndedNotStarted
	}
	now.State = toolwrap.StateExited
	if err := toolwrap.WriteRecord(path, now); err != nil {
		return err
	}
	e.follow(now.Session, now.Call, nil)
	return nil
}

func (e *Executor) stopNamespaceProcess(rec *toolwrap.Record) error {
	if err := toolwrap.SignalKnown(rec.Supervisor, rec.SupervisorStart, syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop tool namespace for %s: %w", rec.Call, err)
	}
	gone := func() bool { return !toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) }
	if !toolwrap.WaitFor(e.cfg.Grace+toolwrap.KillBound+time.Second, gone) {
		if err := toolwrap.SignalKnown(rec.Supervisor, rec.SupervisorStart, syscall.SIGKILL); err != nil {
			return fmt.Errorf("force-stop tool namespace for %s: %w", rec.Call, err)
		}
		if !toolwrap.WaitFor(toolwrap.KillBound, gone) {
			return fmt.Errorf("could not confirm that the tool namespace for %s stopped", rec.Call)
		}
	}
	return nil
}

func (e *Executor) stopRecordedGroup(rec *toolwrap.Record) error {
	if toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) {
		if err := toolwrap.SignalKnown(rec.Supervisor, rec.SupervisorStart, syscall.SIGTERM); err != nil {
			return err
		}
		if toolwrap.WaitFor(e.cfg.Grace+toolwrap.KillBound+time.Second, func() bool {
			return !toolwrap.Alive(rec.Supervisor, rec.SupervisorStart)
		}) {
			return nil
		}
	}
	return toolwrap.StopExitedGroup(rec, e.cfg.Grace)
}
