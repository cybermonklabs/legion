package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// ErrForkWorkspaceChanged means the source was moved, detached or reattached after admission.
var ErrForkWorkspaceChanged = errors.New("the source workspace changed before the fork's worktree was ready")

func ForkWorktreeDir(base string, fork uuid.UUID) string {
	return filepath.Join(base+".forks", fork.String())
}

func lockWorkspaceBinding(ctx context.Context, tx pg.Tx, sid uuid.UUID) (event.WorkspaceBinding, event.Actor, uuid.UUID, error) {
	var workspace []byte
	var owner string
	var root uuid.UUID
	if err := tx.QueryRow(ctx, pg.Write(`select workspace, owner, root_id from sessions where id = $1 for share`, sid)).Scan(&workspace, &owner, &root); err != nil {
		return event.WorkspaceBinding{}, event.Actor{}, uuid.Nil, err
	}
	if len(workspace) == 0 {
		return event.WorkspaceBinding{}, event.Actor{}, uuid.Nil, ErrForkWorkspaceChanged
	}
	var bound event.WorkspaceBinding
	if err := json.Unmarshal(workspace, &bound.Workspace); err != nil {
		return event.WorkspaceBinding{}, event.Actor{}, uuid.Nil, err
	}
	if bound.Workspace.ExecutorID == "" || !filepath.IsAbs(bound.Workspace.Dir) {
		return event.WorkspaceBinding{}, event.Actor{}, uuid.Nil, ErrForkWorkspaceChanged
	}
	if err := tx.QueryRow(ctx, pg.Read(`select coalesce((select seq from events where session_id = $1
		and kind = 'workspace_set' order by seq desc limit 1), 0)`, sid)).Scan(&bound.Revision); err != nil {
		return event.WorkspaceBinding{}, event.Actor{}, uuid.Nil, err
	}
	actor, err := event.ParseActor(owner)
	return bound, actor, root, err
}

func bindForkWorkspace(ctx context.Context, tx pg.Tx, id uuid.UUID, owner event.Actor, root uuid.UUID, open event.Event) (event.Event, error) {
	cp, err := event.Decode[event.Checkpoint](open.Body)
	if err != nil {
		return event.Event{}, err
	}
	if cp.Fork == nil {
		return event.Event{}, ErrWriter
	}
	base, sourceOwner, sourceRoot, err := lockWorkspaceBinding(ctx, tx, cp.Fork.Session)
	if err != nil {
		return event.Event{}, err
	}
	// Check the source and destination before publishing a reservation or making an executor call.
	if err := claimDirectory(ctx, tx, base.Workspace, sourceOwner, sourceRoot, false, cp.Fork.Session); err != nil {
		return event.Event{}, err
	}
	dest := event.WorkspaceRef{ExecutorID: base.Workspace.ExecutorID, Dir: ForkWorktreeDir(base.Workspace.Dir, id)}
	if err := claimDirectory(ctx, tx, dest, owner, root, false, id); err != nil {
		return event.Event{}, err
	}
	cp.Fork.WorktreeBase = &base
	open.Body, err = json.Marshal(cp)
	return open, err
}

func (h *lockedHead) authorizeForkWorkspace(ctx context.Context, tx pg.Tx) error {
	var opening []byte
	err := tx.QueryRow(ctx, pg.Read(`select e.body from sessions s join events e on e.session_id = s.id
		and e.seq = s.fork_seq + 1 where s.id = $1 and e.kind = 'checkpoint'`, h.sid)).Scan(&opening)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWriter
	}
	if err != nil {
		return err
	}
	cp, err := event.Decode[event.Checkpoint](opening)
	if err != nil {
		return err
	}
	if cp.Fork == nil || cp.Fork.WorktreeBase == nil {
		return ErrForkWorkspaceChanged
	}
	want := *cp.Fork.WorktreeBase
	base, sourceOwner, sourceRoot, err := lockWorkspaceBinding(ctx, tx, cp.Fork.Session)
	if err != nil {
		return err
	}
	if base != want {
		return ErrForkWorkspaceChanged
	}
	if h.forkWorkspace.ExecutorID != base.Workspace.ExecutorID || h.forkWorkspace.Dir != ForkWorktreeDir(base.Workspace.Dir, h.sid) {
		return fmt.Errorf("%w: workspace does not belong to the admitted source attachment", ErrWriter)
	}
	if err := claimDirectory(ctx, tx, base.Workspace, sourceOwner, sourceRoot, false, cp.Fork.Session); err != nil {
		return err
	}
	return claimDirectory(ctx, tx, *h.forkWorkspace, h.owner, h.root, false, h.sid)
}
