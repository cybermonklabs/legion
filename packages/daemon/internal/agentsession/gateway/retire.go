package gateway

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// Retirements is the log's side of a directory retirement: while one stands, the log refuses any
// workspace that overlaps the directory, so the taker can read it, decide and remove it without
// a session taking it up again. Only the taker may end its own.
//
// ImplA3 is adding these to *sessionlog.PG with exactly these signatures.
type Retirements interface {
	RetireDirectory(ctx context.Context, taker event.Actor, host, dir string) (int64, error)
	FinishRetire(ctx context.Context, taker event.Actor, id int64, removed bool) error
	OpenRetirements(ctx context.Context, host string) ([]DirectoryRetirement, error)
}

// DirectoryRetirement is one retirement that stands. ImplA3 is adding the same record to
// sessionlog as `DirectoryRetirement`; when that pin lands this type goes and the interface takes
// theirs, so *sessionlog.PG satisfies it directly.
type DirectoryRetirement struct {
	ID        int64
	Host      string
	Directory string
	Taker     event.Actor
	StartedAt time.Time
}

// retireDirectory takes an exclusive retirement of one directory on this harness's executor. A
// tool may never retire a directory: the work it would clear is its own session's (D31).
func (c *conn) retireDirectory(ctx context.Context, actor event.Actor, p legionacp.RetireDirectoryParams) (legionacp.RetireDirectoryResult, error) {
	host, err := c.retirementHost(actor)
	if err != nil {
		return legionacp.RetireDirectoryResult{}, err
	}
	dir, err := retirementDir(p.Directory)
	if err != nil {
		return legionacp.RetireDirectoryResult{}, err
	}
	id, err := c.g.opts.Retirements.RetireDirectory(ctx, actor, host, dir)
	if err != nil {
		return legionacp.RetireDirectoryResult{}, retirementError(err)
	}
	return legionacp.RetireDirectoryResult{RetirementID: id}, nil
}

// finishRetire ends a retirement this caller took, saying whether the directory went. A failed
// removal, unpushed work or an unreadable check ends it with removed false and keeps the
// directory; the log refuses anyone but the taker.
func (c *conn) finishRetire(ctx context.Context, actor event.Actor, p legionacp.FinishRetireParams) (struct{}, error) {
	if _, err := c.retirementHost(actor); err != nil {
		return struct{}{}, err
	}
	if p.RetirementID <= 0 {
		return struct{}{}, invalidParams("name the retirement to finish")
	}
	if err := c.g.opts.Retirements.FinishRetire(ctx, actor, p.RetirementID, p.Removed); err != nil {
		return struct{}{}, retirementError(err)
	}
	return struct{}{}, nil
}

// retirements lists the retirements that stand on this harness's executor, each with its taker,
// so the one that took it can finish its own after a restart.
func (c *conn) retirements(ctx context.Context, actor event.Actor) (legionacp.RetirementsResult, error) {
	host, err := c.retirementHost(actor)
	if err != nil {
		return legionacp.RetirementsResult{}, err
	}
	open, err := c.g.opts.Retirements.OpenRetirements(ctx, host)
	if err != nil {
		return legionacp.RetirementsResult{}, retirementError(err)
	}
	result := legionacp.RetirementsResult{Retirements: make([]legionacp.Retirement, 0, len(open))}
	for _, r := range open {
		result.Retirements = append(result.Retirements, legionacp.Retirement{
			RetirementID: r.ID, Directory: r.Directory, Taker: r.Taker.String(),
			StartedAt: r.StartedAt.UTC().Format(time.RFC3339Nano),
		})
	}
	return result, nil
}

// retirementHost names the executor whose directories this harness speaks for, and refuses a
// caller that may not retire at all.
func (c *conn) retirementHost(actor event.Actor) (string, error) {
	if actor.Kind == event.ActorSession {
		return "", actorRefusal("", legionacp.ErrForbidden, "a tool may not retire a directory")
	}
	if c.g.opts.Retirements == nil || c.g.opts.Executor == "" {
		return "", methodNotFound(legionacp.MethodRetireDirectory)
	}
	return c.g.opts.Executor, nil
}

// retirementDir is the directory a retirement names: one absolute, clean path.
func retirementDir(dir string) (string, error) {
	if dir == "" || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return "", invalidParams("name the directory to retire as one absolute path")
	}
	return dir, nil
}

func retirementError(err error) error {
	switch {
	case errors.Is(err, sessionlog.ErrBusy):
		return actorRefusal("", legionacp.ErrForbidden, err.Error())
	case errors.Is(err, sessionlog.ErrDirectoryRetiring):
		return actorRefusal("", "directory_retiring", err.Error())
	case errors.Is(err, sessionlog.ErrForbidden):
		return actorRefusal("", legionacp.ErrForbidden, err.Error())
	}
	return internal(err)
}
