package driver

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// resolveForkWorkspace runs before replay. The only durable decision is the fenced
// workspace_set; if the driver dies before committing it, Worktree repeats the same call.
func (s *session) resolveForkWorkspace(head sessionlog.Head, opening *event.Event) error {
	fork := head.Spec.Fork
	if fork == nil {
		return fmt.Errorf("session %s is waiting for a fork worktree without a source", s.id)
	}
	if opening == nil {
		return fmt.Errorf("session %s is waiting for a fork worktree without an opening checkpoint", s.id)
	}
	cp, err := event.Decode[event.Checkpoint](opening.Body)
	if err != nil {
		return fmt.Errorf("decode pending fork opening checkpoint: %w", err)
	}
	if cp.Fork == nil || cp.Fork.WorktreeBase == nil || cp.Fork.Session != fork.Session {
		return s.refuseMovedForkWorkspace()
	}
	binding := *cp.Fork.WorktreeBase
	source, err := s.log().Head(s.ctx(), fork.Session)
	if err != nil {
		return fmt.Errorf("read fork source workspace: %w", err)
	}
	ws := binding.Workspace
	if source.Spec.Workspace == nil || *source.Spec.Workspace != ws {
		return s.refuseMovedForkWorkspace()
	}
	revision, _, err := s.log().Newest(s.ctx(), source.ID, event.KindWorkspaceSet, source.HeadSeq)
	if err != nil {
		return fmt.Errorf("read the source workspace revision: %w", err)
	}
	if revision.Seq != binding.Revision {
		return s.refuseMovedForkWorkspace()
	}
	ctx, cancel := s.d.cfg.Clock.WithTimeout(s.ctx(), 60*time.Second)
	defer cancel()
	ex, err := s.d.cfg.CurrentExecutor(ctx, ws.ExecutorID)
	if errors.Is(err, sessionlog.ErrNoExecutor) {
		return s.commitForkWorkspace(event.WorkspaceSet{
			Reason: event.WorkspaceForkWorktreeFailed,
			Detail: fmt.Sprintf("the source workspace's executor %q is not registered", ws.ExecutorID),
		})
	}
	if err != nil {
		return fmt.Errorf("find the source workspace executor: %w", err)
	}
	// The caller can close the fork while the driver resolves the executor. The log also
	// checks close under the row lock when the driver tries to commit the decision.
	current, err := s.log().Head(ctx, s.id)
	if err != nil {
		return fmt.Errorf("check whether the fork still needs a worktree: %w", err)
	}
	if !current.WorktreePending || current.ClosePending || current.State == sessionlog.StateEnded {
		return nil
	}
	dir, err := ex.Worktree(ctx, executor.Worktree{Session: source.ID, CallID: "fork:" + s.id.String(), Base: ws.Dir, Fork: true})
	if err := s.ctx().Err(); err != nil {
		return err
	}
	switch {
	case errors.Is(err, executor.ErrUnreachable), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		// The other end may already have created the directory. A later holder can repeat
		// the call; the gateway's timeout still closes the fork if neither holder commits.
		return fmt.Errorf("make the fork worktree: %w", err)
	case err != nil:
		return s.commitForkWorkspace(event.WorkspaceSet{Reason: event.WorkspaceForkWorktreeFailed, Detail: err.Error()})
	case dir != sessionlog.ForkWorktreeDir(ws.Dir, s.id):
		return s.commitForkWorkspace(event.WorkspaceSet{
			Reason: event.WorkspaceForkWorktreeFailed, Detail: fmt.Sprintf("the executor returned an unexpected worktree path %q", dir),
		})
	}
	return s.commitForkWorkspace(event.WorkspaceSet{
		Reason: event.WorkspaceForkWorktree, Workspace: &event.WorkspaceRef{ExecutorID: ws.ExecutorID, Dir: dir},
	})
}

func (s *session) refuseMovedForkWorkspace() error {
	return s.commitForkWorkspace(event.WorkspaceSet{Reason: event.WorkspaceForkWorktreeFailed, Detail: sessionlog.ErrForkWorkspaceChanged.Error()})
}

func (s *session) commitForkWorkspace(set event.WorkspaceSet) error {
	ev, err := event.New(event.KindWorkspaceSet, event.AuthorDriver, set)
	if err != nil {
		return err
	}
	_, err = s.commit(ev)
	if errors.Is(err, sessionlog.ErrForkWorkspaceChanged) && set.Workspace != nil {
		return s.refuseMovedForkWorkspace()
	}
	if errors.Is(err, sessionlog.ErrForbidden) && set.Workspace != nil {
		return s.commitForkWorkspace(event.WorkspaceSet{Reason: event.WorkspaceForkWorktreeFailed, Detail: err.Error()})
	}
	if errors.Is(err, sessionlog.ErrEnded) {
		return nil // A close won; leave any directory already made in place.
	}
	return err
}
