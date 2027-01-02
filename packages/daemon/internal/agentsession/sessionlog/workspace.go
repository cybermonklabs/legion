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

// canonicalDirectory uses this host's filesystem. Slice A's gateway, driver and executors
// share that filesystem, even when they run in separate processes.
func canonicalDirectory(dir string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("workspace directory is empty: %w", ErrWriter)
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("workspace directory %q is not absolute: %w", dir, ErrWriter)
	}
	// EvalSymlinks walks dot-dot after following the preceding link, unlike
	// filepath.Abs and Join, which first clean the string.
	canonical, err := resolveDirectory(dir)
	if err == nil {
		return canonical, nil
	}
	return "", fmt.Errorf("resolve workspace directory %q: %w: %w", dir, ErrWriter, err)
}

// A claim can outlive its directory. Resolve the existing prefix even when the suffix
// does not exist; Run checks that the whole directory exists before starting a tool.
func resolveDirectory(dir string) (string, error) {
	real, err := filepath.EvalSymlinks(dir)
	if !errors.Is(err, os.ErrNotExist) {
		return real, err
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		// A dangling link is not a missing suffix.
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

// A start exists at most once per call. LIMIT keeps its lookup correlated to
// the bounded set of open calls and owed stops, even on a new database.
const directoryClaimsSQL = `with reserved_forks as (
	select s.id, s.owner, s.root_id, s.fork_session,
		e.body #>> '{fork,worktree_base,workspace,dir}' as base
	from sessions s join events e on e.session_id = s.id and e.seq = s.fork_seq + 1
	where s.state = 'open' and s.worktree_pending
		and e.body #>> '{fork,worktree_base,workspace,executor_id}' = $1
), claims as (
	select id, owner, root_id, workspace ->> 'dir' as dir from sessions
		where state = 'open' and workspace ->> 'executor_id' = $1
	union
	select id, owner, root_id, base || '.forks/' || id::text from reserved_forks
	union
	select f.id, src.owner, src.root_id, f.base
		from reserved_forks f join sessions src on src.id = f.fork_session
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
	)
	select id, owner, dir from claims where id <> $2
	  and (owner <> $3 or (owner = 'service:unrecorded' and root_id <> $4))`

func claimDirectory(ctx context.Context, tx pg.Tx, ws event.WorkspaceRef, owner event.Actor, root uuid.UUID, operator bool, except uuid.UUID) error {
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
	dir := ws.Dir
	conflict := func(sid uuid.UUID) error {
		return fmt.Errorf("directory %s on executor %s is in use by session %s of another owner: %w", ws.Dir, ws.ExecutorID, sid, ErrForbidden)
	}
	type claim struct {
		sid   uuid.UUID
		owner string
	}
	var indirect []claim
	rows, err := tx.Query(ctx, pg.Read(directoryClaimsSQL, ws.ExecutorID, except, authority.actor, authority.legacyRoot))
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
		otherDir = filepath.Clean(otherDir)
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
