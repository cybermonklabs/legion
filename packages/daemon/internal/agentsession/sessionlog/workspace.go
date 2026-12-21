package sessionlog

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func claimDirectory(ctx context.Context, tx pg.Tx, ws event.WorkspaceRef, owner event.Actor, operator bool, except uuid.UUID) error {
	// Take the lock in a separate statement so ReadCommitted sees commits made while waiting.
	// The scan takes no row locks; FK key-share locks are compatible with the append's no-key-update lock.
	if _, err := tx.Exec(ctx, pg.Write(`select pg_advisory_xact_lock(hashtextextended('agentsession-workspace:' || $1::text, 0))`, ws.ExecutorID)); err != nil {
		return err
	}
	if operator {
		return nil
	}
	ownerText, err := directoryOwner(ctx, tx, owner.String())
	if err != nil {
		return err
	}
	dir := path.Clean(ws.Dir)
	conflict := func(sid uuid.UUID) error {
		return fmt.Errorf("directory %s on executor %s is in use by session %s of another owner: %w", ws.Dir, ws.ExecutorID, sid, ErrForbidden)
	}
	type claim struct {
		sid   uuid.UUID
		owner string
	}
	var indirect []claim
	rows, err := tx.Query(ctx, pg.Read(`select id, owner, workspace ->> 'dir' from sessions
		where state = 'open' and workspace is not null and workspace ->> 'executor_id' = $1 and id <> $2
		  and (owner <> $3 or $3 = 'service:unrecorded')`, ws.ExecutorID, except, ownerText))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var c claim
		var otherDir string
		if err := rows.Scan(&c.sid, &c.owner, &otherDir); err != nil {
			return err
		}
		otherDir = path.Clean(otherDir)
		if !containsDirectory(dir, otherDir) && !containsDirectory(otherDir, dir) {
			continue
		}
		if strings.HasPrefix(c.owner, "session:") {
			indirect = append(indirect, c)
		} else {
			return conflict(c.sid)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range indirect {
		otherOwner, err := directoryOwner(ctx, tx, c.owner)
		if err != nil {
			return err
		}
		if otherOwner != ownerText || ownerText == "service:unrecorded" {
			return conflict(c.sid)
		}
	}
	return nil
}

func containsDirectory(parent, dir string) bool {
	rest, ok := strings.CutPrefix(dir, parent)
	return ok && (parent == "/" || rest == "" || rest[0] == '/')
}

func directoryOwner(ctx context.Context, tx pg.Tx, owner string) (string, error) {
	if !strings.HasPrefix(owner, "session:") {
		return owner, nil
	}
	// A session-owned root keeps its creator for authorization, but nested forks share the originating owner's directory.
	var effective string
	err := tx.QueryRow(ctx, pg.Read(`with recursive owners (actor) as (
		values ($1::text)
		union
		select s.owner from owners o join sessions s
			on s.id = case when starts_with(o.actor, 'session:') then substring(o.actor from 9)::uuid end
	)
	select actor from owners where not starts_with(actor, 'session:')`, owner)).Scan(&effective)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("workspace: cannot resolve the owner of %s: %w", owner, ErrNoSession)
	}
	return effective, err
}
