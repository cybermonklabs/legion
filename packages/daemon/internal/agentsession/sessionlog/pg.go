package sessionlog

import (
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
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/pgdsn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// DSNSetting names the setting the log's DSN comes from, as a refusal of a DSN pgx cannot parse
// names it.
const DSNSetting = "harness.postgres_dsn_file"

// DefaultLease is how long an Acquire or a Renew holds a lease when Config names no Lease.
const DefaultLease = 30 * time.Second

// Config is the log's configuration. Lease is how long an Acquire or a Renew holds a lease, by the
// database's clock; a test shortens it. Log takes the log's lines, the process's default logger
// where it is nil.
type Config struct {
	Lease time.Duration
	Log   *slog.Logger
}

// PG is the Log over Postgres. Its pool reaches the database directly, not through a transaction
// pooler, since Wake's connection must LISTEN.
type PG struct {
	pool  *pg.Pool
	lease time.Duration
}

var _ Log = (*PG)(nil)

// Open connects to the log's database. It applies no migration: Migrate does.
func Open(ctx context.Context, dsn string, cfg Config) (*PG, error) {
	if cfg.Lease <= 0 {
		cfg.Lease = DefaultLease
	}
	var opts []pg.Option
	if cfg.Log != nil {
		opts = append(opts, pg.WithLog(cfg.Log))
	}
	pool, err := pg.Open(ctx, dsn, opts...)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, dsn, err)
	}
	return &PG{pool: pool, lease: cfg.Lease}, nil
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

// loadMigrations reads every migrations/<UTC YYYYMMDDHHMMSS>_<slug>.up.sql of fsys in version
// order. A file named otherwise, or two files of one version, is refused by name rather than
// applied in an order nobody chose.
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

// migrate is Migrate over a given set, so a test can take a database through a set it crafts.
func (l *PG) migrate(ctx context.Context, all []migration) (int, error) {
	applied := 0
	for _, m := range all {
		ran := false
		err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			ran = false
			if _, err := tx.Exec(ctx, pg.Lock(pg.KeyMigrate)); err != nil {
				return fmt.Errorf("lock the schema: %w", err)
			}
			var exists bool
			if err := tx.QueryRow(ctx, pg.Read(`select to_regclass('schema_version') is not null`)).Scan(&exists); err != nil {
				return err
			}
			if exists {
				var recorded bool
				if err := tx.QueryRow(ctx, pg.Read(`select exists (select 1 from schema_version where version = $1)`, m.version)).Scan(&recorded); err != nil {
					return err
				}
				if recorded {
					return nil
				}
			}
			if _, err := tx.Exec(ctx, pg.Write(m.sql)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, pg.Write(`insert into schema_version (version) values ($1)`, m.version)); err != nil {
				return fmt.Errorf("record version %d: %w", m.version, err)
			}
			ran = true
			return nil
		})
		if err != nil {
			return applied, fmt.Errorf("sessionlog: apply migration %s: %w", m.name, err)
		}
		if ran {
			applied++
		}
	}
	return applied, nil
}

// CheckSchema answers ErrSchemaOld, naming the missing migrations, when the database has not
// recorded every migration this binary embeds. It only reads schema_version, so any role's login
// can run it before it serves; Migrate is the operator's step that brings the schema forward.
func (l *PG) CheckSchema(ctx context.Context) error {
	all, err := loadMigrations(migrationFiles)
	if err != nil {
		return err
	}
	var missing []string
	err = l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		missing = missing[:0]
		var exists bool
		if err := tx.QueryRow(ctx, pg.Read(`select to_regclass('schema_version') is not null`)).Scan(&exists); err != nil {
			return err
		}
		recorded := map[int64]bool{}
		if exists {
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
			if err := rows.Err(); err != nil {
				return err
			}
		}
		for _, m := range all {
			if !recorded[m.version] {
				missing = append(missing, m.name)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sessionlog: check the schema: %w", err)
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: the database has not applied %v", ErrSchemaOld, missing)
	}
	return nil
}

// Create records a new session. Its id is a version 7 UUID, so ids grow with time and new rows
// land at the end of the primary key's index.
func (l *PG) Create(ctx context.Context, s SessionSpec) (uuid.UUID, error) {
	if s.Depth < 0 {
		return uuid.Nil, fmt.Errorf("sessionlog: create: depth %d is negative", s.Depth)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, err
	}
	var workspace *string
	if s.Workspace != nil {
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
	var root *uuid.UUID
	if s.Root != uuid.Nil {
		root = &s.Root
	}
	var key *string
	if s.Key != "" {
		key = &s.Key
	}
	created := id
	err = l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		created = id
		err := tx.QueryRow(ctx, pg.Write(`
			insert into sessions (id, parent_id, root_id, depth, detached, agent, agent_digest, workspace, tools, env, create_key)
			values ($1, $2, coalesce($3, (select root_id from sessions where id = $2), $1), $4, $5, $6, $7, $8, $9, $10, $11)
			on conflict do nothing
			returning id`,
			id, s.Parent, root, s.Depth, s.Detached, s.Agent, s.AgentDigest, workspace, tools, string(envJSON), key)).Scan(&created)
		if errors.Is(err, pgx.ErrNoRows) {
			return tx.QueryRow(ctx, pg.Read(`select id from sessions where parent_id is not distinct from $1 and create_key = $2`,
				s.Parent, key)).Scan(&created)
		}
		return err
	})
	if isForeignKeyViolation(err) {
		return uuid.Nil, fmt.Errorf("sessionlog: create: parent %v: %w", s.Parent, ErrNoSession)
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("sessionlog: create: %w", err)
	}
	return created, nil
}

// fence is the fenced-write predicate over a sessions row: epoch is the row's live lease epoch
// and the lease has not expired at now. Write, Renew and Release take it with the database's
// clock_timestamp(); the differential test takes it with generated clocks and checks it against
// the core's Accept.
func fence(epoch, now string) string {
	return "lease_epoch = " + epoch + " and lease_expires_at > " + now
}

// Acquire takes the lease when none is live, under the next epoch, for the configured lease.
func (l *PG) Acquire(ctx context.Context, sid uuid.UUID, owner string) (int64, error) {
	var epoch int64
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		err := tx.QueryRow(ctx, pg.Write(`
			update sessions set lease_owner = $2, lease_epoch = lease_epoch + 1,
				lease_expires_at = clock_timestamp() + $3 * interval '1 microsecond'
			where id = $1 and (lease_expires_at is null or lease_expires_at <= clock_timestamp())
			returning lease_epoch`, sid, owner, l.lease.Microseconds())).Scan(&epoch)
		if errors.Is(err, pgx.ErrNoRows) {
			return missingOr(ctx, tx, sid, ErrHeld)
		}
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("sessionlog: acquire %s: %w", sid, err)
	}
	return epoch, nil
}

// Renew extends the live lease of epoch by the configured lease from now.
func (l *PG) Renew(ctx context.Context, sid uuid.UUID, epoch int64) error {
	return l.leaseUpdate(ctx, "renew", sid, epoch,
		`lease_expires_at = clock_timestamp() + $3 * interval '1 microsecond'`, l.lease.Microseconds())
}

// Release ends the live lease of epoch now. The epoch stays, so the next Acquire takes a higher one.
func (l *PG) Release(ctx context.Context, sid uuid.UUID, epoch int64) error {
	return l.leaseUpdate(ctx, "release", sid, epoch, `lease_owner = null, lease_expires_at = clock_timestamp()`)
}

func (l *PG) leaseUpdate(ctx context.Context, what string, sid uuid.UUID, epoch int64, set string, args ...any) error {
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		tag, err := tx.Exec(ctx, pg.Write(`update sessions set `+set+` where id = $1 and `+fence("$2", "clock_timestamp()"),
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

// missingOr is ErrNoSession when the log holds no session sid, else refused.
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

func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}
