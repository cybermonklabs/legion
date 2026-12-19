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
import re
import subprocess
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


def collector_sql():
    """Compose the collector as Go does: the objects query is the catalog query's objects CTE."""
    return "with objects as (\n" + (ROOT / "roles_objects.sql").read_text() + ")\n" + (ROOT / "roles_catalog.sql").read_text()


def migration_sql(names=None):
    policy = source_policy()
    if names:
        selected = [obj for obj in policy["objects"] if obj["name"] in names]
        if len(selected) != len(names) or len(set(names)) != len(names):
            raise ValueError("scoped emission requires distinct known object names")
        policy["objects"] = selected
    policy.pop("transient_objects")
    policy.pop("named_exclusions")
    return (ROOT / "roles_migration.sql").read_text().replace(
        "__CIPHER_RIGHTS_POLICY__", canonical(policy).rstrip("\n"), 1
    ).replace("__CIPHER_RIGHTS_CATALOG__", collector_sql().replace("$1", "schema_name"))


def write_migration(name, names, append):
    """Keep the first identity and each published text in pgmigrate's chain."""
    if not re.fullmatch(r"\d{14}_[a-z0-9_]+\.up\.sql", name):
        raise ValueError("migration name must have a UTC timestamp and a SQL slug")
    path = ROOT / "migrations" / name
    old = path.read_text() if path.exists() else ""
    if old.startswith("-- pgmigrate:non-transactional"):
        raise ValueError("a single-statement concurrent-index file cannot contain grants")
    declarations = re.findall(r"^-- replaces: .+$", old, re.M)
    body = migration_sql(names)
    if append:
        if not old or not names:
            raise ValueError("appended grants require an existing creating file and explicit roots")
        original = old.split("-- BEGIN GENERATED CIPHER RIGHTS\n", 1)[0]
        original = re.sub(r"^-- replaces: .+\n", "", original, flags=re.M)
        body = original.rstrip("\n") + "\n\n-- BEGIN GENERATED CIPHER RIGHTS\n" + body
    candidate = "".join(line + "\n" for line in declarations) + body
    if candidate == old:
        return
    if old:
        declarations.append("-- replaces: " + name + " sha256:" + hashlib.sha256(old.encode()).hexdigest())
    path.write_text("".join(line + "\n" for line in declarations) + body)


def write_history_fixtures():
    """Export only pinned, checksum-verified inputs for historical setup tests."""
    pins = {
        MIGRATION: ("d9ec2745424ca5b2ebe2a9067fbbdc9e0087cfd1", "a874aa41e0556f770d2e2abc71a29d5e9454bf8a79d2813005977d7685c7a62a"),
        "20261206180444_audit_expansion.up.sql": ("7d65556d54c561abb6aa53b3b7cfc057e2377127", "ec042acb7a9dbcf7eeebb99f28dc09ef27f0fc96533017e826bb5916dfa49531"),
        "20261206180445_audit_at_id.up.sql": ("7d65556d54c561abb6aa53b3b7cfc057e2377127", "0ee62637fda6818d2bc1b35de672da07133f642e080906ee9db9f04c227403f0"),
        "20261206180446_audit_generation_xact.up.sql": ("7d65556d54c561abb6aa53b3b7cfc057e2377127", "1bdf1b87efddd4b6a3e44146e9208ff8402d327a113e62e3aa30f5ab0d4e0f7a"),
        "20261206180447_audit_generation_legacy.up.sql": ("7d65556d54c561abb6aa53b3b7cfc057e2377127", "5bd26a5d81d1f77fc06f058eb5c545316e41ab7a626b5251302101d09d1c5555"),
        "20261206230535_audit_projection_spans.up.sql": ("7d65556d54c561abb6aa53b3b7cfc057e2377127", "b0d4edef46cfe58bd17b644218b2fe77dd97ad937813790e570991f4035707ba"),
        "pre_nested/20261206180444_audit_expansion.up.sql": ("9af74da154c6aa1ea1d58007ea029650149e494f", "f5f6d9529fd2854c6c5b57689475420108b2814eac2f484ec11b27d247a215f5"),
        "pre_nested/20261206230535_audit_projection_spans.up.sql": ("9af74da154c6aa1ea1d58007ea029650149e494f", "382a0d805470114c9dc7352523d1b6d20d22ae59ffd54628216a32f9fd05ca40"),
        "pre_nested/20261208034000_database_rights.up.sql": ("9af74da154c6aa1ea1d58007ea029650149e494f", "6e4a39e6c4ea68cbf3d454f67a72cb5e46ecd226b4d38510f27d2e55a539cf64"),
        "pre_nested/20261211084614_database_rights_repair.up.sql": ("9af74da154c6aa1ea1d58007ea029650149e494f", "de488abe4cf10926aab1ac2e6ab653d66cc85357a95f91a82eb6879c201f8dda"),
        "nested/20261206180444_audit_expansion.up.sql": ("a40746ebd66f2263ff0bac75eb40c86e18b5763c", "6ed8782dae608fad83f7e138791c4ea0cb946a331998509bcb459642b60177fe"),
        "nested/20261206230535_audit_projection_spans.up.sql": ("a40746ebd66f2263ff0bac75eb40c86e18b5763c", "e3536c9a2ec01acdc0fc7692733af1a5467a939c3dab2f38cc78d8435fd37d44"),
        "nested/20261208034000_database_rights.up.sql": ("a40746ebd66f2263ff0bac75eb40c86e18b5763c", "74b5f2119ffda652617beed719b5d95df5df49cec7bf1821af82046637a733d8"),
        "nested/20261211084614_database_rights_repair.up.sql": ("a40746ebd66f2263ff0bac75eb40c86e18b5763c", "562da9f05ac27fb3bbf8d24a45e2056435cc90199f4e83d804e901e1400a432e"),
    }
    destination = ROOT / "testdata" / "rights_history"
    destination.mkdir(exist_ok=True)
    for name, (revision, checksum) in pins.items():
        data = subprocess.run(["git", "show", revision + ":packages/envoy/internal/cipher/store/migrations/" + Path(name).name],
                              cwd=ROOT, check=True, capture_output=True).stdout
        if hashlib.sha256(data).hexdigest() != checksum:
            raise ValueError("pinned historical bytes do not match " + name)
        target = destination / name
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(data)


def audit_form_sql():
    """Reuse the scoped writer's catalog-backed application-form selection."""
    text = (ROOT / "roles_migration.sql").read_text()
    return text.split("  -- BEGIN CIPHER AUDIT FORM\n", 1)[1].split("  -- END CIPHER AUDIT FORM\n", 1)[0]


def audit_form_declarations():
    return """  catalog_snapshot jsonb;
  scoped_objects jsonb;
  form jsonb;
  root jsonb;
  root_rights jsonb;
  object jsonb;
  expected_triggers jsonb;
  partition_count integer;
  history_count integer;
  month_count integer;
  default_count integer;
"""


def census_sql():
    """Validate the fixture with the current policy and the production collector."""
    policy = canonical(source_policy()).rstrip("\n")
    collector = collector_sql().replace("$1", "schema_name")
    return """
do $fixture_census$
declare
  policy constant jsonb := $policy$__POLICY__$policy$;
  schema_name text := 'public';
__AUDIT_DECLARATIONS__
  application jsonb;
  catalog jsonb;
  roots jsonb;
  actual jsonb;
  group_entry jsonb;
  wanted jsonb;
  present integer;
  columns text[];
  definition text;
begin
  select coalesce(jsonb_agg(o),'[]'::jsonb) into application from (__CATALOG__) objects(o);
  catalog_snapshot := application;
__AUDIT_FORM__
  roots := scoped_objects;
  for group_entry in select value from jsonb_array_elements(policy->'deployment_metadata') where value->>'schema'='__SCHEMA__' loop
    roots := roots || (group_entry->'objects');
  end loop;
  for actual in select value from jsonb_array_elements(application) loop
    if actual->>'extension'<>'' then
      if not (actual->>'extension_safe')::boolean or (actual->>'security_definer')::boolean
        or not exists(select from jsonb_array_elements(policy->'named_exclusions') e
          where e->>'extension'=actual->>'extension'
            and e->>'kind'=case when actual->>'kind'='array_type' then 'type' else actual->>'kind' end
            and e->'identities' ? (actual->>'identity')) then
        raise exception 'cipher rights: unknown extension member %',actual->>'identity';
      end if;
    elsif actual->>'parent'='' then
      if not exists(select from jsonb_array_elements(roots) o where o->>'name'=actual->>'name'
        and o->>'kind'=actual->>'kind' and coalesce(o->>'arguments','')=actual->>'arguments') then
        raise exception 'cipher rights: unknown application object %',actual->>'identity';
      end if;
    elsif (actual->>'kind' not in ('index','toast','row_type','array_type') and not exists(
      select from jsonb_array_elements(scoped_objects) o where o->>'name'=actual->>'name'
        and o->>'kind'=actual->>'kind' and actual->>'parent'=form->>'root'))
      or not exists(select from jsonb_array_elements(application) parent where parent->>'name'=actual->>'parent') then
      raise exception 'cipher rights: orphan dependent %',actual->>'identity';
    end if;
    if actual->>'extension'='' and actual->>'owner'<>policy->>'migration_role' then
      raise exception 'cipher rights: unsafe owner %',actual->>'identity';
    end if;
    if actual->>'extension'='' then
      select value into wanted from jsonb_array_elements(scoped_objects)
        where value->>'name'=actual->>'name' and value->>'kind'=actual->>'kind'
          and coalesce(value->>'arguments','')=actual->>'arguments';
      if wanted ? 'routine' then
        if actual->'routine' is distinct from replace((wanted->'routine')::text,'__SCHEMA__',schema_name)::jsonb then
          raise exception 'cipher rights: unsafe helper definition %',actual->>'identity';
        end if;
      elsif (actual->>'security_definer')::boolean then
        raise exception 'cipher rights: unallowlisted SECURITY DEFINER %',actual->>'identity';
      end if;
      if not exists(select from jsonb_array_elements(roots) o where o->>'name'=actual->>'name' and o ? 'acl') then
        if (actual->>'kind'='array_type' and jsonb_array_length(actual->'raw_acl')<>0)
          or exists(select from jsonb_array_elements(actual->'acl') a where a->>'role'<>policy->>'migration_role'
            and (a->>'role'<>policy->>'serving_role' or (a->>'grant_option')::boolean
              or not coalesce(wanted->'serving' ? (a->>'privilege'),false)))
          or exists(select from jsonb_array_elements_text(coalesce(wanted->'serving','[]'::jsonb)) p(privilege)
            where not exists(select from jsonb_array_elements(actual->'acl') a
              where a->>'role'=policy->>'serving_role' and a->>'privilege'=p.privilege)) then
          raise exception 'cipher rights: unsafe application ACL %',actual->>'identity';
        end if;
      end if;
    end if;
  end loop;
  for wanted in select value from jsonb_array_elements(scoped_objects) loop
    if not exists(select from jsonb_array_elements(application) a where a->>'name'=wanted->>'name'
      and a->>'kind'=wanted->>'kind' and a->>'arguments'=coalesce(wanted->>'arguments','')) then
      raise exception 'cipher rights: missing application object %',wanted->>'name';
    end if;
  end loop;
  for group_entry in select value from jsonb_array_elements(policy->'deployment_metadata') loop
    schema_name := replace(group_entry->>'schema','__SCHEMA__','public');
    if not exists(select from pg_catalog.pg_namespace where nspname=schema_name) then continue; end if;
    if schema_name='public' then
      catalog := application;
    else
      select coalesce(jsonb_agg(o),'[]'::jsonb) into catalog from (__CATALOG__) objects(o);
    end if;
    select count(*) into present from jsonb_array_elements(group_entry->'objects') expected
      where exists(select from jsonb_array_elements(catalog) o where o->>'parent'='' and o->>'name'=expected->>'name');
    if present=0 and group_entry->>'presence'='optional_complete_group' then
      if exists(select from pg_catalog.pg_namespace n,lateral pg_catalog.aclexplode(n.nspacl) a
        join pg_catalog.pg_roles r on r.oid=a.grantee
        where n.nspname=schema_name and group_entry->'schema_acl' ? r.rolname) then
        raise exception 'cipher rights: metadata schema grant requires the complete projection group';
      end if;
      continue;
    end if;
    if present<>jsonb_array_length(group_entry->'objects') then
      raise exception 'cipher rights: incomplete deployment metadata in schema %',schema_name;
    end if;
    if group_entry->>'schema_owner'<>'administrator' and not exists(
      select from pg_catalog.pg_namespace where nspname=schema_name and pg_catalog.pg_get_userbyid(nspowner)=group_entry->>'schema_owner') then
      raise exception 'cipher rights: unsafe metadata schema owner %',schema_name;
    end if;
    if schema_name<>'public' and exists(select from pg_catalog.pg_namespace n,
      lateral pg_catalog.aclexplode(coalesce(n.nspacl,pg_catalog.acldefault('n',n.nspowner))) a
      where n.nspname=schema_name and a.grantee<>n.nspowner and (a.grantee=0 or a.is_grantable or not exists(
        select from jsonb_each(group_entry->'schema_acl') expected(role,rights) join pg_catalog.pg_roles r on r.rolname=expected.role
        where r.oid=a.grantee and expected.rights ? a.privilege_type))) then
      raise exception 'cipher rights: unsafe metadata schema ACL %',schema_name;
    end if;
    for wanted in select value from jsonb_array_elements(group_entry->'objects') loop
      select value into strict actual from jsonb_array_elements(catalog)
        where value->>'name'=wanted->>'name' and value->>'parent'='';
      if actual->>'kind'<>wanted->>'kind' or actual->>'owner'<>wanted->>'owner' or actual->>'extension'<>'' then
        raise exception 'cipher rights: unsafe deployment metadata %',actual->>'identity';
      end if;
      if exists(select from jsonb_array_elements(actual->'acl') a where a->>'role'<>wanted->>'owner'
          and ((a->>'grant_option')::boolean or not coalesce(wanted->'acl'->(a->>'role') ? (a->>'privilege'),false)))
        or exists(select from jsonb_each(wanted->'acl') expected(role,rights),lateral jsonb_array_elements_text(expected.rights) p(privilege)
          where not exists(select from jsonb_array_elements(actual->'acl') a where a->>'role'=expected.role and a->>'privilege'=p.privilege)) then
        raise exception 'cipher rights: unsafe metadata ACL %',actual->>'identity';
      end if;
      if wanted ? 'columns' then
        select (select array_agg(a.attname||':'||pg_catalog.format_type(a.atttypid,a.atttypmod) order by a.attnum)
          from pg_catalog.pg_attribute a where a.attrelid=c.oid and a.attnum>0 and not a.attisdropped),
          pg_catalog.pg_get_viewdef(c.oid,false) into columns,definition
          from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid=c.relnamespace
          where n.nspname=schema_name and c.relname=wanted->>'name';
        if to_jsonb(columns)<>wanted->'columns' or replace(trim(regexp_replace(definition,'\\s+',' ','g')),'FROM '||schema_name||'.','FROM ')<>wanted->>'definition' then
          raise exception 'cipher rights: unsafe metadata projection %',actual->>'identity';
        end if;
      end if;
    end loop;
    if schema_name<>'public' then
      for actual in select value from jsonb_array_elements(catalog) loop
        if actual->>'owner'<>policy->>'migration_role' or actual->>'extension'<>'' or
          (actual->>'parent'='' and not exists(select from jsonb_array_elements(group_entry->'objects') o
            where o->>'name'=actual->>'name' and o->>'kind'=actual->>'kind')) or
          (actual->>'parent'<>'' and (actual->>'kind' not in ('index','toast','row_type','array_type') or not exists(
            select from jsonb_array_elements(catalog) p where p->>'name'=actual->>'parent'))) then
          raise exception 'cipher rights: unknown deployment metadata %',actual->>'identity';
        end if;
      end loop;
    end if;
  end loop;
end
$fixture_census$;
""".replace("__POLICY__", policy).replace("__CATALOG__", collector).replace(
        "__AUDIT_DECLARATIONS__", audit_form_declarations()).replace("__AUDIT_FORM__", audit_form_sql())


def inventory():
    policy = source_policy()
    digest = hashlib.sha256()
    for path in sorted((ROOT / "migrations").rglob("*")):
        if path.is_file():
            data = path.read_bytes()
            digest.update(f"{path.relative_to(ROOT).as_posix()}\0{len(data)}\0".encode())
            digest.update(data)
    policy["migration_set_digest"] = digest.hexdigest()
    for objects in (policy["objects"], policy["transient_objects"], policy["partitioned_audit"]["objects"]):
        for obj in objects:
            obj["owner"] = policy["migration_role"]
            obj["public"] = []
            obj["compatibility"] = list(obj["serving"])
            obj["migration"] = ["OWNER"]
            obj["identity"] = policy["source_schema"] + "." + obj["name"]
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
    # The same form selector names every transfer. Unknown application objects
    # are refused by the complete census before this transaction can commit.
    sql.append("""
do $fixture_owners$
declare
  policy constant jsonb := $policy$__POLICY__$policy$;
  schema_name text := 'public';
__AUDIT_DECLARATIONS__
  actual jsonb;
  sql_kind text;
  qualified text;
  grantee text;
begin
  select coalesce(jsonb_agg(o),'[]'::jsonb) into catalog_snapshot from (__CATALOG__) objects(o);
__AUDIT_FORM__
  for object in select value from jsonb_array_elements(scoped_objects) loop
    sql_kind := case object->>'kind' when 'sequence' then 'sequence' when 'type' then 'type'
      when 'function' then 'function' when 'procedure' then 'procedure' when 'aggregate' then 'aggregate' else 'table' end;
    qualified := format('%I.%I',schema_name,object->>'name');
    if sql_kind in ('function','procedure','aggregate') then qualified := qualified||'('||coalesce(object->>'arguments','')||')'; end if;
    execute format('alter %s %s owner to %I',sql_kind,qualified,policy->>'migration_role');
    if sql_kind='aggregate' then sql_kind := 'function'; end if;
    select value into strict actual from jsonb_array_elements(catalog_snapshot) a
      where a->>'name'=object->>'name' and a->>'kind'=object->>'kind'
        and a->>'arguments'=coalesce(object->>'arguments','');
    for grantee in select distinct a->>'role' from jsonb_array_elements(actual->'acl') a
      where a->>'role' not in ('PUBLIC',policy->>'migration_role')
    loop
      execute format('revoke all on %s %s from %I cascade',sql_kind,qualified,grantee);
    end loop;
  end loop;
end
$fixture_owners$;
""".replace("__POLICY__", canonical(source_policy()).rstrip("\n")).replace(
        "__CATALOG__", collector_sql().replace("$1", "schema_name")).replace(
        "__AUDIT_DECLARATIONS__", audit_form_declarations()).replace("__AUDIT_FORM__", audit_form_sql()))
    sql.extend([
        # The administrator boundary was prepared before ownership transfer:
        # ALTER OWNER itself requires the new owner to have schema CREATE.
        f"grant cipher_serving to {old} with inherit true,set true,admin false;",
        f"grant cipher_serving to {serving} with inherit true,set true,admin false;",
        f"grant cipher_migrate to {migrate} with inherit false,set true,admin false;",
        "set local role cipher_migrate;",
        migration_sql(),
        census_sql(),
        "reset role;",
        "commit;",
    ])
    return "\n".join(sql) + "\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--write-migration", action="store_true")
    parser.add_argument("--write-history-fixtures", action="store_true")
    parser.add_argument("--fixed-roles-sql", action="store_true")
    parser.add_argument("--migration-name", default=MIGRATION)
    parser.add_argument("--objects", help="comma-separated current-policy roots for this snapshot")
    parser.add_argument("--append-scoped", action="store_true")
    parser.add_argument("--inventory")
    parser.add_argument("--admin-dsn-env")
    parser.add_argument("--old-login")
    parser.add_argument("--migrate-login")
    parser.add_argument("--serving-login")
    args = parser.parse_args()
    if args.write_history_fixtures:
        if args.write_migration or any((args.inventory, args.admin_dsn_env, args.old_login, args.migrate_login, args.serving_login, args.objects, args.append_scoped)):
            parser.error("historical fixture generation accepts no other mode arguments")
        write_history_fixtures()
    elif args.fixed_roles_sql:
        if args.write_migration or any((args.inventory, args.admin_dsn_env, args.old_login, args.migrate_login, args.serving_login, args.objects, args.append_scoped)):
            parser.error("fixed-role generation accepts no other mode arguments")
        sys.stdout.write("do $fixed_roles$ declare login_name text; begin\n" + fixed_roles_body(source_policy()) + "end $fixed_roles$;\n")
    elif args.write_migration:
        if any((args.inventory,args.admin_dsn_env,args.old_login,args.migrate_login,args.serving_login)):
            parser.error("migration generation accepts no fixture arguments")
        write_migration(args.migration_name, args.objects.split(",") if args.objects else None, args.append_scoped)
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
