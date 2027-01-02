package sessionlog

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func canonicalDirectory(dir string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("workspace directory is empty: %w", ErrWriter)
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("workspace directory %q is not absolute: %w", dir, ErrWriter)
	}
	canonical, err := resolveDirectory(dir)
	if err == nil {
		return canonical, nil
	}
	return "", fmt.Errorf("resolve workspace directory %q: %w: %w", dir, ErrWriter, err)
}

func resolveDirectory(dir string) (string, error) {
	real, err := filepath.EvalSymlinks(dir)
	if !errors.Is(err, os.ErrNotExist) {
		return real, err
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		return "", &os.PathError{Op: "resolve", Path: dir, Err: os.ErrNotExist}
	}
	sep := strings.LastIndexByte(dir, os.PathSeparator)
	if sep <= len(filepath.VolumeName(dir)) {
		return filepath.Clean(dir), nil
	}
	parent, err := resolveDirectory(dir[:sep])
	if err != nil {
		return "", err
	}
	resolved := filepath.Join(parent, dir[sep+1:])
	if _, err := os.Lstat(resolved); err == nil {
		return filepath.EvalSymlinks(resolved)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return resolved, nil
}

const directoryClaimsSQL = `with claims as (
	select id, owner, root_id, workspace ->> 'dir' as dir from sessions
		where workspace ->> 'executor_id' = $1
	union
	select s.id, s.owner, s.root_id, started.dir from sessions s
		cross join lateral unnest(s.open_calls) as open(call_id)
		cross join lateral (
			select e.body ->> 'workspace_dir' as dir from events e
			where e.session_id = s.id and e.call_id = open.call_id and e.kind = 'tool_started'
				and e.body ->> 'executor_id' = $1 and e.body ? 'workspace_dir'
			limit 1
		) started
		where s.unfinished
	union
	select s.id, s.owner, s.root_id, started.dir from executor_stops stop
		join sessions s on s.id = stop.session_id
		cross join lateral (
			select e.body ->> 'workspace_dir' as dir from events e
			where e.session_id = stop.session_id and e.call_id = stop.call_id and e.kind = 'tool_started'
				and e.body ->> 'executor_id' = $1 and e.body ? 'workspace_dir'
			limit 1
		) started
		where stop.executor_id = $1
	), judged as (
		select id, owner, root_id, dir,
			dir is not null and (dir = '/' or (dir ~ '^(/[^/]+)+$' and dir !~ '/\.\.?(/|$)')) as clean,
			owner = $4::text and (owner <> 'service:unrecorded' or root_id = $5::uuid) as own
		from claims where id <> $2
	)
	select id, owner, root_id, dir from judged
		where not clean or (not own
			and ((starts_with(dir, $3::text) and ($3::text = '/' or dir = $3::text or substr(dir, length($3::text) + 1, 1) = '/'))
				or (starts_with($3::text, dir) and (dir = '/' or dir = $3::text or substr($3::text, length(dir) + 1, 1) = '/'))))
	union all
	(select id, owner, root_id, dir from judged where clean and own and dir = $3::text limit 1)`

func claimDirectory(ctx context.Context, tx pg.Tx, ws event.WorkspaceRef, owner event.Actor, root uuid.UUID, operator bool, except uuid.UUID) error {
	if _, err := tx.Exec(ctx, pg.Lock(pg.KeyAgentSessionWorkspace, ws.ExecutorID)); err != nil {
		return err
	}
	authority, err := directoryOwner(ctx, tx, owner.String(), root)
	if err != nil {
		return err
	}
	if err := checkLegacyHolds(ctx, tx, ws, authority); err != nil {
		return err
	}
	if operator {
		return nil
	}
	dir := ws.Dir
	conflict := func(sid uuid.UUID) error {
		return fmt.Errorf("directory %s on executor %s is in use by session %s of another owner: %w", ws.Dir, ws.ExecutorID, sid, ErrForbidden)
	}
	type claim struct {
		sid   uuid.UUID
		owner string
		dir   string
	}
	// held says the claimant's own authority already holds exactly this directory. An operator may
	// join a directory another owner holds, and that joined claim does not evict the holder from
	// its own directory; a different directory overlapping it is still a conflict.
	held := false
	var direct, indirect []claim
	// The database returns only the claims that can bear on dir. A claim of another authority does
	// when its directory, cleaned, holds dir or lies inside it; one of my own authority only makes
	// dir held, so a single claim on exactly dir stands for all of them. A directory already in
	// clean form is judged there; one in any other form, or none, comes back for this loop to
	// clean and judge. Every other claim on the executor stays in the database rather than
	// travelling to each create and workspace change there.
	rows, err := tx.Query(ctx, pg.Read(directoryClaimsSQL, ws.ExecutorID, except, ws.Dir, authority.actor, authority.legacyRoot))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var c claim
		var otherRoot uuid.UUID
		if err := rows.Scan(&c.sid, &c.owner, &otherRoot, &c.dir); err != nil {
			return err
		}
		c.dir = filepath.Clean(c.dir)
		if c.owner == authority.actor && (c.owner != "service:unrecorded" || otherRoot == authority.legacyRoot) {
			held = held || c.dir == dir
			continue
		}
		if !containsDirectory(dir, c.dir) && !containsDirectory(c.dir, dir) {
			continue
		}
		if strings.HasPrefix(c.owner, "session:") {
			indirect = append(indirect, c)
		} else {
			direct = append(direct, c)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Resolve the session-owned claims first: one of them may be my own authority's hold on this
	// very directory, which is what lets a shared directory be claimed again.
	for _, c := range indirect {
		otherOwner, err := directoryOwner(ctx, tx, c.owner, uuid.Nil)
		if err != nil {
			return err
		}
		if otherOwner == authority {
			held = held || c.dir == dir
			continue
		}
		direct = append(direct, c)
	}
	for _, c := range direct {
		if held && c.dir == dir {
			continue
		}
		return conflict(c.sid)
	}
	return nil
}

func checkLegacyHolds(ctx context.Context, tx pg.Tx, ws event.WorkspaceRef, authority directoryAuthority) error {
	rows, err := tx.Query(ctx, pg.Read(`select h.executor_ids, h.directories, s.owner, s.root_id
		from legacy_holds h left join sessions s on s.id = h.session
		where $1 = any(h.executor_ids)`, ws.ExecutorID))
	if err != nil {
		return err
	}
	type hold struct {
		executors, directories []string
		owner                  *string
		root                   *uuid.UUID
	}
	var matches []hold
	for rows.Next() {
		var h hold
		if err := rows.Scan(&h.executors, &h.directories, &h.owner, &h.root); err != nil {
			rows.Close()
			return err
		}
		for _, dir := range h.directories {
			dir = filepath.Clean(dir)
			if containsDirectory(ws.Dir, dir) || containsDirectory(dir, ws.Dir) {
				matches = append(matches, h)
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, h := range matches {
		if h.owner != nil && h.root != nil {
			heldBy, err := directoryOwner(ctx, tx, *h.owner, *h.root)
			if err != nil {
				return err
			}
			if heldBy == authority {
				continue
			}
		}
		return fmt.Errorf("directory %s is held by legacy executors %v: %w", ws.Dir, h.executors, ErrBusy)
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
	if result.actor != "service:unrecorded" {
		result.legacyRoot = uuid.Nil
	}
	return result, nil
}

func (l *PG) ToolExecutors(ctx context.Context, sid uuid.UUID) ([]string, error) {
	rows, err := l.pool.QueryText(ctx, `select distinct start.body ->> 'executor_id'
		from events start
		where start.session_id = $1 and start.kind = 'tool_started' and start.author = 'executor'
		and start.body ->> 'namespace' = 'true'
		and coalesce(start.body ->> 'executor_id', '') <> ''
		order by 1`, sid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// CanStopToolSession authorizes a session-wide stop by the current holder.
// Quarantine itself authorizes cleanup at the epoch that set it, even though
// that transaction clears the lease. Use the database clock, as fencing does.
func (l *PG) CanStopToolSession(ctx context.Context, sid uuid.UUID, epoch int64) (bool, error) {
	var ok bool
	err := l.pool.QueryRowText(ctx, `select exists (
		select 1 from sessions where id = $1 and lease_epoch = $2
		and (quarantined or (lease_owner is not null and lease_expires_at > clock_timestamp()))
	)`, sid, epoch).Scan(&ok)
	return ok, err
}
