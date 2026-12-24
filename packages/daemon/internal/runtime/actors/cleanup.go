package actors

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var ErrActorHoldsWork = errors.New("actor has unpushed work or its launcher could not prove the volume is clean")

func (r *Runtime) CleanupTree(ctx context.Context, tree string) error {
	rows, err := r.store.ActorOwners(ctx, r.project)
	if err != nil {
		return err
	}
	var blocked error
	for _, row := range rows {
		if row.Key.Kind != "issue" || row.Tree != tree {
			continue
		}
		if err := r.deleteIssue(ctx, row.Key, nil); err != nil {
			blocked = errors.Join(blocked, err)
		}
	}
	return blocked
}

// DeleteRescuedIssue asks the rescue command to copy the exact held actor's
// data before it records any delete intent. Passing a failed rescue never
// grants permission to remove the volume.
func (r *Runtime) DeleteRescuedIssue(ctx context.Context, issue string, rescue func(context.Context, string, string) error) error {
	if rescue == nil {
		return errors.New("deleting an actor with rescued work requires a successful rescue")
	}
	return r.deleteIssue(ctx, r.issueKey(issue), rescue)
}

func (r *Runtime) deleteIssue(ctx context.Context, key store.ActorOwnerKey, rescue func(context.Context, string, string) error) error {
	return r.WithActor(ctx, key, func(ctx context.Context) error {
		row, err := r.ActorOwner(ctx, key)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if row.Phase == phaseDelete {
			return r.finishDelete(ctx, row)
		}
		if row.ActorUID == "" || row.Phase != "" || row.MaintenanceOperation != nil {
			return errors.New("cannot remove an actor while a different transition owns it")
		}
		if rescue != nil {
			if err := rescue(ctx, row.Atespace, row.ActorUID); err != nil {
				return err
			}
		} else if err := r.requireCleanWorkspace(ctx, row); err != nil {
			r.log.Error("actor volume kept", "legion.project", r.project, "legion.issue", key.Key, "actorUid", row.ActorUID, "error", err)
			return fmt.Errorf("keep the actor of %s: %w", key.Key, err)
		}
		next := row
		next.IntendedState, next.Phase, next.TransitionID = "deleted", phaseDelete, "delete-"+row.ActorUID
		if err := r.store.ChangeActorOwner(ctx, row, next); err != nil {
			return err
		}
		next.Revision++
		return r.finishDelete(ctx, next)
	})
}

func (r *Runtime) requireCleanWorkspace(ctx context.Context, row store.ActorOwnerRecord) error {
	read, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	launcher, err := r.Launcher(read, row)
	if err != nil {
		return errors.Join(ErrActorHoldsWork, err)
	}
	answer, err := launcher.ReadUnpushed(read, shimwire.ReadUnpushed{
		ID: "cleanup-" + row.ActorUID, Issue: row.Key.Key, TimeoutMs: 25000,
	})
	if err != nil {
		return errors.Join(ErrActorHoldsWork, err)
	}
	if err := answer.Validate(); err != nil {
		return errors.Join(ErrActorHoldsWork, err)
	}
	if !answer.OK || answer.Commits != 0 || answer.WorkingCopyChanged {
		return ErrActorHoldsWork
	}
	return nil
}

func (r *Runtime) finishDelete(ctx context.Context, row store.ActorOwnerRecord) error {
	if err := r.deleteActor(ctx, row); err != nil {
		return err
	}
	return r.store.ForgetDeletedActorOwner(context.WithoutCancel(ctx), row)
}
