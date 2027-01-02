package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

var _ acp.AgentUnstableForkSession = (*conn)(nil)

func (c *conn) UnstableForkSession(ctx context.Context, p acp.UnstableForkSessionRequest) (_ acp.UnstableForkSessionResponse, err error) {
	defer c.asRefusal(&err)
	actor, err := c.actorOf(p.Meta)
	if err != nil {
		return acp.UnstableForkSessionResponse{}, actorError(string(p.SessionId), actor, err)
	}
	sid, err := sessionID(p.SessionId)
	if err != nil {
		return acp.UnstableForkSessionResponse{}, err
	}
	if len(p.McpServers) != 0 {
		return acp.UnstableForkSessionResponse{}, invalidParams("this harness takes no MCP servers from the client yet")
	}
	source, err := c.forkSource(ctx, sid, actor)
	if err != nil {
		return acp.UnstableForkSessionResponse{}, err
	}
	if source.Spec.Parent != nil {
		return acp.UnstableForkSessionResponse{}, invalidParams("a child session cannot be forked")
	}
	var cursor, delivery string
	var tools []string
	for key, target := range map[string]any{legionacp.KeyCursor: &cursor, legionacp.KeyTools: &tools, legionacp.KeyDeliveryID: &delivery} {
		if err := metaValue(p.Meta, key, target); err != nil {
			return acp.UnstableForkSessionResponse{}, err
		}
	}
	workspace, pending, err := forkWorkspace(p.Meta, source.Spec.Workspace)
	if err != nil {
		return acp.UnstableForkSessionResponse{}, err
	}
	id, point, err := c.createFork(ctx, actor, source, cursor, tools, workspace, pending, false, forkKey("fork", sid, delivery))
	if err != nil {
		return acp.UnstableForkSessionResponse{}, err
	}
	resp := acp.UnstableForkSessionResponse{SessionId: acp.SessionId(id.String())}
	if err := resp.Meta.Set(legionacp.KeySeq, point); err != nil {
		return acp.UnstableForkSessionResponse{}, err
	}
	return resp, nil
}

// forkWorkspace distinguishes an omitted workspace from an explicit null.
func forkWorkspace(meta acp.Meta, source *event.WorkspaceRef) (*event.WorkspaceRef, bool, error) {
	raw, ok := meta[legionacp.KeyWorkspace]
	if !ok {
		return nil, source != nil, nil
	}
	var shared string
	if json.Unmarshal(raw, &shared) == nil && shared == "shared" {
		return source, false, nil
	}
	var ws *legionacp.WorkspaceRef
	if err := metaValue(meta, legionacp.KeyWorkspace, &ws); err != nil {
		return nil, false, err
	}
	if ws == nil {
		return nil, false, nil
	}
	return &event.WorkspaceRef{ExecutorID: ws.ExecutorID, Dir: ws.Dir}, false, nil
}

func (c *conn) forkSource(ctx context.Context, sid uuid.UUID, actor event.Actor) (sessionlog.Head, error) {
	if err := c.g.log.Permit(ctx, sid, actor, access.Fork); err != nil {
		return sessionlog.Head{}, logError(sid, err)
	}
	h, err := c.g.log.Head(ctx, sid)
	if err != nil {
		return sessionlog.Head{}, logError(sid, err)
	}
	return h, nil
}

func forkKey(method string, sid uuid.UUID, delivery string) string {
	if delivery == "" {
		return ""
	}
	return method + ":" + sid.String() + ":" + delivery
}

func (c *conn) createFork(ctx context.Context, actor event.Actor, source sessionlog.Head, cursor string, keep []string, workspace *event.WorkspaceRef, pending, oneTurn bool, key string) (uuid.UUID, int64, error) {
	sid := source.ID
	if source.CheckpointSeq == 0 {
		return uuid.Nil, 0, parameterError(sid, legionacp.ErrNoWindow, reqctx.ErrNoWindow.Error())
	}
	point := source.HeadSeq
	if cursor != "" {
		var err error
		point, err = c.cursorPoint(ctx, sid, cursor, source.HeadSeq, sessionlog.ErrForkPoint)
		if err != nil {
			return uuid.Nil, 0, err
		}
	}
	at, err := reqctx.WindowAt(ctx, c.g.log, sid, point, reqctx.AtOptions{})
	if errors.Is(err, reqctx.ErrNoWindow) {
		return uuid.Nil, 0, parameterError(sid, legionacp.ErrNoWindow, err.Error())
	}
	if err != nil {
		return uuid.Nil, 0, logError(sid, err)
	}
	keep, err = c.forkToolBound(ctx, source, at, point, keep)
	if err != nil {
		return uuid.Nil, 0, err
	}
	open, err := reqctx.ForkCheckpoint(at, event.ForkRef{Session: sid, Seq: point}, "", oneTurn, keep, nil)
	if err != nil {
		return uuid.Nil, 0, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, 0, err
	}
	if oneTurn {
		if err := ctx.Err(); err != nil {
			return uuid.Nil, 0, err
		}
		// A disconnect must not obscure the identity of a by-the-way fork that commits.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
	}
	forkID, err := c.g.log.CreateFork(ctx, id, actor, sessionlog.SessionSpec{
		Fork: &sessionlog.ForkPoint{Session: sid, Seq: point, Keep: keep}, OneTurn: oneTurn, Key: key,
		Env: source.Spec.Env, Workspace: workspace,
		Tools: source.Spec.Tools, Depth: source.Spec.Depth,
		BudgetKey:       source.Spec.BudgetKey,
		WorktreePending: pending,
	}, open)
	if errors.Is(err, sessionlog.ErrNoDefinition) {
		return uuid.Nil, 0, parameterError(sid, legionacp.ErrNoAgentDefinition, err.Error())
	}
	if err != nil {
		return uuid.Nil, 0, logError(sid, err)
	}
	if forkID == id {
		if pending {
			if err := c.awaitForkWorkspace(ctx, id, actor, point, true); err != nil {
				return uuid.Nil, 0, err
			}
		}
		return id, point, nil
	}
	fork, err := c.g.log.Head(ctx, forkID)
	if err != nil {
		return uuid.Nil, 0, logError(forkID, err)
	}
	// session/new keys share the same unique index. Never use a matching key as a fork unless
	// the returned session actually was created for this operation and source.
	if fork.Spec.Fork == nil || fork.Spec.Fork.Session != sid || fork.Spec.OneTurn != oneTurn {
		return uuid.Nil, 0, invalidParams("delivery id already names a different session")
	}
	// A retry observes the original decision, even if the source's workspace has changed.
	if !oneTurn {
		if err := c.awaitForkWorkspace(ctx, forkID, actor, fork.Spec.Fork.Seq, fork.WorktreePending); err != nil {
			return uuid.Nil, 0, err
		}
	}
	return forkID, fork.Spec.Fork.Seq, nil
}

const (
	forkWorktreeWait          = 60 * time.Second
	forkWorktreeTimeoutReason = "fork_worktree_timeout"
	forkWorktreeClosedDetail  = "the fork was closed before its worktree was ready"
)

var errForkWorktreeTimeout = errors.New("no driver made the fork's worktree within 60 s")

func (c *conn) awaitForkWorkspace(ctx context.Context, id uuid.UUID, actor event.Actor, point int64, pending bool) error {
	wait, cancel := context.WithTimeoutCause(ctx, forkWorktreeWait, errForkWorktreeTimeout)
	defer cancel()
	next := point + 2 // Skip the fork's opening checkpoint.
	var result event.Event
	read := func(ctx context.Context) (bool, error) {
		for {
			rows, err := c.g.log.Range(ctx, id, next, next+pageSize-1)
			if err != nil {
				return false, err
			}
			for _, ev := range rows {
				next = ev.Seq + 1
				if ev.Kind == event.KindWorkspaceSet && ev.Author == event.AuthorDriver ||
					pending && (ev.Kind == event.KindCloseRequested || ev.Kind == event.KindSessionEnded) {
					result = ev
					return true, nil
				}
			}
			if len(rows) < pageSize {
				return !pending, nil
			}
		}
	}
	var err error
	if pending {
		err = c.g.waitOnSession(wait, id, func() (bool, error) { return read(wait) })
	} else {
		_, err = read(wait)
	}
	if err != nil {
		if !pending || !errors.Is(context.Cause(wait), errForkWorktreeTimeout) {
			return logError(id, err)
		}
		err = c.closeForkWorkspace(ctx, id, actor, forkWorktreeTimeoutReason, true)
		if err == nil {
			return parameterError(id, legionacp.ErrWorktreeFailed, errForkWorktreeTimeout.Error())
		}
		if !errors.Is(err, sessionlog.ErrHeadMoved) && !errors.Is(err, sessionlog.ErrEnded) {
			return logError(id, err)
		}
		// The row lock gave the decision to the driver or another close. Read the winner.
		settled, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := read(settled); err != nil {
			return logError(id, err)
		}
		if result.Kind == "" {
			return parameterError(id, legionacp.ErrWorktreeFailed, forkWorktreeClosedDetail)
		}
	}
	switch result.Kind {
	case event.KindWorkspaceSet:
		set, err := event.Decode[event.WorkspaceSet](result.Body)
		if err != nil {
			return err
		}
		if set.Reason == event.WorkspaceForkWorktreeFailed {
			err := c.closeForkWorkspace(ctx, id, actor, legionacp.ErrWorktreeFailed, false)
			if err != nil && !errors.Is(err, sessionlog.ErrEnded) {
				return logError(id, err)
			}
			return parameterError(id, legionacp.ErrWorktreeFailed, set.Detail)
		}
	case event.KindCloseRequested:
		close, err := event.Decode[event.CloseRequested](result.Body)
		if err != nil {
			return err
		}
		if close.Reason == forkWorktreeTimeoutReason {
			return parameterError(id, legionacp.ErrWorktreeFailed, errForkWorktreeTimeout.Error())
		}
		return parameterError(id, legionacp.ErrWorktreeFailed, forkWorktreeClosedDetail)
	case event.KindSessionEnded:
		return parameterError(id, legionacp.ErrWorktreeFailed, forkWorktreeClosedDetail)
	}
	return nil
}

func (c *conn) closeForkWorkspace(ctx context.Context, id uuid.UUID, actor event.Actor, reason string, pending bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	close := event.CloseRequested{DeliveryID: "fork-close:" + uuid.NewString(), Reason: reason}
	_, _, err := c.appendRequestWithWait(ctx, ctx, id, actor, event.KindCloseRequested, close,
		sessionlog.AppendOpts{IfNotClosing: true, IfWorktreePending: pending})
	return err
}

// A fork keeps a durable subset even when its first window has a withdrawal marker. A soft
// compaction can drop that marker, and a historical cursor can point before it existed.
func (c *conn) forkToolBound(ctx context.Context, source sessionlog.Head, at reqctx.At, point int64, keep []string) ([]string, error) {
	names := reqctx.WindowToolNames(at.Head, at.AfterItems, at.WindowItems)
	if source.Spec.Fork != nil && source.Spec.Fork.Keep != nil {
		names = intersectForkTools(names, source.Spec.Fork.Keep)
	}
	if point < source.CheckpointSeq {
		ev, err := c.g.log.Checkpoint(ctx, source.ID, source.CheckpointSeq)
		if err != nil {
			return nil, logError(source.ID, err)
		}
		if ev == nil {
			return nil, parameterError(source.ID, legionacp.ErrNoWindow, reqctx.ErrNoWindow.Error())
		}
		cp, err := event.Decode[event.Checkpoint](ev.Body)
		if err != nil {
			return nil, err
		}
		if cp.WindowHead == nil {
			return nil, parameterError(source.ID, legionacp.ErrNoWindow, "the source's checkpoint has no window head")
		}
		names = intersectForkTools(names, reqctx.WindowToolNames(*cp.WindowHead, cp.AfterItems, cp.WindowItems))
	}
	if keep != nil {
		names = intersectForkTools(names, keep)
	}
	return names, nil
}

func intersectForkTools(names, bound []string) []string {
	return slices.DeleteFunc(names, func(name string) bool { return !slices.Contains(bound, name) })
}

func (c *conn) cursorPoint(ctx context.Context, sid uuid.UUID, cursor string, head int64, invalidPoint error) (int64, error) {
	seq, before, err := legionacp.ParseCursor(cursor)
	if err != nil {
		return 0, invalidParams("%v", err)
	}
	if seq > head {
		return 0, logError(sid, invalidPoint)
	}
	if before {
		line, err := c.g.log.Line(ctx, sid, head)
		if err != nil {
			return 0, logError(sid, err)
		}
		var found bool
		seq, found = sessionlog.PrevOnLine(line, seq)
		if !found {
			return 0, logError(sid, invalidPoint)
		}
	}
	return seq, nil
}
