#!/usr/bin/env python3
"""Render the internal rights policy, or validate and prepare a disposable fixture.

The JSON file is the sole grant registry. SQL is shared with the Go renderer;
this reader never accepts an arbitrary migration path or executable input.
"""

import argparse
import hashlib
import json
import os
from pathlib import Path
import sys
from urllib.parse import parse_qs, unquote, urlsplit

ROOT = Path(__file__).resolve().parent
MIGRATION = "20261208034000_database_rights.up.sql"


def canonical(value):
    return json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(",", ":")) + "\n"


def unique_object(pairs):
    value = {}
    for key, item in pairs:
        if key in value:
            raise ValueError("duplicate inventory key: " + key)
        value[key] = item
    return value


def read_json(path):
    return json.loads(path.read_text(), object_pairs_hook=unique_object)


def source_policy():
    return read_json(ROOT / "roles_policy.json")


def migration_sql():
    return (ROOT / "roles_migration.sql").read_text().replace(
        "__CIPHER_RIGHTS_POLICY__", canonical(source_policy()).rstrip("\n"), 1
    )


def inventory():
    policy = source_policy()
    digest = hashlib.sha256()
    for path in sorted((ROOT / "migrations").rglob("*")):
        if path.is_file():
            data = path.read_bytes()
            digest.update(f"{path.relative_to(ROOT).as_posix()}\0{len(data)}\0".encode())
            digest.update(data)
    policy["migration_set_digest"] = digest.hexdigest()
    for obj in policy["objects"]:
        obj["owner"] = "cipher_migrate"
        obj["public"] = []
        obj["compatibility"] = list(obj["serving"])
        obj["migration"] = ["OWNER"]
        obj["identity"] = "public." + obj["name"]
        if obj["kind"] in ("function", "procedure", "aggregate"):
            obj["identity"] += "(" + obj.get("arguments", "") + ")"
        if not obj.get("arguments"):
            obj.pop("arguments", None)
    return policy


def identifier(value):
    if not value or len(value.encode("utf-8")) > 63 or chr(0) in value:
        raise ValueError("fixture login must contain 1 to 63 UTF-8 bytes and no NUL")
    if value in ("cipher_migrate", "cipher_serving", "public") or value.startswith("pg_"):
        raise ValueError("fixture login collides with a fixed or system role")
    return '"' + value.replace('"', '""') + '"'


def literal(value):
    return "'" + value.replace("'", "''") + "'"


def validated_inventory(path):
    """Accept only the candidate checkout's complete canonical command output."""
    expected = inventory()
    actual = read_json(Path(path))
    if actual != expected:
        raise ValueError("unknown, malformed or stale inventory: regenerate database-rights from this checkout")
    if Path(path).read_bytes() != canonical(expected).encode():
        raise ValueError("inventory is not canonical cipher-database-rights/1 JSON")
    return expected


def fixed_roles_body(policy):
    """PL/pgSQL body shared by administrator fixtures under the template lock."""
    names = ",".join(literal(role["name"]) for role in policy["roles"])
    return """
  foreach login_name in array array[%s] loop
    if not exists(select from pg_catalog.pg_roles where rolname=login_name) then
      execute format('create role %%I nologin nosuperuser nocreatedb nocreaterole noreplication nobypassrls',login_name);
    end if;
    if exists(select from pg_catalog.pg_roles where rolname=login_name and (rolcanlogin or rolsuper or rolcreatedb or rolcreaterole or rolreplication or rolbypassrls))
      or exists(select from pg_catalog.pg_auth_members m join pg_catalog.pg_roles role on role.oid=m.member where role.rolname=login_name) then
      raise exception 'unsafe fixed role %%',login_name;
    end if;
  end loop;
""" % names


def administrator_grants_sql(policy, migrate_login):
    """Render policy database/schema rights, not application-object ACLs."""
    sql = []
    for authority in ("migration", "serving"):
        role = policy[authority + "_role"]
        schema_rights = ", ".join(policy["schema"][authority])
        database_rights = ", ".join(policy["database"][authority])
        sql.append(f"""do $fixture_grants$ begin
  execute format('grant %s on schema %I to %I', {literal(schema_rights)}, {literal(policy["source_schema"])}, {literal(role)});
  execute format('grant %s on database %I to %I', {literal(database_rights)}, current_database(), {literal(role)});
end $fixture_grants$;""")
    # PostgreSQL checks CONNECT before applying the migration startup role.
    # Its INHERIT FALSE membership cannot supply this policy-defined login right.
    database_rights = ", ".join(policy["database"]["migration"])
    sql.append(f"""do $fixture_login$ begin
  execute format('grant %s on database %I to %I', {literal(database_rights)}, current_database(), {literal(migrate_login)});
end $fixture_login$;""")
    return "\n".join(sql)


def fresh_fixture_sql(policy, migrate_login, serving_login):
    """Prepare an empty public schema without applying any application migration.

    The caller holds the postgres template lock and owns COMMIT/ROLLBACK.
    Passwords are psql variables loaded from its environment, never SQL files.
    format(%L) quotes each one; psql's \\gexec runs the result in this
    transaction without printing it under ECHO=none.
    """
    migrate, serving = identifier(migrate_login), identifier(serving_login)
    if migrate_login == serving_login:
        raise ValueError("migration and serving logins must be distinct")
    fixed_names = ",".join(literal(role["name"]) for role in policy["roles"])
    return f"""
begin;
set local standard_conforming_strings=on;
set local search_path=pg_catalog;
do $fresh_fixture$
declare schema_oid oid; login_name text; r record;
begin
  if current_setting('server_version_num')::integer < 160000 then
    raise exception 'fixture bootstrap requires PostgreSQL 16 or later';
  end if;
  if current_database() in ('postgres','template0','template1')
    or not exists(select from pg_catalog.pg_database
      where datname=current_database() and not datistemplate and datallowconn
        and datdba=(select oid from pg_catalog.pg_roles where rolname=current_user)) then
    raise exception 'fixture bootstrap requires an administrator-owned non-control database';
  end if;
  if current_user in ({fixed_names}) then
    raise exception 'fixture bootstrap requires a separate administrator';
  end if;
  select oid into schema_oid from pg_catalog.pg_namespace
    where nspname='public' and pg_catalog.pg_get_userbyid(nspowner) in (current_user,'pg_database_owner');
  if schema_oid is null then
    raise exception 'fixture bootstrap requires an empty administrator-owned public schema';
  end if;
  -- Namespace dependencies cover all schema object classes, not just tables.
  -- An empty custom schema, extension, event trigger or default ACL also means
  -- this is not the fresh database contract. Never transfer unknown objects.
  if exists(select from pg_catalog.pg_depend
      where refclassid='pg_catalog.pg_namespace'::regclass and refobjid=schema_oid)
    or exists(select from pg_catalog.pg_namespace
      where nspname not in ('public','pg_catalog','information_schema','pg_toast')
        and nspname !~ '^pg_(temp_|toast_temp_)')
    or exists(select from pg_catalog.pg_extension where extname<>'plpgsql')
    or exists(select from pg_catalog.pg_default_acl)
    or exists(select from pg_catalog.pg_event_trigger)
    or exists(select from pg_catalog.pg_largeobject_metadata)
    or exists(select from pg_catalog.pg_foreign_server)
    or exists(select from pg_catalog.pg_foreign_data_wrapper)
    or exists(select from pg_catalog.pg_publication)
    or exists(select from pg_catalog.pg_subscription) then
    raise exception 'fixture bootstrap refuses non-empty or unknown application objects';
  end if;
  if exists(select from pg_catalog.pg_parameter_acl p,
    lateral pg_catalog.aclexplode(p.paracl) a
    where a.grantee=0 or a.grantee in (
      select oid from pg_catalog.pg_roles where rolname in ({fixed_names}))) then
    raise exception 'fixture bootstrap refuses PUBLIC or fixed-role delegated parameter rights';
  end if;
  {fixed_roles_body(policy)}
  -- Only this database's ACL boundary changes. Shared roles are never repaired.
  execute format('alter schema public owner to %I',current_user);
  for r in select distinct a.grantee from pg_catalog.pg_namespace n,
    lateral pg_catalog.aclexplode(coalesce(n.nspacl,pg_catalog.acldefault('n',n.nspowner))) a
    where n.oid=schema_oid and a.grantee<>n.nspowner loop
    execute format('revoke all on schema public from %s cascade',
      case when r.grantee=0 then 'public' else quote_ident(pg_catalog.pg_get_userbyid(r.grantee)) end);
  end loop;
  for r in select distinct a.grantee from pg_catalog.pg_database d,
    lateral pg_catalog.aclexplode(coalesce(d.datacl,pg_catalog.acldefault('d',d.datdba))) a
    where d.datname=current_database() and a.grantee<>d.datdba loop
    execute format('revoke all on database %I from %s cascade',current_database(),
      case when r.grantee=0 then 'public' else quote_ident(pg_catalog.pg_get_userbyid(r.grantee)) end);
  end loop;
end
$fresh_fixture$;
select pg_catalog.format('create role %I login noinherit nosuperuser nocreatedb nocreaterole noreplication nobypassrls password %L', {literal(migrate_login)}, :'migration_password') \\gexec
select pg_catalog.format('create role %I login inherit nosuperuser nocreatedb nocreaterole noreplication nobypassrls password %L', {literal(serving_login)}, :'serving_password') \\gexec
grant "{policy["migration_role"]}" to {migrate} with inherit false,set true,admin false;
grant "{policy["serving_role"]}" to {serving} with inherit true,set true,admin false;
{administrator_grants_sql(policy, migrate_login)}
select pg_catalog.json_build_object('database',current_database())::text;
"""


def fresh_fixture_cleanup_sql(database, migrate_login, serving_login):
    """Remove just these LOGINs and their fixture-local bootstrap ACLs.

    DROP ROLE refuses unexpected ownership or dependencies. DROP OWNED would
    delete objects or revoke shared/other-database grants and is not safe here.
    """
    names = ",".join(map(literal, (migrate_login, serving_login)))
    identifier(migrate_login)
    identifier(serving_login)
    return f"""begin;
set local standard_conforming_strings=on;
set local search_path=pg_catalog;
do $fixture_cleanup$
declare login_name text;
begin
  if current_database()<>{literal(database)} then
    raise exception 'fixture cleanup must run on its original database';
  end if;
  foreach login_name in array array[{names}] loop
    if exists(select from pg_catalog.pg_roles where rolname=login_name) then
      execute format('revoke all on database %I from %I',current_database(),login_name);
      execute format('revoke all on schema public from %I',login_name);
      execute format('drop role %I',login_name);
    end if;
  end loop;
end
$fixture_cleanup$;
commit;
"""


def fixture_sql(args):
    expected = validated_inventory(args.inventory)
    names = [args.old_login, args.migrate_login, args.serving_login]
    if len(set(names)) != 3:
        raise ValueError("the old, migrate and serving logins must be distinct")
    old, migrate, serving = [identifier(name) for name in names]
    raw = os.environ.get(args.admin_dsn_env, "")
    try:
        parsed = urlsplit(raw)
        query = parse_qs(parsed.query)
        host = query.get("host", [parsed.hostname or ""])[-1]
        database = unquote(parsed.path.lstrip("/"))
        if any(key in query for key in ("dbname", "database", "service", "servicefile", "hostaddr", "load_balance_hosts")):
            raise ValueError("administrator DSN cannot override the validated fixture database or host")
    except ValueError:
        raise ValueError("the named administrator DSN does not parse") from None
    if parsed.scheme not in ("postgres", "postgresql") or not database.startswith("cipher_roles_fixture_"):
        raise ValueError("administrator DSN must name a disposable cipher_roles_fixture_ database")
    if host not in ("127.0.0.1", "::1", "localhost") and not host.startswith("/"):
        raise ValueError("administrator DSN must identify an isolated local fixture server")
    # No DSN or password is ever emitted. psql gets connection data through the
    # existing pg-url helper, separately from this credential-free SQL stream.
    sql = ["begin;", "set local standard_conforming_strings=on;", "set local search_path=public;"]
    sql.append("""do $fixture$
declare r record; login_name text;
begin
  if not starts_with(current_database(),'cipher_roles_fixture_') or current_setting('server_version_num')::integer / 10000 <> 18 then
    raise exception 'only isolated disposable PostgreSQL 18 cipher_roles_fixture_ databases are accepted';
  end if;
  if current_user in ('cipher_migrate','cipher_serving') then raise exception 'fixture requires administrator authority'; end if;
  foreach login_name in array array[%s] loop
    if not exists(select from pg_catalog.pg_roles where rolname=login_name and rolcanlogin) then
      raise exception 'fixture login %% must already exist and allow LOGIN',login_name;
    end if;
    if login_name=current_user then raise exception 'fixture administrator must be separate from application logins'; end if;
  end loop;
__CIPHER_FIXED_ROLES__
  -- Strip every inherited, SET ROLE and ADMIN OPTION route before mapping the
  -- three logins. The fixed role itself is never made a member of another role.
  for r in select parent.rolname parent,member.rolname member,grantor.rolname grantor from pg_catalog.pg_auth_members m
    join pg_catalog.pg_roles parent on parent.oid=m.roleid join pg_catalog.pg_roles member on member.oid=m.member
    join pg_catalog.pg_roles grantor on grantor.oid=m.grantor
    where member.rolname=any(array[%s]) loop
    execute format('revoke %%I from %%I granted by %%I cascade',r.parent,r.member,r.grantor);
  end loop;
  -- Ownership of the database and public schema stays with the administrator,
  -- not with either application role or a retained login.
  execute format('alter database %%I owner to %%I',current_database(),current_user);
  execute format('alter schema public owner to %%I',current_user);
end
$fixture$;""" % (",".join(map(literal, names)), ",".join(map(literal, names))))
    sql[-1] = sql[-1].replace("__CIPHER_FIXED_ROLES__", fixed_roles_body(expected))
    for name in names:
        sql.append(f"alter role {identifier(name)} nosuperuser nocreatedb nocreaterole noreplication nobypassrls inherit;")
        sql.append(f"alter role {identifier(name)} reset all;")
    sql.append("""do $fixture_settings$
declare r record;
begin
  for r in select role.rolname from pg_catalog.pg_roles role where role.rolname=any(array[%s]) loop
    execute format('alter role %%I in database %%I reset all',r.rolname,current_database());
  end loop;
end
$fixture_settings$;""" % ",".join(map(literal, names)))
    sql.append("""do $fixture_boundary$
declare r record;
begin
  if exists(select from pg_catalog.pg_parameter_acl p,
    lateral pg_catalog.aclexplode(p.paracl) acl where acl.grantee=0) then
    raise exception 'fixture server has PUBLIC delegated parameter rights';
  end if;
  for r in select distinct a.grantee from pg_catalog.pg_namespace n,
    lateral pg_catalog.aclexplode(coalesce(n.nspacl,pg_catalog.acldefault('n',n.nspowner))) a
    where n.nspname='public' and a.grantee<>n.nspowner loop
    execute format('revoke all on schema public from %%s cascade',
      case when r.grantee=0 then 'public' else quote_ident(pg_catalog.pg_get_userbyid(r.grantee)) end);
  end loop;
  for r in select distinct a.grantee from pg_catalog.pg_database d,
    lateral pg_catalog.aclexplode(coalesce(d.datacl,pg_catalog.acldefault('d',d.datdba))) a
    where d.datname=current_database() and a.grantee<>d.datdba loop
    execute format('revoke all on database %%I from %%s cascade',current_database(),
      case when r.grantee=0 then 'public' else quote_ident(pg_catalog.pg_get_userbyid(r.grantee)) end);
  end loop;
  for r in select p.parname,acl.grantee from pg_catalog.pg_parameter_acl p
    cross join lateral pg_catalog.aclexplode(p.paracl) acl
    where acl.grantee in (select oid from pg_catalog.pg_roles where rolname=any(array[%s,'cipher_migrate','cipher_serving'])) loop
    execute format('revoke all on parameter %%I from %%I cascade',r.parname,pg_catalog.pg_get_userbyid(r.grantee));
  end loop;
end
$fixture_boundary$;
""" % ",".join(map(literal,names)))
    sql.append(administrator_grants_sql(expected, args.migrate_login))
    # Ownership transfer names only application roots from the inventory. Index
    # and row/array ownership follows its parent in PostgreSQL; unknown objects
    # are rejected by the shared complete census before the transaction commits.
    for obj in expected["objects"]:
        kind = obj["kind"]
        sql_kind = {"sequence": "sequence", "function": "function", "procedure": "procedure", "aggregate": "aggregate", "type": "type"}.get(kind, "table")
        target = '"public"."' + obj["name"] + '"'
        if kind in ("function", "procedure", "aggregate"):
            target += "(" + obj.get("arguments", "") + ")"
        sql.append(f"alter {sql_kind} {target} owner to cipher_migrate;")
        # Remove all direct legacy grants, not just those of the three mapped
        # logins. This reads actual ACL entries, never guesses a login name.
        sql.append("""do $fixture_acl$
declare r record;
begin
  for r in select distinct a.grantee from pg_catalog.aclexplode(coalesce(%s,null::aclitem[])) a
    where a.grantee not in (0,(select oid from pg_catalog.pg_roles where rolname='cipher_migrate')) loop
    execute format('revoke all on %s %s from %%I cascade',pg_catalog.pg_get_userbyid(r.grantee));
  end loop;
end
$fixture_acl$;""" % (
            "(select proacl from pg_catalog.pg_proc where oid=" + literal("public." + obj["name"] + "(" + obj.get("arguments", "") + ")") + "::regprocedure)" if kind in ("function", "procedure", "aggregate") else
            "(select typacl from pg_catalog.pg_type where oid=" + literal("public." + obj["name"]) + "::regtype)" if kind == "type" else
            "(select relacl from pg_catalog.pg_class where oid=" + literal("public." + obj["name"]) + "::regclass)",
            "function" if kind == "aggregate" else sql_kind, target))
    sql.extend([
        # The administrator boundary was prepared before ownership transfer:
        # ALTER OWNER itself requires the new owner to have schema CREATE.
        f"grant cipher_serving to {old} with inherit true,set true,admin false;",
        f"grant cipher_serving to {serving} with inherit true,set true,admin false;",
        f"grant cipher_migrate to {migrate} with inherit false,set true,admin false;",
        "set local role cipher_migrate;",
        migration_sql(),
        "reset role;",
        "commit;",
    ])
    return "\n".join(sql) + "\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--write-migration", action="store_true")
    parser.add_argument("--inventory")
    parser.add_argument("--admin-dsn-env")
    parser.add_argument("--old-login")
    parser.add_argument("--migrate-login")
    parser.add_argument("--serving-login")
    args = parser.parse_args()
    if args.write_migration:
        if any((args.inventory,args.admin_dsn_env,args.old_login,args.migrate_login,args.serving_login)):
            parser.error("migration generation accepts no fixture arguments")
        (ROOT / "migrations" / MIGRATION).write_text(migration_sql())
    else:
        if not all((args.inventory,args.admin_dsn_env,args.old_login,args.migrate_login,args.serving_login)):
            parser.error("all five fixture arguments are required")
        sys.stdout.write(fixture_sql(args))


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, TypeError) as error:
        print("cipher roles fixture: " + str(error), file=sys.stderr)
        sys.exit(2)
