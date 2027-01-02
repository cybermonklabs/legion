package sessionlog

import (
	"bytes"
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/pgdsn"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// DSNSetting names the setting the log's DSN comes from, as a refusal of a DSN pgx cannot parse
// names it.
const DSNSetting = "harness.postgres_dsn_file"

// DefaultLease is how long an Acquire or a Renew holds a lease when Config names no Lease.
const DefaultLease = 30 * time.Second

// DefaultMaxActiveDescendants is the budget of each root's entire tree: how many of its
// descendants may have work (a turn, open calls, or waiting wake inputs, compaction or close) when
// another is created.
const DefaultMaxActiveDescendants = 32

// Config is the log's configuration. Lease is how long an Acquire or a Renew holds a lease, by the
// database's clock; a test shortens it. Log takes the log's lines, the process's default logger
// where it is nil.
type Config struct {
	Lease                time.Duration
	Log                  *slog.Logger
	Operators            []string
	DriverRevision       string
	MaxActiveDescendants int
}

// PG is the Log over Postgres. Its pool reaches the database directly, not through a transaction
// pooler, since Wake's connection must LISTEN.
type PG struct {
	pool                 *pg.Pool
	lease                time.Duration
	operators            []string
	revision             string
	maxActiveDescendants int
	sweepPage            int
}

var _ Log = (*PG)(nil)

// Open connects to the log's database. It applies no migration: Migrate does.
func Open(ctx context.Context, dsn string, cfg Config) (*PG, error) {
	if cfg.Lease <= 0 {
		cfg.Lease = DefaultLease
	}
	switch {
	case cfg.MaxActiveDescendants < 0:
		return nil, errors.New("sessionlog: MaxActiveDescendants must be positive")
	case cfg.MaxActiveDescendants == 0:
		cfg.MaxActiveDescendants = DefaultMaxActiveDescendants
	}
	var opts []pg.Option
	if cfg.Log != nil {
		opts = append(opts, pg.WithLog(cfg.Log))
	}
	pool, err := pg.Open(ctx, dsn, opts...)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, dsn, err)
	}
	revision := cfg.DriverRevision
	if revision == "" {
		revision = "unversioned"
	}
	return &PG{pool: pool, lease: cfg.Lease, operators: slices.Clone(cfg.Operators), revision: revision,
		maxActiveDescendants: cfg.MaxActiveDescendants}, nil
}

// Close releases the pool's connections.
func (l *PG) Close() { l.pool.Close() }

//go:embed migrations/*.up.sql
var migrationFiles embed.FS

type migration struct {
	version int64
	name    string
	sql     string
}

func loadMigrations(fsys fs.FS) ([]migration, error) {
	names, err := fs.Glob(fsys, "migrations/*.up.sql")
	if err != nil {
		return nil, err
	}
	var all []migration
	seen := map[int64]string{}
	for _, name := range names {
		base := path.Base(name)
		if len(base) < 16 || base[14] != '_' {
			return nil, fmt.Errorf("sessionlog: migration %s is not named <UTC YYYYMMDDHHMMSS>_<slug>.up.sql", base)
		}
		if _, err := time.Parse("20060102150405", base[:14]); err != nil {
			return nil, fmt.Errorf("sessionlog: migration %s does not start with a UTC moment: %w", base, err)
		}
		version, _ := strconv.ParseInt(base[:14], 10, 64)
		if other, dup := seen[version]; dup {
			return nil, fmt.Errorf("sessionlog: migrations %s and %s share version %d", other, base, version)
		}
		seen[version] = base
		text, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, err
		}
		all = append(all, migration{version: version, name: base, sql: string(text)})
	}
	slices.SortFunc(all, func(a, b migration) int { return cmp.Compare(a.version, b.version) })
	return all, nil
}

// Migrate applies every embedded migration the database has not recorded, in version order, each
// with its schema_version row in one transaction under the migration advisory lock, and reports
// how many it applied. Two processes that migrate at once apply each migration once: the second to
// take the lock finds its version recorded.
func (l *PG) Migrate(ctx context.Context) (int, error) {
	all, err := loadMigrations(migrationFiles)
	if err != nil {
		return 0, err
	}
	return l.migrate(ctx, all)
}

func (l *PG) migrate(ctx context.Context, all []migration) (int, error) {
	recorded, err := l.recordedVersions(ctx)
	if err != nil {
		return 0, fmt.Errorf("sessionlog: read schema_version: %w", err)
	}
	applied := 0
	for _, m := range all {
		if recorded[m.version] {
			continue
		}
		ran, err := l.apply(ctx, m)
		if err != nil {
			return applied, fmt.Errorf("sessionlog: apply migration %s: %w", m.name, err)
		}
		if ran {
			applied++
		}
	}
	return applied, nil
}

var errRecorded = errors.New("sessionlog: migration already recorded")

func (l *PG) apply(ctx context.Context, m migration) (bool, error) {
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if _, err := tx.Exec(ctx, pg.Lock(pg.KeyMigrate)); err != nil {
			return fmt.Errorf("lock the schema: %w", err)
		}
		exists, err := ledgerExists(ctx, tx)
		if err != nil {
			return err
		}
		if exists {
			var recorded bool
			if err := tx.QueryRow(ctx, pg.Read(`select exists (select 1 from schema_version where version = $1)`, m.version)).Scan(&recorded); err != nil {
				return err
			}
			if recorded {
				return errRecorded
			}
		}
		if _, err := tx.Exec(ctx, pg.Write(m.sql)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, pg.Write(`insert into schema_version (version) values ($1)`, m.version)); err != nil {
			return fmt.Errorf("record version %d: %w", m.version, err)
		}
		return nil
	})
	if errors.Is(err, errRecorded) {
		return false, nil
	}
	return err == nil, err
}

func (l *PG) recordedVersions(ctx context.Context) (map[int64]bool, error) {
	var recorded map[int64]bool
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		recorded = map[int64]bool{}
		exists, err := ledgerExists(ctx, tx)
		if err != nil {
			return err
		}
		if !exists {
			return nil
		}
		rows, err := tx.Query(ctx, pg.Read(`select version from schema_version`))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var version int64
			if err := rows.Scan(&version); err != nil {
				return err
			}
			recorded[version] = true
		}
		return rows.Err()
	})
	return recorded, err
}

func ledgerExists(ctx context.Context, tx pg.Tx) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, pg.Read(`select exists (select 1 from pg_catalog.pg_tables where tablename = 'schema_version' and schemaname = any (current_schemas(true)))`)).Scan(&exists)
	return exists, err
}

// CheckSchema answers ErrSchemaOld, naming the missing migrations, when the database has not
// recorded every migration this binary embeds. It only reads schema_version, so any role's login
// can run it before it serves; Migrate is the operator's step that brings the schema forward.
func (l *PG) CheckSchema(ctx context.Context) error {
	all, err := loadMigrations(migrationFiles)
	if err != nil {
		return err
	}
	recorded, err := l.recordedVersions(ctx)
	if err != nil {
		return fmt.Errorf("sessionlog: check the schema: %w", err)
	}
	var missing []string
	for _, m := range all {
		if !recorded[m.version] {
			missing = append(missing, m.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: the database has not applied %v", ErrSchemaOld, missing)
	}
	return nil
}

// Create records a new session. Its id is a version 7 UUID, so ids grow with time and new rows
// land at the end of the primary key's index.
func (l *PG) Create(ctx context.Context, creator event.Actor, s SessionSpec) (uuid.UUID, error) {
	if s.Fork != nil {
		return uuid.Nil, fmt.Errorf("sessionlog: create: a fork needs CreateFork: %w", ErrWriter)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, err
	}
	return l.create(ctx, id, creator, s, nil, "")
}

func (l *PG) CreateTaskChild(ctx context.Context, s SessionSpec, parentEpoch int64, task string) (uuid.UUID, error) {
	if s.Fork != nil {
		return uuid.Nil, fmt.Errorf("sessionlog: create task child: a fork needs CreateForkTaskChild: %w", ErrWriter)
	}
	if err := setTaskEpoch(&s, parentEpoch, task); err != nil {
		return uuid.Nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, err
	}
	return l.create(ctx, id, event.SessionActor(*s.Parent), s, nil, task)
}

func setTaskEpoch(s *SessionSpec, epoch int64, task string) error {
	if s.Parent == nil || s.Key == "" || task == "" {
		return fmt.Errorf("sessionlog: create task child: parent, task key and text are required: %w", ErrWriter)
	}
	if epoch <= 0 {
		return ErrFenced
	}
	s.ParentEpoch = epoch
	return nil
}

func (l *PG) create(ctx context.Context, id uuid.UUID, creator event.Actor, s SessionSpec, open *event.Event, task string) (uuid.UUID, error) {
	if !creator.CanAct() {
		return uuid.Nil, fmt.Errorf("sessionlog: create: invalid actor %q (via %q): %w", creator, creator.Via, ErrWriter)
	}
	if s.CreationAttempt != nil && (creator != event.Service("dispatch") || s.Parent != nil || s.Fork != nil || s.Workspace != nil || *s.CreationAttempt == uuid.Nil) {
		return uuid.Nil, fmt.Errorf("sessionlog: creation attempt needs a workspace-free Dispatch root: %w", ErrForbidden)
	}
	if s.ParentEpoch != 0 && (s.Parent == nil || creator != event.SessionActor(*s.Parent)) {
		return uuid.Nil, fmt.Errorf("sessionlog: create: a task child needs its parent as creator: %w", ErrWriter)
	}
	if s.Parent != nil && s.ParentSeq != 0 && s.Key != "" && s.ParentEpoch == 0 {
		return uuid.Nil, fmt.Errorf("sessionlog: create: a task child needs its parent's lease epoch: %w", ErrWriter)
	}
	if len(s.TaskHooks) != 0 && (task == "" || s.Fork != nil) {
		return uuid.Nil, fmt.Errorf("%w: task input hooks require a fresh task child", ErrWriter)
	}
	if s.Depth < 0 {
		return uuid.Nil, fmt.Errorf("sessionlog: create: depth %d is negative", s.Depth)
	}
	var workspace *string
	if s.Workspace != nil {
		dir, err := canonicalDirectory(s.Workspace.Dir)
		if err != nil {
			return uuid.Nil, err
		}
		ref := *s.Workspace
		ref.Dir = dir
		s.Workspace = &ref
		encoded, err := json.Marshal(s.Workspace)
		if err != nil {
			return uuid.Nil, err
		}
		text := string(encoded)
		workspace = &text
	}
	env := s.Env
	if env == nil {
		env = map[string]string{}
	}
	envJSON, err := json.Marshal(env)
	if err != nil {
		return uuid.Nil, err
	}
	tools := s.Tools
	if tools == nil {
		tools = []string{}
	}
	var key *string
	if s.Key != "" {
		key = &s.Key
	}
	var forkSession *uuid.UUID
	var forkSeq *int64
	var keep []string
	var headSeq int64
	if s.Fork != nil {
		forkSession, forkSeq, keep = &s.Fork.Session, &s.Fork.Seq, s.Fork.Keep
		headSeq = s.Fork.Seq
	}
	var parentSeq *int64
	if s.ParentSeq != 0 {
		parentSeq = &s.ParentSeq
	}
	created := id
	err = l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		created = id
		if s.Fork != nil {
			if err := l.checkForkSource(ctx, tx, creator, *s.Fork); err != nil {
				return err
			}
			if err := pinForkDefinition(ctx, tx, &s); err != nil {
				return err
			}
		}
		owner := creator
		ancestors := []uuid.UUID{}
		root := s.Root
		if root == uuid.Nil {
			root = id
		}
		inheritedWorkspace := false
		if s.Parent != nil {
			var parentRoot uuid.UUID
			var parentOwner, parentExecutor, parentDir string
			var parentOpen, closePending, parentHoldsWorkspace bool
			err := tx.QueryRow(ctx, pg.Write(`select root_id, owner, ancestors, state = 'open',
				close_pending, workspace is not null, coalesce(workspace ->> 'executor_id', ''),
				coalesce(workspace ->> 'dir', ''), budget_key from sessions where id = $1 for share`, *s.Parent)).
				Scan(&parentRoot, &parentOwner, &ancestors, &parentOpen, &closePending, &parentHoldsWorkspace, &parentExecutor, &parentDir, &s.BudgetKey)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNoSession
			}
			if err != nil {
				return err
			}
			owner, err = event.ParseActor(parentOwner)
			if err != nil {
				return err
			}
			relation := access.Relate(*s.Parent, owner, ancestors, l.operators, creator)
			if !access.Permits(relation, access.StartChild) {
				return forbidden(*s.Parent, creator, relation, access.StartChild)
			}
			if !parentOpen || s.ParentEpoch != 0 && closePending {
				return ErrEnded
			}
			if s.Root != uuid.Nil && s.Root != parentRoot {
				return fmt.Errorf("a child must use its parent's root %s: %w", parentRoot, ErrForbidden)
			}
			root = parentRoot
			if task != "" {
				// Match the wake path's row-before-tree order for a keyed retry.
				err := tx.QueryRow(ctx, pg.Read(`select id from sessions where parent_id = $1 and create_key = $2`, *s.Parent, key)).Scan(&created)
				if err == nil {
					if err := appendTaskInput(ctx, tx, created, creator, l.operators, s, task, l.admitWake); err != nil {
						return err
					}
					return lockParentLease(ctx, tx, *s.Parent, s.ParentEpoch)
				}
				if !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
			}
			if _, err := tx.Exec(ctx, pg.Lock(pg.KeyAgentSessionDescendants, root.String())); err != nil {
				return err
			}
			if s.ParentEpoch != 0 {
				// Check after both locks. Keep the parent's SHARE lock until the child and its input commit.
				var live bool
				if err := tx.QueryRow(ctx, pg.Read(`select coalesce(`+fence("$2", "clock_timestamp()")+`, false) from sessions where id = $1`,
					*s.Parent, s.ParentEpoch)).Scan(&live); err != nil {
					return err
				}
				if !live {
					return ErrFenced
				}
			}
			inheritedWorkspace = s.Workspace != nil && parentHoldsWorkspace && s.Workspace.ExecutorID == parentExecutor &&
				s.Workspace.Dir == parentDir
			ancestors = append(ancestors, *s.Parent)
			var working int
			var noSlot bool
			if err := tx.QueryRow(ctx, pg.Read(`select n, n >= $2 and not exists (
				select 1 from sessions where parent_id = $3 and create_key = $4
			) from (select count(*) as n from sessions
				where root_id = $1 and parent_id is not null and unfinished) as active`,
				root, l.maxActiveDescendants, *s.Parent, key)).Scan(&working, &noSlot); err != nil {
				return err
			}
			if noSlot {
				return l.descendantLimit(working)
			}
		}
		if s.Workspace != nil && !inheritedWorkspace {
			operator := creator.Kind == event.ActorPerson && slices.Contains(l.operators, creator.ID)
			if err := claimDirectory(ctx, tx, *s.Workspace, owner, root, operator, uuid.Nil); err != nil {
				return err
			}
		}
		ownerText := owner.String()
		err := tx.QueryRow(ctx, pg.Write(`
			insert into sessions (id, parent_id, root_id, depth, detached, agent, agent_digest, workspace, tools, env, create_key, owner, ancestors,
				fork_session, fork_seq, fork_keep, head_seq, one_turn, parent_seq, worktree_pending,
				definition_origin, definition_digest, agent_models, creation_attempt, budget_key)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20,
				$21, case when $21 = '' then '' else $7 end, $22, $23, $24)
			on conflict do nothing
			returning id`,
			id, s.Parent, root, s.Depth, s.Detached, s.Agent, s.AgentDigest, workspace, tools, string(envJSON), key, ownerText, ancestors,
			forkSession, forkSeq, keep, headSeq, s.OneTurn, parentSeq, s.WorktreePending, s.AgentOrigin, s.AgentModels, s.CreationAttempt, s.BudgetKey)).Scan(&created)
		inserted := err == nil
		if errors.Is(err, pgx.ErrNoRows) {
			if key != nil {
				if s.Parent == nil {
					err = tx.QueryRow(ctx, pg.Read(`select id from sessions where parent_id is null and owner = $1 and create_key = $2`,
						ownerText, key)).Scan(&created)
				} else {
					err = tx.QueryRow(ctx, pg.Read(`select id from sessions where parent_id = $1 and create_key = $2`,
						*s.Parent, key)).Scan(&created)
				}
			}
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: %s", ErrSessionExists, id)
			}
		}
		if err != nil {
			return err
		}
		if inserted && len(s.MCPServers) != 0 {
			if _, err := tx.Exec(ctx, pg.Write(`insert into session_mcp_servers (session, servers) values ($1, $2)`, id, s.MCPServers)); err != nil {
				return err
			}
		}
		if open != nil && inserted {
			opening := *open
			if s.WorktreePending {
				if s.Parent != nil || s.OneTurn || s.Workspace != nil {
					return ErrWriter
				}
				opening, err = bindForkWorkspace(ctx, tx, id, owner, root, opening)
				if err != nil {
					return err
				}
			}
			if _, _, err := appendEvents(ctx, tx, id, nil, forkDoor, event.Actor{}, nil, AppendOpts{}, []event.Event{opening}, 0); err != nil {
				return err
			}
		}
		if task == "" {
			return nil
		}
		if !inserted {
			// A competing creation can win after the first lookup. It has committed its
			// task input atomically. Do not lock that child while holding the tree lock.
			seq, _, _, err := deliverySeq(ctx, tx, created, "task:"+created.String())
			if err != nil {
				return err
			}
			if seq == 0 {
				return ErrBusy
			}
			return nil
		}
		return appendTaskInput(ctx, tx, created, creator, l.operators, s, task, nil)
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("sessionlog: create: %w", err)
	}
	return created, nil
}

func appendTaskInput(ctx context.Context, tx pg.Tx, child uuid.UUID, creator event.Actor, operators []string, s SessionSpec, task string,
	admit func(context.Context, pg.Tx, uuid.UUID, uuid.UUID, event.Actor, event.Source, string) (bool, error),
) error {
	in, err := event.New(event.KindInput, event.AuthorDriver, event.Input{
		DeliveryID: "task:" + child.String(), Source: event.SourceParent, Wake: true,
		Items:          []event.Item{event.Text(event.RoleUser, task)},
		InheritedHooks: s.TaskHooks,
	})
	if err != nil {
		return err
	}
	_, _, err = appendEvents(ctx, tx, child, nil, gatewayDoor, creator, operators,
		AppendOpts{ParentEpoch: s.ParentEpoch, admitWake: admit}, []event.Event{in}, 0)
	return err
}

func fence(epoch, now string) string {
	return "lease_epoch = " + epoch + " and lease_expires_at > " + now
}

// Hold the parent's lease row through the child write so a takeover cannot pass
// between checking the parent's epoch and committing the write.
func lockParentLease(ctx context.Context, tx pg.Tx, parent uuid.UUID, epoch int64) error {
	var one int
	err := tx.QueryRow(ctx, pg.Write(`with locked as materialized (
		select lease_epoch, lease_expires_at from sessions where id = $1 for share
	)
	select 1 from locked where `+fence("$2", "clock_timestamp()"), parent, epoch)).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return missingOr(ctx, tx, parent, ErrFenced)
	}
	return err
}

// Acquire takes the lease for a tool or fixture that writes one session's log directly. It reads
// no history through a driver, so a build that could not read the history does not keep it out;
// a build that used up its tries does.
func (l *PG) Acquire(ctx context.Context, sid uuid.UUID, owner string) (int64, error) {
	taken, err := l.acquire(ctx, sid, owner, true, false)
	return taken.Epoch, err
}

// AcquireLease takes the lease when none is live, under the next epoch, for the configured lease.
// It judges the session on the locked row, before it changes it: whether the last lease ended
// unmarked (charged here to the build that held it), and whether the session is a suspect.
func (l *PG) AcquireLease(ctx context.Context, sid uuid.UUID, owner string, alone bool) (Taken, error) {
	return l.acquire(ctx, sid, owner, alone, true)
}

func (l *PG) acquire(ctx context.Context, sid uuid.UUID, owner string, alone, reader bool) (Taken, error) {
	var taken Taken
	var setAside bool
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		var free, suspect, unclean, wasQuarantined bool
		var previousBuild *string
		var previousEpoch, driverSeq int64
		var epoch *int64
		err := tx.QueryRow(ctx, pg.Write(`with prior as materialized (
				select id, lease_epoch, lease_build, quarantined, h.driver_head,
					(lease_expires_at is null or lease_expires_at <= clock_timestamp()) and `+eligibleBuild("$4", "$5", "$6", reader)+` as free,
					`+uncleanLease+` as unclean,
					`+uncleanLease+` or (fault_head = h.driver_head
						and coalesce((fault_builds -> $4::text ->> 'crashes')::int, 0) > 0) as suspect
				from sessions, lateral (select `+driverHead+` as driver_head) h
				where id = $1 for no key update of sessions
			), taken as (
				update sessions set lease_owner = $2, lease_epoch = sessions.lease_epoch + 1,
					lease_expires_at = clock_timestamp() + $3 * interval '1 microsecond', lease_resumed = false,
					quarantined = false, quarantined_at = null, unreadable_at = null,
					lease_build = $4, lease_driver_head = prior.driver_head
				from prior where sessions.id = prior.id and prior.free and ($7 or not prior.suspect)
				returning sessions.lease_epoch
			)
			select prior.free, prior.suspect, prior.unclean, prior.quarantined, prior.lease_build, prior.lease_epoch,
				prior.driver_head, taken.lease_epoch
			from prior left join taken on true`,
			sid, owner, l.lease.Microseconds(), l.revision, sessionFaultLimit, sessionCrashLimit, alone)).
			Scan(&free, &suspect, &unclean, &wasQuarantined, &previousBuild, &previousEpoch, &driverSeq, &epoch)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrNoSession
		case err != nil:
			return err
		case epoch == nil && free && suspect:
			return ErrSuspect
		case epoch == nil:
			return ErrHeld
		}
		taken = Taken{Epoch: *epoch, Suspect: suspect}
		if unclean {
			setAside, err = l.recordUncleanLease(ctx, tx, sid, *epoch, previousEpoch, driverSeq, *previousBuild)
			if setAside || err != nil {
				return err
			}
		}
		if wasQuarantined {
			return notifySessionState(ctx, tx, sid)
		}
		return nil
	})
	if err != nil {
		return Taken{}, fmt.Errorf("sessionlog: acquire %s: %w", sid, err)
	}
	if setAside {
		return Taken{}, ErrHeld
	}
	return taken, nil
}

// Held is a lease a driver holds: its session and its epoch, and whether its holder marked the
// session resumed, past the point where a death of its process counts against the session.
type Held struct {
	Session uuid.UUID
	Epoch   int64
	Resumed bool
}

// Lease is how long a lease lasts from its acquire or renewal, by the database's clock.
func (l *PG) Lease() time.Duration { return l.lease }

// Renew extends each of held's leases that is still live by the configured lease from now, in one
// transaction for all of them, and answers the sessions of those it did not renew. It first locks
// the rows in session order, then judges each fence on the locked row by the clock read after the
// locks: Postgres judges an UPDATE's own predicate before it waits on a row lock and, when the
// holder changed nothing, not again after, so a renewal that waited past its lease would bring
// the lease back.
func (l *PG) Renew(ctx context.Context, held ...Held) ([]uuid.UUID, error) {
	if len(held) == 0 {
		return nil, nil
	}
	held = slices.Clone(held)
	slices.SortFunc(held, func(a, b Held) int { return bytes.Compare(a.Session[:], b.Session[:]) })
	ids, epochs, resumed := make([]uuid.UUID, len(held)), make([]int64, len(held)), make([]bool, len(held))
	for i, h := range held {
		ids[i], epochs[i], resumed[i] = h.Session, h.Epoch, h.Resumed
	}
	renewed := make(map[uuid.UUID]bool, len(held))
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		clear(renewed)
		if _, err := tx.Exec(ctx, pg.Write(`select from sessions where id = any($1) order by id for no key update`, ids)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, pg.Write(`update sessions set lease_expires_at = clock_timestamp() + $3 * interval '1 microsecond',
				lease_resumed = held.resumed
			from unnest($1::uuid[], $2::bigint[], $4::boolean[]) as held(id, epoch, resumed)
			where sessions.id = held.id and `+fence("held.epoch", "clock_timestamp()")+` returning sessions.id`,
			ids, epochs, l.lease.Microseconds(), resumed))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				return err
			}
			renewed[id] = true
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlog: renew %d leases: %w", len(held), err)
	}
	var fenced []uuid.UUID
	for _, id := range ids {
		if !renewed[id] {
			fenced = append(fenced, id)
		}
	}
	return fenced, nil
}

// Release ends the live lease of epoch now. The epoch stays, so the next Acquire takes a higher one.
func (l *PG) Release(ctx context.Context, sid uuid.UUID, epoch int64) error {
	return l.fencedUpdate(ctx, "release", sid, epoch, `lease_owner = null, lease_build = null, lease_expires_at = clock_timestamp(),
		fault_builds = case when fault_epoch is distinct from lease_epoch and lease_build is not null
			then fault_builds - lease_build else fault_builds end,
		fault_count = case when fault_epoch is distinct from lease_epoch and lease_build is not null
			then 0 else fault_count end`)
}

func (l *PG) fencedUpdate(ctx context.Context, what string, sid uuid.UUID, epoch int64, set string, args ...any) error {
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		tag, err := tx.Exec(ctx, pg.Write(`with locked as materialized (
				select lease_epoch, lease_expires_at from sessions where id = $1 for no key update
			)
			update sessions set `+set+` where id = $1 and exists (select from locked where `+fence("$2", "clock_timestamp()")+`)`,
			append([]any{sid, epoch}, args...)...))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return missingOr(ctx, tx, sid, ErrFenced)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sessionlog: %s %s at epoch %d: %w", what, sid, epoch, err)
	}
	return nil
}

func missingOr(ctx context.Context, tx pg.Tx, sid uuid.UUID, refused error) error {
	var exists bool
	if err := tx.QueryRow(ctx, pg.Read(`select exists (select 1 from sessions where id = $1)`, sid)).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNoSession
	}
	return refused
}

func (l *PG) admitWake(ctx context.Context, tx pg.Tx, root, sid uuid.UUID, actor event.Actor, source event.Source, delivery string) (bool, error) {
	ending := uuid.Nil
	if child, err := uuid.Parse(actor.ID); err == nil && source == event.SourceChildEnd && actor.Kind == event.ActorSession &&
		delivery == event.ChildEndDeliveryID(child) {
		var holds bool
		if err := tx.QueryRow(ctx, pg.Read(`select exists (select 1 from sessions where id = $1 and parent_id = $2
			and state = 'ended' and not child_end_published)`, child, sid)).Scan(&holds); err != nil {
			return false, err
		}
		if holds {
			ending = child
		}
	}
	if _, err := tx.Exec(ctx, pg.Lock(pg.KeyAgentSessionDescendants, root.String())); err != nil {
		return false, err
	}
	var working int
	if err := tx.QueryRow(ctx, pg.Read(`select count(*) from sessions where root_id = $1 and parent_id is not null and unfinished
		and id <> $2`, root, ending)).Scan(&working); err != nil {
		return false, err
	}
	switch {
	case working < l.maxActiveDescendants:
		return false, nil
	case ending != uuid.Nil:
		return true, nil
	default:
		return false, l.descendantLimit(working)
	}
}

func (l *PG) descendantLimit(working int) error {
	return fmt.Errorf("the session tree has reached its active descendant limit %d: %d descendants have work. A slot frees when a descendant has no work: %w",
		l.maxActiveDescendants, working, ErrForbidden)
}
