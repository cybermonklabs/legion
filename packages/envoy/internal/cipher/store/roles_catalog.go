package store

import _ "embed"

// One collector supplies the current-policy guard, scoped SQL and fixture writer.
// Unsupported object kinds remain in the result and fail classification.
// Relation facts include real inheritance edges and refusal-trigger contracts;
// partition identities never come from a name pattern.
//
//go:embed roles_objects.sql
var databaseRightsObjects string

//go:embed roles_catalog.sql
var databaseRightsCatalogQuery string

// Each caller reads the objects query as the objects CTE, so the SQL file stays
// one complete statement.
var databaseRightsObjectsCTE = "with objects as (\n" + databaseRightsObjects + ")\n"

var databaseRightsCatalog = databaseRightsObjectsCTE + databaseRightsCatalogQuery

// Fixed-role safety applies before any write. Defaults and ordinary column grants
// are final-policy checks because pending snapshots may need to repair them.
// A converted audit form already requires its exact column/table ACLs at opening.
// A missing schema-scoped default explodes NULL, which yields no rows:
// aclexplode rejects the zero-dimensional '{}' array literal (SQLSTATE 22023).
const databaseRightsBoundary = `
with ns as (select oid from pg_catalog.pg_namespace where nspname=$1), roles as (
 select * from pg_catalog.pg_roles where rolname in ($4,$5)
), defaults as (
 select value->>'scope' scope,
  case value->>'kind' when 'function' then 'f' when 'table' then 'r' when 'sequence' then 'S' when 'type' then 'T' end::"char" kind,
  value policy from jsonb_array_elements($3::jsonb)
), problems as (
 select 'both fixed NOLOGIN roles must exist with safe attributes and no memberships' problem
 where (select count(*) from roles)<>2 or exists(select from roles where rolcanlogin or rolsuper or rolcreatedb or rolcreaterole or rolreplication or rolbypassrls)
   or exists(select from pg_catalog.pg_auth_members m join roles r on r.oid=m.member)
 union all
 select 'unsafe default ACL for migration role' from pg_catalog.pg_default_acl d
 cross join lateral pg_catalog.aclexplode(d.defaclacl) a
 where $2::boolean and d.defaclrole=(select oid from roles where rolname=$4)
  and d.defaclnamespace in (0,(select oid from ns)) and a.grantee<>d.defaclrole
 union all
 select 'missing restrictive '||e.scope||' default for kind '||e.kind::text
 from defaults e join roles r on r.rolname=$4
 cross join lateral pg_catalog.aclexplode(coalesce((select defaclacl from pg_catalog.pg_default_acl
   where defaclrole=r.oid and defaclnamespace=case when e.scope='global' then 0 else (select oid from ns) end
    and defaclobjtype=e.kind),case when e.scope='global' then pg_catalog.acldefault(e.kind,r.oid) end)) a
 where $2::boolean and a.grantee<>r.oid
 union all
 select 'column ACL on '||$1||'.'||c.relname||'.'||a.attname from pg_catalog.pg_attribute a
 join pg_catalog.pg_class c on c.oid=a.attrelid join ns on ns.oid=c.relnamespace
 where $2::boolean and a.attacl is not null and exists(select from pg_catalog.aclexplode(a.attacl) acl where acl.grantee<>c.relowner)
)
select coalesce(string_agg(distinct problem,'; ' order by problem),'') from problems`
