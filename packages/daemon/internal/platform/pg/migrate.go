package pg

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func (p *Pool) Migrate(ctx context.Context, all []migrations.Migration) (int, error) {
	ctx = InClass(ctx, ClassBoot)
	var recorded map[int]bool
	var readErr error
	err := TransactRaw(ctx, begins{p}, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		recorded, readErr = recordedVersions(ctx, tx)
		return readErr
	})
	switch {
	case readErr != nil:
		return 0, readErr
	case err != nil:
		return 0, fmt.Errorf("read schema_version: %w", err)
	}
	applied := 0
	for _, migration := range all {
		if recorded[migration.Version] {
			continue
		}
		ran, err := p.applyMigration(ctx, migration)
		if err != nil {
			return applied, fmt.Errorf("apply migration %s: %w", migration.Name, err)
		}
		if ran {
			applied++
		}
	}
	return applied, nil
}

func recordedVersions(ctx context.Context, tx pgx.Tx) (map[int]bool, error) {
	exists, err := SchemaVersionExists(ctx, tx)
	if err != nil || !exists {
		return nil, err
	}
	rows, err := tx.Query(ctx, "select version::bigint from schema_version")
	if err != nil {
		return nil, fmt.Errorf("read schema_version: %w", err)
	}
	recorded := map[int]bool{}
	var version int
	if _, err := pgx.ForEachRow(rows, []any{&version}, func() error {
		recorded[version] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read schema_version: %w", err)
	}
	return recorded, nil
}

func (p *Pool) applyMigration(ctx context.Context, migration migrations.Migration) (bool, error) {
	session, err := p.Session(ctx)
	if err != nil {
		return false, err
	}
	defer session.release(ctx, migration.Name)
	ran := false
	err = session.MigrateUngated(ctx, func(ctx context.Context, tx *MigrationTx) error {
		recorded, err := versionRecorded(ctx, tx, migration.Version)
		if err != nil || recorded {
			return err
		}
		if migration.Version == migrations.RetainedTaskHistory {
			if _, err := tx.Exec(ctx, `select set_config('legion.migrating_project', $1, true)`, p.GateProject()); err != nil {
				return err
			}
		}
		switch migration.Version {
		case migrations.IdleReleaseRemoved:
			if err := requireRecoverableIdleReleases(ctx, tx); err != nil {
				return err
			}
		case migrations.UnownedReleaseRemoved:
			if err := archiveSettledAutomaticReleases(ctx, tx); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, migration.SQL); err != nil {
			return err
		}
		if migration.Version > math.MaxInt32 {
			if err := widenSchemaVersion(ctx, tx); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", migration.Version); err != nil {
			return fmt.Errorf("record version %d: %w", migration.Version, err)
		}
		ran = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return ran, nil
}

const closeBundle = `(coalesce((o.payload->>'close')::boolean, false)
	or coalesce(jsonb_array_length(o.payload->'closeRoles'), 0) > 0)`

func requireRecoverableIdleReleases(ctx context.Context, tx *MigrationTx) error {
	if _, err := tx.Exec(ctx, `lock table issue_releases, outbox, pod_releases, issues, claims,
		project_pause_pod_holds, pod_resumes, pod_wake_backstops in share row exclusive mode`); err != nil {
		return fmt.Errorf("lock automatic releases before idle recovery: %w", err)
	}
	if err := validateReleasedClaimIdentity(ctx, tx); err != nil {
		return err
	}
	// The historical DELETE matches by issue and range alone. A release effect
	// also needs the matching project, and a close never belongs to the release.
	return refusePendingAutomaticReleases(ctx, tx, `with recoverable as (
		select m.id, m.project, m.issue, m.first_row, m.last_row, m.suspended
		from issue_releases m
		join issues i on i.key = m.issue and lower(i.project) = m.project
		where m.kind = 'idle' and not m.committed and m.project = lower(split_part(m.issue, '-', 1))
		  and not exists (select 1 from pod_releases p where p.issue_release_id = m.id)
		  and not exists (
		      select 1 from claims c
		      where c.issue = m.issue and c.token = any(m.suspended)
		        and c.state = 'suspended' and c.suspended_by = 'released' and c.project <> m.project)
	), effects as (
		select o.project, o.issue, o.id, o.lease_until,
		    case when o.kind = 'issue_bundle' then `+closeBundle+` else false end as is_close
		from outbox o
		where o.kind in ('issue_release', 'issue_bundle')
		   or (o.kind = 'supervise' and o.payload->>'op' = 'release')
	)
	select exists (
		select 1 from issue_releases m
		where not exists (select 1 from recoverable r where r.id = m.id)
	) or exists (
		select 1 from effects e
		left join recoverable r on r.issue = e.issue and e.id between r.first_row and r.last_row
		where (e.is_close and r.id is not null)
		   or (not e.is_close and (r.id is null or r.project is distinct from lower(e.project)
		       or e.lease_until > statement_timestamp()))
	) or exists (
		select 1 from outbox o
		where o.kind = 'supervise' and o.payload->>'op' = 'start' and o.payload ? 'releaseResume'
		  and o.lease_until > statement_timestamp()
	) or exists (
		select 1 from claims c
		left join issues i on i.key = c.issue and lower(i.project) = c.project
		left join recoverable r on r.project = c.project and r.issue = c.issue and c.token = any(r.suspended)
		left join lateral (
			-- An empty named claim resolves to the default at runtime but does not suppress the historical INSERT.
			-- Accept only the known old start shape after the migration strips releaseResume.
			select count(*) as starts,
				count(*) filter (where lower(o.project) = c.project and o.payload->>'tree' = i.tree
					and o.payload->>'role' = c.role
					and (o.lease_until is null or o.lease_until <= statement_timestamp())
					and jsonb_typeof(o.payload->'generation') = 'number'
					and (o.payload->>'claim') is distinct from ''
					and coalesce(o.payload->>'issue', '') = ''
					and coalesce(jsonb_typeof(o.payload->'task'), 'null') in ('string', 'null')
					and coalesce(jsonb_typeof(o.payload->'releaseResume'), 'null') in ('boolean', 'null')
					and o.payload - array['op', 'tree', 'role', 'claim', 'generation', 'task', 'issue', 'releaseResume'] = '{}'::jsonb
					and o.payload->>'generation' = (case
						when c.role = 'architect' and c.issue = i.tree and coalesce(i.tree_generation, 0) <> 0
						then i.tree_generation else i.generation end)::text) as current_starts
			from outbox o
			where o.issue = c.issue and o.kind = 'supervise' and o.payload->>'op' = 'start'
			  and coalesce(nullif(o.payload->>'claim', ''),
				'legion-' || c.project || '-' || lower(c.issue) || '-' || (o.payload->>'role')) = c.token
		) s on true
		where c.state = 'suspended' and c.suspended_by = 'released'
		  and not ((s.starts = 0 and r.id is not null) or (s.starts = 1 and s.current_starts = 1))
	) or exists (select 1 from project_pause_pod_holds where ended_at is null)
	  or exists (select 1 from pod_resumes where first_turn_at is null and closed_at is null)
	  or exists (select 1 from pod_wake_backstops where not fired)`)
}

func validateReleasedClaimIdentity(ctx context.Context, tx *MigrationTx) error {
	rows, err := tx.Query(ctx, `select token, project, issue, role from claims
		where state = 'suspended' and suspended_by = 'released'`)
	if err != nil {
		return fmt.Errorf("read released claim identities: %w", err)
	}
	var token, project, issue, role string
	_, err = pgx.ForEachRow(rows, []any{&token, &project, &issue, &role}, func() error {
		claimToken := claim.Token(token)
		tokenProject, validProject := claimToken.Project()
		tokenIssue, validIssue := claimToken.IssueKey()
		if !validProject || !validIssue || tokenProject != project || tokenIssue != issue || !claim.IsRole(claim.Role(role)) {
			return fmt.Errorf("%s: released claim %q does not identify a role of %s/%s", settleAutomaticReleases, token, project, issue)
		}
		return nil
	})
	return err
}

func archiveSettledAutomaticReleases(ctx context.Context, tx *MigrationTx) error {
	if _, err := tx.Exec(ctx, `lock table issue_releases, outbox, pod_releases in share row exclusive mode`); err != nil {
		return fmt.Errorf("lock automatic releases before retirement: %w", err)
	}
	if err := refusePendingAutomaticReleases(ctx, tx, `select exists (select 1 from issue_releases) or exists (
		select 1 from outbox o where o.kind = 'issue_release'
		   or (o.kind = 'supervise' and o.payload->>'op' = 'release')
		   or (o.kind = 'issue_bundle' and not `+closeBundle+`))`); err != nil {
		return err
	}
	// Keep nonempty audit through a way back. The archive has no dependency on the old sequence,
	// and an old daemon can reuse receipt IDs after the way back recreates that sequence.
	if _, err := tx.Exec(ctx, `do $archive_pod_releases$
		declare
			reader oid;
		begin
			if not exists (select 1 from pod_releases) then
				return;
			end if;
			if to_regclass('pod_releases_archive') is null then
				create table pod_releases_archive (like pod_releases including constraints);
				for reader in
					select distinct a.grantee
					from pg_catalog.pg_class c cross join lateral pg_catalog.aclexplode(c.relacl) a
					where c.oid = 'pod_releases_archive'::regclass and a.grantee <> c.relowner
				loop
					execute 'revoke all on table pod_releases_archive from ' ||
						case when reader = 0 then 'public' else quote_ident(pg_get_userbyid(reader)) end;
				end loop;
			end if;
			lock table pod_releases_archive in share row exclusive mode;
			insert into pod_releases_archive
				select p.* from pod_releases p
				where not exists (
					select 1 from pod_releases_archive a
					where a.project = p.project and a.issue = p.issue and a.id = p.id
					  and row(a.*) is not distinct from row(p.*)
				);
		end $archive_pod_releases$`); err != nil {
		return fmt.Errorf("archive settled pod release receipts: %w", err)
	}
	return nil
}

const settleAutomaticReleases = "settle pending automatic releases before removing their executor"

func refusePendingAutomaticReleases(ctx context.Context, tx *MigrationTx, query string) error {
	var pending bool
	if err := tx.QueryRow(ctx, query).Scan(&pending); err != nil {
		return fmt.Errorf("read automatic releases before retirement: %w", err)
	}
	if pending {
		return errors.New(settleAutomaticReleases)
	}
	return nil
}

type MigrationTx struct{ tx pgx.Tx }

func (t *MigrationTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.tx.Exec(ctx, sql, storableArgs(args)...)
}

func (t *MigrationTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.tx.Query(ctx, sql, storableArgs(args)...)
}

func (t *MigrationTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.tx.QueryRow(ctx, sql, storableArgs(args)...)
}

func (s *Session) MigrateUngated(ctx context.Context, fn func(ctx context.Context, tx *MigrationTx) error) error {
	s.reset = true
	return pgx.BeginTxFunc(ctx, s.conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := TakeLock(ctx, tx, KeyMigrate); err != nil {
			return fmt.Errorf("lock the schema: %w", err)
		}
		return fn(ctx, &MigrationTx{tx: tx})
	})
}

func widenSchemaVersion(ctx context.Context, tx *MigrationTx) error {
	schema, table, exists, err := schemaVersionSchema(ctx, tx)
	if err != nil || !exists || !table {
		return err
	}
	var dataType string
	err = tx.QueryRow(ctx, `select data_type from information_schema.columns
		where table_schema = $1 and table_name = 'schema_version' and column_name = 'version'`, schema).Scan(&dataType)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the type of schema_version.version: %w", err)
	}
	if dataType != "integer" {
		return nil
	}
	if _, err := tx.Exec(ctx, "alter table "+pgx.Identifier{schema, "schema_version"}.Sanitize()+" alter column version type bigint"); err != nil {
		return fmt.Errorf("widen schema_version.version to bigint: %w", err)
	}
	return nil
}

func versionRecorded(ctx context.Context, tx *MigrationTx, version int) (bool, error) {
	exists, err := SchemaVersionExists(ctx, tx)
	if err != nil || !exists {
		return false, err
	}
	var recorded bool
	if err := tx.QueryRow(ctx, "select exists (select 1 from schema_version where version = $1::bigint)", version).Scan(&recorded); err != nil {
		return false, fmt.Errorf("read schema_version: %w", err)
	}
	return recorded, nil
}

// SchemaVersionExists answers whether a relation named schema_version is in a schema of the search
// path, where an unqualified schema_version resolves. It reads pg_catalog.pg_class, which a
// statement at read committed reads afresh, so under the migration lock it sees a schema_version
// that another process committed while this one waited; to_regclass can answer from this backend's
// catalog cache, which waiting on an advisory lock does not refresh.
func SchemaVersionExists(ctx context.Context, q rowQuerier) (bool, error) {
	_, _, exists, err := schemaVersionSchema(ctx, q)
	return exists, err
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func schemaVersionSchema(ctx context.Context, q rowQuerier) (schema string, table, exists bool, err error) {
	err = q.QueryRow(ctx, `select n.nspname::text, c.relkind in ('r', 'p') from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.relname = 'schema_version' and n.nspname = any (current_schemas(true))
		order by array_position(current_schemas(true), n.nspname) limit 1`).Scan(&schema, &table)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, false, nil
	}
	if err != nil {
		return "", false, false, fmt.Errorf("look for schema_version: %w", err)
	}
	return schema, table, true, nil
}
