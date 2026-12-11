package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// CheckServingAuthority refuses identities which can recover schema-changing
// authority. It uses this Store's real session/current users, including startup
// settings and authentication hooks, and changes no database state.
func (s *Store) CheckServingAuthority(ctx context.Context) error {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("cipher serving authority refused: cannot acquire the authority-check connection")
	}
	defer conn.Release()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("cipher serving authority refused: cannot start the read-only authority check")
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	return checkServingAuthority(ctx, tx)
}

func checkServingAuthority(ctx context.Context, db rightsQuerier) error {
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("cipher serving authority refused: "+format, args...)
	}
	var version int
	var session, current, replication string
	if err := db.QueryRow(ctx, `select current_setting('server_version_num')::integer,
		session_user::text,current_user::text,current_setting('session_replication_role')`).Scan(&version, &session, &current, &replication); err != nil {
		return refuse("cannot inspect session_user/current_user")
	}
	if version < 160000 {
		return refuse("PostgreSQL 16 or later is required for role-option inspection")
	}
	var schema string
	// An empty prepared schema has no history yet. Only that absence may use the current
	// schema; a present wrong-kind history object or any catalog error must still refuse.
	if err := db.QueryRow(ctx, `select case when history.oid is null then current_schema() else (
		select n.nspname from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid=c.relnamespace
		where c.oid=history.oid and c.relkind in ('r','p')) end
		from (select pg_catalog.to_regclass('broker_schema_migrations') oid) history`).Scan(&schema); err != nil || (schema != "public" && schema != "broker_test") {
		return refuse("unbound Cipher schema: broker_schema_migrations must resolve in public or broker_test")
	}
	if replication == "replica" {
		return refuse("identity %s has session_replication_role=replica", current)
	}
	policy, err := DatabaseRightsPolicy()
	if err != nil {
		return refuse("cannot read the embedded rights policy")
	}
	// E is the least closure of both actual identities under SET and usable
	// ADMIN hops. P adds the inherited privileges of E. PostgreSQL supplies SET
	// and INHERIT closure (including the implicit pg_database_owner edge).
	// ADMIN alone is not pg_has_role(...,'MEMBER WITH ADMIN OPTION'): GRANT
	// requires ADMIN held by an identity whose privileges the grantor inherits
	// (acl.c has_admin_privs_of_role; user.c check_role_membership_authorization).
	paths := map[string]string{session: pgx.Identifier{session}.Sanitize()}
	agenda := []string{session}
	if current != session {
		paths[current] = pgx.Identifier{current}.Sanitize() + " (current_user)"
		agenda = append(agenda, current)
	}
	privileges := map[string]string{}
	for next := 0; next < len(agenda); next++ {
		identity := agenda[next]
		var attributes string
		if err := db.QueryRow(ctx, `select concat_ws('/',case when rolsuper then 'SUPERUSER' end,
			case when rolcreaterole then 'CREATEROLE' end,case when rolbypassrls then 'BYPASSRLS' end)
			from pg_catalog.pg_roles where rolname=$1`, identity).Scan(&attributes); err != nil {
			return refuse("cannot inspect reachable identity %s", paths[identity])
		}
		if attributes != "" {
			return refuse("identity/path %s has %s", paths[identity], attributes)
		}
		rows, err := db.Query(ctx, `select r.rolname,
			pg_catalog.pg_has_role($1,r.oid,'USAGE'),pg_catalog.pg_has_role($1,r.oid,'SET'),
			exists(select from pg_catalog.pg_auth_members m where m.roleid=r.oid and m.admin_option
				and pg_catalog.pg_has_role($1,m.member,'USAGE'))
			from pg_catalog.pg_roles r order by r.rolname`, identity)
		if err != nil {
			return refuse("cannot inspect SET/INHERIT/ADMIN paths from %s", identity)
		}
		for rows.Next() {
			var target string
			var inherited, selectable, admin bool
			if err := rows.Scan(&target, &inherited, &selectable, &admin); err != nil {
				rows.Close()
				return refuse("cannot inspect SET/INHERIT/ADMIN paths from %s", identity)
			}
			if inherited {
				if _, seen := privileges[target]; !seen {
					privileges[target] = paths[identity]
					if target != identity {
						privileges[target] += " --INHERIT--> " + pgx.Identifier{target}.Sanitize()
					}
				}
			}
			if _, seen := paths[target]; !seen && (selectable || admin) {
				hop := "SET"
				if !selectable {
					hop = "usable ADMIN recovery"
				}
				paths[target] = paths[identity] + " --" + hop + "--> " + pgx.Identifier{target}.Sanitize()
				agenda = append(agenda, target)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return refuse("cannot inspect SET/INHERIT/ADMIN paths from %s", identity)
		}
		var right string
		if err := db.QueryRow(ctx, servingIdentityRights, schema, identity).Scan(&right); err != nil {
			return refuse("cannot inspect schema/database/parameter rights of %s", paths[identity])
		}
		if right != "" {
			return refuse("identity/path %s has %s", paths[identity], right)
		}
	}
	// Do not reject unrelated privileged accounts, nor inert memberships such as
	// authentication-only rds_iam. Only P's reachable capabilities are relevant.
	names := make([]string, 0, len(privileges))
	for name := range privileges {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		switch name {
		case policy.MigrationRole, "cloudsqlsuperuser", "rds_superuser", "pg_database_owner", "pg_write_all_data", "pg_execute_server_program":
			return refuse("identity/path %s reaches unsafe role %s", privileges[name], name)
		}
	}
	var object, owner string
	if err := db.QueryRow(ctx, databaseRightsObjectsCTE+`, owned as (
		select o.owner,o.kind||' '||identified.identity object from objects o
		cross join lateral pg_catalog.pg_identify_object(o.classid,o.oid,0) identified where o.owner<>0
		union all select n.nspowner,'schema '||quote_ident(n.nspname) from pg_catalog.pg_namespace n where n.nspname=$1
		union all select d.datdba,'database '||quote_ident(d.datname) from pg_catalog.pg_database d where d.datname=current_database()
	)
	select o.object,r.rolname from owned o join pg_catalog.pg_roles r on r.oid=o.owner
	where r.rolname=any($2::text[]) order by o.object,r.rolname limit 1`, schema, names).Scan(&object, &owner); err != nil {
		if err == pgx.ErrNoRows {
			return nil
		}
		return refuse("cannot inspect all application owners in schema %s", schema)
	}
	return refuse("identity/path %s has OWNER on %s", privileges[owner], object)
}

// Grant-option recovery is separate from ordinary CREATE: an owner who revoked
// its own CREATE can grant it back. Parameter checks are effective checks, not a
// scan which mistakes the parameter owner's unrelated ACL for delegation.
const servingIdentityRights = `
with ns as (select oid,nspname from pg_catalog.pg_namespace where nspname=$1), problems as (
 select 'CREATE on schema '||quote_ident(nspname) problem from ns where pg_catalog.has_schema_privilege($2,oid,'CREATE')
 union all select 'CREATE WITH GRANT OPTION on schema '||quote_ident(nspname) from ns where pg_catalog.has_schema_privilege($2,oid,'CREATE WITH GRANT OPTION')
 union all select 'CREATE on database '||quote_ident(current_database()) where pg_catalog.has_database_privilege($2,current_database(),'CREATE')
 union all select 'CREATE WITH GRANT OPTION on database '||quote_ident(current_database()) where pg_catalog.has_database_privilege($2,current_database(),'CREATE WITH GRANT OPTION')
 union all select 'SET on parameter session_replication_role' where pg_catalog.has_parameter_privilege($2,'session_replication_role','SET')
 union all select 'ALTER SYSTEM on parameter session_replication_role' where pg_catalog.has_parameter_privilege($2,'session_replication_role','ALTER SYSTEM')
)
select coalesce((select problem from problems order by problem limit 1),'')`
