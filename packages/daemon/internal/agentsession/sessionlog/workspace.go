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
	// EvalSymlinks walks dot-dot after following the preceding link, unlike
	// filepath.Abs and Join, which first clean the string.
	raw := dir
	if !filepath.IsAbs(raw) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		raw = cwd + string(os.PathSeparator) + raw
	}
	canonical, err := resolveDirectory(raw)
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
	dir := ws.Dir
	conflict := func(sid uuid.UUID) error {
		return fmt.Errorf("directory %s on executor %s is in use by session %s of another owner: %w", ws.Dir, ws.ExecutorID, sid, ErrForbidden)
	}
	type claim struct {
		sid   uuid.UUID
		owner string
	}
	var indirect []claim
	rows, err := tx.Query(ctx, pg.Read(`with claims as (
		select id, owner, root_id, workspace ->> 'dir' as dir from sessions
			where state = 'open' and workspace ->> 'executor_id' = $1
		union
		select s.id, s.owner, s.root_id, e.body ->> 'workspace_dir' from sessions s
			join events e on e.session_id = s.id
			where e.kind = 'tool_started' and e.body ->> 'executor_id' = $1 and e.body ? 'workspace_dir'
			  and (e.call_id = any(s.open_calls) or exists (
				select from executor_stops stop where stop.executor_id = $1
				  and stop.session_id = s.id and stop.call_id = e.call_id))
	)
	select id, owner, dir from claims where id <> $2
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
