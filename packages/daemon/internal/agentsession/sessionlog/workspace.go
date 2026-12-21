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

func claimDirectory(ctx context.Context, tx pg.Tx, ws event.WorkspaceRef, owner event.Actor, root uuid.UUID, operator bool, except uuid.UUID) error {
	// Take the lock in a separate statement so ReadCommitted sees commits made while waiting.
	// The scan takes no row locks; FK key-share locks are compatible with the append's no-key-update lock.
	if _, err := tx.Exec(ctx, pg.Lock(pg.KeyAgentSessionWorkspace, ws.ExecutorID)); err != nil {
		return err
	}
	if operator {
		return nil
	}
	authority, err := directoryOwner(ctx, tx, owner.String(), root)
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
		  and (owner <> $3 or (owner = 'service:unrecorded' and root_id <> $4))`, ws.ExecutorID, except, authority.actor, authority.legacyRoot))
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
		otherOwner, err := directoryOwner(ctx, tx, c.owner, uuid.Nil)
		if err != nil {
			return err
		}
		if otherOwner != authority {
			return conflict(c.sid)
		}
	}
	return nil
}

func containsDirectory(parent, dir string) bool {
	rest, ok := strings.CutPrefix(dir, parent)
	return ok && (parent == "/" || rest == "" || rest[0] == '/')
}

type directoryAuthority struct {
	actor      string
	legacyRoot uuid.UUID
}

func directoryOwner(ctx context.Context, tx pg.Tx, owner string, root uuid.UUID) (directoryAuthority, error) {
	result := directoryAuthority{actor: owner, legacyRoot: root}
	if strings.HasPrefix(owner, "session:") {
		// A session-owned root keeps its creator for authorization, but nested forks share the originating owner's directory.
		err := tx.QueryRow(ctx, pg.Read(`with recursive owners (actor, root_id) as (
			values ($1::text, null::uuid)
			union
			select s.owner, s.root_id from owners o join sessions s
				on s.id = case when starts_with(o.actor, 'session:') then substring(o.actor from 9)::uuid end
		)
		select actor, root_id from owners where not starts_with(actor, 'session:')`, owner)).Scan(&result.actor, &result.legacyRoot)
		if errors.Is(err, pgx.ErrNoRows) {
			return directoryAuthority{}, fmt.Errorf("workspace: cannot resolve the owner of %s: %w", owner, ErrNoSession)
		}
		if err != nil {
			return directoryAuthority{}, err
		}
	}
	// Legacy sessions have no known common owner outside their own root tree.
	if result.actor != "service:unrecorded" {
		result.legacyRoot = uuid.Nil
	}
	return result, nil
}
