package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// PreparedMigrations owns migration-only connections. It deliberately exposes no
// serving Store, work pool or LISTEN dialer.
type PreparedMigrations struct {
	store *Store
}

// OpenPreparedMigrations probes as the URL's LOGIN, with incoming role selectors
// removed, before opening any execution connection. Preflight is read-only; it
// never repairs identities, ownership, ACLs, defaults or migration history.
func OpenPreparedMigrations(ctx context.Context, databaseURL string, opts ...Option) (*PreparedMigrations, error) {
	policy, err := DatabaseRightsPolicy()
	if err != nil {
		return nil, migrationBootstrapError("cannot read the embedded rights policy")
	}
	preparedOpts := make([]Option, len(opts)+1)
	copy(preparedOpts, opts)
	preparedOpts[len(opts)] = migrationStartupRole("none")
	probe, err := Open(ctx, databaseURL, preparedOpts...)
	if err != nil {
		return nil, err
	}
	err = checkMigrationBootstrap(ctx, probe, policy)
	probe.Close()
	if err != nil {
		return nil, err
	}
	preparedOpts[len(opts)] = migrationStartupRole(policy.MigrationRole)
	execution, err := Open(ctx, databaseURL, preparedOpts...)
	if err != nil {
		return nil, err
	}
	return &PreparedMigrations{store: execution}, nil
}

// MigrateAll uses the existing runner, including its lock watch, cancellation,
// version recording and disposal of sessions whose state is uncertain.
func (m *PreparedMigrations) MigrateAll(ctx context.Context) error {
	return m.store.MigrateAll(ctx)
}

// BackfillAuditFacts runs the audit-facts backfill as the migration role, the
// only role the rights policy gives INSERT on audit_facts_backfill.
func (m *PreparedMigrations) BackfillAuditFacts(ctx context.Context) (AuditFactsBackfill, error) {
	return BackfillAuditFacts(ctx, m.store)
}

// RotateAuditGeneration rotates the audit source generation as the migration
// role: its fence takes the audit table in a mode only the table's owner may.
func (m *PreparedMigrations) RotateAuditGeneration(ctx context.Context, fresh uuid.UUID) (AuditGenerationRotation, error) {
	return RotateAuditGeneration(ctx, m.store, fresh)
}

func (m *PreparedMigrations) Close() { m.store.Close() }

// ErrMigrationBootstrap is every refusal of the read-only migration preflight: a
// role, right, owner or boundary only an administrator may prepare. Its text
// names roles and catalog objects, never a connection string or credential.
var ErrMigrationBootstrap = errors.New("cipher migration bootstrap required")

func migrationBootstrapError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrMigrationBootstrap, fmt.Sprintf(format, args...))
}

func checkMigrationBootstrap(ctx context.Context, s *Store, policy RightsPolicy) error {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return migrationBootstrapError("cannot acquire the LOGIN preflight connection")
	}
	defer conn.Release()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return migrationBootstrapError("cannot start the read-only preflight")
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	var version int
	if err := tx.QueryRow(ctx, `select current_setting('server_version_num')::integer`).Scan(&version); err != nil || version < 160000 {
		return migrationBootstrapError("PostgreSQL 16 or later is required for role-option inspection")
	}
	for _, name := range []string{policy.MigrationRole, policy.ServingRole} {
		var safe bool
		err := tx.QueryRow(ctx, `select not (r.rolcanlogin or r.rolsuper or r.rolcreatedb or r.rolcreaterole or r.rolreplication or r.rolbypassrls)
			and not exists(select from pg_catalog.pg_auth_members m where m.member=r.oid)
			from pg_catalog.pg_roles r where r.rolname=$1`, name).Scan(&safe)
		if err == pgx.ErrNoRows {
			return migrationBootstrapError("missing NOLOGIN role %s", name)
		}
		if err != nil {
			return migrationBootstrapError("cannot inspect NOLOGIN role %s", name)
		}
		if !safe {
			return migrationBootstrapError("NOLOGIN role %s has unsafe attributes or memberships", name)
		}
	}
	var login string
	var permitted bool
	if err := tx.QueryRow(ctx, `select session_user::text, pg_catalog.pg_has_role(session_user,$1,'SET')`, policy.MigrationRole).Scan(&login, &permitted); err != nil {
		return migrationBootstrapError("cannot inspect LOGIN SET ROLE %s", policy.MigrationRole)
	}
	if !permitted {
		return migrationBootstrapError("LOGIN %s cannot SET ROLE %s", login, policy.MigrationRole)
	}
	// A NOINHERIT migration LOGIN need not have schema USAGE. Resolve its
	// search_path as the validated owner, inside this read-only transaction only.
	if _, err := tx.Exec(ctx, "set local role "+pgx.Identifier{policy.MigrationRole}.Sanitize()); err != nil {
		return migrationBootstrapError("LOGIN %s cannot SET ROLE %s", login, policy.MigrationRole)
	}
	var schema string
	if err := tx.QueryRow(ctx, `select coalesce(current_schema(),'')`).Scan(&schema); err != nil || (schema != "public" && schema != "broker_test") {
		return migrationBootstrapError("unbound Cipher schema; expected public or broker_test with %s USAGE", policy.MigrationRole)
	}
	guard := rightsGuard{policy}
	if err := checkRightsBoundary(ctx, tx, schema, policy, false); err != nil {
		return err
	}
	if err := guard.check(ctx, tx, schema, false); err != nil {
		if errors.Is(err, ErrMigrationBootstrap) {
			return err
		}
		return migrationBootstrapError("%s", err)
	}
	return nil
}

// This is the administrator-prepared part of the policy, not the object/default
// ACLs which the generated rights migration is responsible for changing.
const migrationBootstrapBoundary = `
with ns as (select * from pg_catalog.pg_namespace where nspname=$1),
 db as (select * from pg_catalog.pg_database where datname=current_database()),
 fixed as (select r.*,
  case when rolname=$2 then $4::text[] else $5::text[] end schema_rights,
  case when rolname=$2 then $6::text[] else $7::text[] end database_rights
  from pg_catalog.pg_roles r where rolname in ($2,$3)), problems as (
 select 'schema '||quote_ident(nspname)||' must remain administrator-owned' problem from ns where nspowner in(select oid from fixed)
 union all select 'database '||quote_ident(datname)||' must remain administrator-owned' from db where datdba in(select oid from fixed)
 union all select 'schema '||quote_ident(nspname)||' PUBLIC '||a.privilege_type from ns,
 lateral pg_catalog.aclexplode(coalesce(nspacl,pg_catalog.acldefault('n',nspowner))) a where a.grantee=0
 union all select 'schema '||quote_ident(nspname)||' unexpected '||a.privilege_type||' for '||pg_catalog.pg_get_userbyid(a.grantee) from ns,
 lateral pg_catalog.aclexplode(coalesce(nspacl,pg_catalog.acldefault('n',nspowner))) a
 where a.grantee<>nspowner and a.grantee<>0 and (a.is_grantable or not (
  exists(select from fixed r where r.oid=a.grantee and a.privilege_type=any(r.schema_rights))
  or exists(select from jsonb_array_elements($8::jsonb) g, lateral jsonb_each(g->'schema_acl') expected(role,rights)
    join pg_catalog.pg_roles r on r.rolname=expected.role
    where g->>'schema'='__SCHEMA__' and r.oid=a.grantee and expected.rights ? a.privilege_type)))
 union all select 'schema '||quote_ident(nspname)||' missing '||r.rolname||' '||p.privilege from ns cross join fixed r
 cross join lateral unnest(r.schema_rights) p(privilege)
 where not pg_catalog.has_schema_privilege(r.oid,ns.oid,p.privilege)
 union all select 'database '||quote_ident(datname)||' PUBLIC '||a.privilege_type from db,
 lateral pg_catalog.aclexplode(coalesce(datacl,pg_catalog.acldefault('d',datdba))) a where a.grantee=0
 union all select 'database '||quote_ident(datname)||' missing '||r.rolname||' '||p.privilege from db cross join fixed r
 cross join lateral unnest(r.database_rights) p(privilege)
 where not pg_catalog.has_database_privilege(r.oid,db.oid,p.privilege)
 union all select 'database '||quote_ident(datname)||' unexpected '||pg_catalog.pg_get_userbyid(a.grantee)||' '||a.privilege_type from db,
 lateral pg_catalog.aclexplode(coalesce(datacl,pg_catalog.acldefault('d',datdba))) a
 where a.grantee<>datdba and a.grantee<>0 and (a.is_grantable or not a.privilege_type=any(
  case when exists(select from pg_catalog.pg_roles r where r.oid=a.grantee
    and pg_catalog.pg_has_role(r.oid,(select oid from fixed where rolname=$2),'SET'))
  then $6::text[] else $7::text[] end))
 union all select 'parameter '||p.parname||' delegated '||a.privilege_type||' for '||
 case when a.grantee=0 then 'PUBLIC' else pg_catalog.pg_get_userbyid(a.grantee) end
 from pg_catalog.pg_parameter_acl p cross join lateral pg_catalog.aclexplode(p.paracl) a
 where a.grantee=0 or a.grantee in(select oid from fixed)
)
select coalesce((select problem from problems order by problem limit 1),'')`

// PostgreSQL processes options before the other startup GUCs (postinit.c).
// Remove role options, including invalid/denied roles that would fail before a
// later override, then set the one startup default. No serving/versions path
// calls this option. BeforeConnect is wrapped too, retaining the token minter.
func migrationStartupRole(role string) Option {
	return func(c *pgxpool.Config) {
		selectRole := func(cc *pgx.ConnConfig) {
			for key := range cc.RuntimeParams {
				if strings.EqualFold(key, "role") {
					delete(cc.RuntimeParams, key)
				}
			}
			cc.RuntimeParams["options"] = migrationRoleOptions(cc.RuntimeParams["options"])
			cc.RuntimeParams["role"] = role
		}
		selectRole(c.ConnConfig)
		before := c.BeforeConnect
		c.BeforeConnect = func(ctx context.Context, cc *pgx.ConnConfig) error {
			if before != nil {
				if err := before(ctx, cc); err != nil {
					return err
				}
			}
			selectRole(cc)
			return nil
		}
	}
}

// Split and re-escape like PostgreSQL's pg_split_opts: backslash quotes the next
// byte; shell quotes have no special meaning. Other options retain their values.
func migrationRoleOptions(options string) string {
	var words []string
	for i := 0; i < len(options); {
		for i < len(options) && strings.ContainsRune(" \t\n\r\v\f", rune(options[i])) {
			i++
		}
		var word strings.Builder
		for i < len(options) && !strings.ContainsRune(" \t\n\r\v\f", rune(options[i])) {
			if options[i] == '\\' {
				i++
				if i == len(options) {
					break
				}
			}
			word.WriteByte(options[i])
			i++
		}
		if word.Len() != 0 {
			words = append(words, word.String())
		}
	}
	kept := words[:0]
	for i := 0; i < len(words); i++ {
		word := words[i]
		setting := ""
		separate := word == "-c" && i+1 < len(words)
		if separate {
			setting = words[i+1]
		} else if value, ok := strings.CutPrefix(word, "-c"); ok {
			setting = value
		} else if value, ok := strings.CutPrefix(word, "--"); ok {
			setting = value
		}
		name, _, assigned := strings.Cut(setting, "=")
		if assigned && strings.EqualFold(name, "role") {
			if separate {
				i++
			}
			continue
		}
		kept = append(kept, word)
	}
	for i, word := range kept {
		var escaped strings.Builder
		for _, b := range []byte(word) {
			if b == '\\' || strings.ContainsRune(" \t\n\r\v\f", rune(b)) {
				escaped.WriteByte('\\')
			}
			escaped.WriteByte(b)
		}
		kept[i] = escaped.String()
	}
	return strings.Join(kept, " ")
}
