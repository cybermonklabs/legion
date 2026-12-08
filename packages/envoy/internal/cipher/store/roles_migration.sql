-- Generated from roles_policy.json by roles_generate.py; do not edit the generated migration.
-- The migration-set digest is deliberately absent: a migration cannot hash itself.
do $cipher_rights$
declare
  policy constant jsonb := $cipher_policy$__CIPHER_RIGHTS_POLICY__$cipher_policy$::jsonb;
  schema_name text := current_schema();
  schema_oid oid;
  object jsonb;
  found_oid oid;
  qualified text;
  sql_kind text;
  grants text;
  entry record;
  acl_entry record;
  default_kind text;
  default_scope text;
begin
  if schema_name not in ('public', 'broker_test') then
    raise exception 'cipher rights: unsupported schema binding %', schema_name;
  end if;
  if current_user <> policy->>'migration_role' then
    raise exception 'cipher migration bootstrap required: current role must be cipher_migrate';
  end if;
  for entry in select value from jsonb_array_elements(policy->'roles') loop
    if not exists (select from pg_catalog.pg_roles where rolname=entry.value->>'name'
      and not rolcanlogin and not rolsuper and not rolcreatedb and not rolcreaterole and not rolreplication and not rolbypassrls)
      or exists (select from pg_catalog.pg_auth_members m join pg_catalog.pg_roles r on r.oid=m.member where r.rolname=entry.value->>'name') then
      raise exception 'cipher migration bootstrap required: fixed NOLOGIN role % has missing or unsafe attributes/memberships', entry.value->>'name';
    end if;
  end loop;
  select oid into strict schema_oid from pg_catalog.pg_namespace where nspname=schema_name;
  if not pg_catalog.has_schema_privilege('cipher_migrate',schema_oid,'USAGE')
    or not pg_catalog.has_schema_privilege('cipher_migrate',schema_oid,'CREATE')
    or not pg_catalog.has_schema_privilege('cipher_serving',schema_oid,'USAGE')
    or pg_catalog.has_schema_privilege('cipher_serving',schema_oid,'CREATE')
    or exists (select from pg_catalog.pg_namespace n, lateral pg_catalog.aclexplode(coalesce(n.nspacl,pg_catalog.acldefault('n',n.nspowner))) a
      where n.oid=schema_oid and a.grantee=0)
    or exists (select from pg_catalog.pg_namespace n join pg_catalog.pg_roles r on r.oid=n.nspowner
      where n.oid=schema_oid and r.rolname in ('cipher_migrate','cipher_serving')) then
    raise exception 'cipher migration bootstrap required: schema % requires administrator ACL preparation (PUBLIC none, migration USAGE/CREATE, serving USAGE only)', schema_name;
  end if;
  if exists(select from pg_catalog.pg_database d where d.datname=current_database()
    and (d.datdba in (select oid from pg_catalog.pg_roles where rolname in ('cipher_migrate','cipher_serving'))
      or exists(select from pg_catalog.aclexplode(coalesce(d.datacl,pg_catalog.acldefault('d',d.datdba))) a where a.grantee=0)))
    or not pg_catalog.has_database_privilege('cipher_migrate',current_database(),'CONNECT')
    or not pg_catalog.has_database_privilege('cipher_serving',current_database(),'CONNECT')
    or pg_catalog.has_database_privilege('cipher_migrate',current_database(),'CREATE,TEMPORARY')
    or pg_catalog.has_database_privilege('cipher_serving',current_database(),'CREATE,TEMPORARY') then
    raise exception 'cipher migration bootstrap required: database requires administrator ownership and exact CONNECT-only application rights';
  end if;
  if exists(select from pg_catalog.pg_namespace n,
    lateral pg_catalog.aclexplode(coalesce(n.nspacl,pg_catalog.acldefault('n',n.nspowner))) a
    where n.oid=schema_oid and a.grantee<>n.nspowner and (a.is_grantable or not (
      (a.grantee=(select oid from pg_catalog.pg_roles where rolname='cipher_migrate') and a.privilege_type in ('USAGE','CREATE'))
      or (a.grantee=(select oid from pg_catalog.pg_roles where rolname='cipher_serving') and a.privilege_type='USAGE')))) then
    raise exception 'cipher migration bootstrap required: schema % has an unexpected non-owner ACL',schema_name;
  end if;
  if exists(select from pg_catalog.pg_parameter_acl p, lateral pg_catalog.aclexplode(p.paracl) a
    where a.grantee=0 or a.grantee in(select oid from pg_catalog.pg_roles where rolname in ('cipher_migrate','cipher_serving'))) then
    raise exception 'cipher migration bootstrap required: PUBLIC or an application role has delegated parameter privileges';
  end if;
  -- Extension membership is never inferred from a prefix. This policy names no
  -- extension members in the application schema; adding one requires its exact
  -- qualified identity and pg_depend extension dependency in the policy.
  for entry in
    select pg_catalog.pg_describe_object(d.classid,d.objid,0) identity
    from pg_catalog.pg_depend d
    where d.deptype='e' and d.refclassid='pg_catalog.pg_extension'::regclass
      and ((d.classid='pg_catalog.pg_class'::regclass and exists(select from pg_catalog.pg_class c where c.oid=d.objid and c.relnamespace=schema_oid))
        or (d.classid='pg_catalog.pg_proc'::regclass and exists(select from pg_catalog.pg_proc p where p.oid=d.objid and p.pronamespace=schema_oid))
        or (d.classid='pg_catalog.pg_type'::regclass and exists(select from pg_catalog.pg_type t where t.oid=d.objid and t.typnamespace=schema_oid)))
  loop
    raise exception 'cipher rights: unknown extension member %; an exact named exclusion is required', entry.identity;
  end loop;
  -- Complete relation, routine and type census precedes every ACL write.
  for entry in select c.* from pg_catalog.pg_class c where c.relnamespace=schema_oid loop
    if entry.relkind in ('i','I') then
      if not exists (select from pg_catalog.pg_index i join pg_catalog.pg_class parent on parent.oid=i.indrelid
        where i.indexrelid=entry.oid and parent.relnamespace=schema_oid
          and exists(select from jsonb_array_elements(policy->'objects') o where o->>'name'=parent.relname and o->>'kind' in ('table','partitioned_table','materialized_view'))
          and (exists(select from pg_catalog.pg_depend d where d.classid='pg_catalog.pg_class'::regclass and d.objid=entry.oid
            and d.refclassid='pg_catalog.pg_class'::regclass and d.refobjid=parent.oid)
            or exists(select from pg_catalog.pg_constraint con join pg_catalog.pg_depend d
              on d.refclassid='pg_catalog.pg_constraint'::regclass and d.refobjid=con.oid
              where con.conrelid=parent.oid and con.conindid=entry.oid
                and d.classid='pg_catalog.pg_class'::regclass and d.objid=entry.oid and d.deptype='i'))) then
        raise exception 'cipher rights: unknown dependent index %.%', schema_name,entry.relname;
      end if;
    elsif not exists(select from jsonb_array_elements(policy->'objects') o
      where o->>'name'=entry.relname and o->>'kind'=case entry.relkind when 'r' then 'table' when 'p' then 'partitioned_table'
        when 'v' then 'view' when 'm' then 'materialized_view' when 'S' then 'sequence' when 'f' then 'foreign_table' else 'unknown' end) then
      raise exception 'cipher rights: unknown application relation %.% (kind %)',schema_name,entry.relname,entry.relkind;
    end if;
    if pg_catalog.pg_get_userbyid(entry.relowner)<>'cipher_migrate' then
      raise exception 'cipher migration bootstrap required: %.% owner must be cipher_migrate',schema_name,entry.relname;
    end if;
  end loop;
  for entry in select dependent.relname,dependent.relowner from pg_catalog.pg_class parent
    join pg_catalog.pg_class toast on toast.oid=parent.reltoastrelid
    join pg_catalog.pg_class dependent on dependent.oid=toast.oid or dependent.oid in (
      select i.indexrelid from pg_catalog.pg_index i where i.indrelid=toast.oid)
    where parent.relnamespace=schema_oid
  loop
    if pg_catalog.pg_get_userbyid(entry.relowner)<>'cipher_migrate' then
      raise exception 'cipher migration bootstrap required: dependent pg_toast.% owner must be cipher_migrate',entry.relname;
    end if;
  end loop;
  for entry in select p.*, pg_catalog.oidvectortypes(p.proargtypes) args from pg_catalog.pg_proc p where p.pronamespace=schema_oid loop
    if not exists(select from jsonb_array_elements(policy->'objects') o where o->>'name'=entry.proname
      and coalesce(o->>'arguments','')=entry.args and o->>'kind'=case entry.prokind when 'p' then 'procedure' when 'a' then 'aggregate' else 'function' end) then
      raise exception 'cipher rights: unknown application routine %.%(%)',schema_name,entry.proname,entry.args;
    end if;
    if pg_catalog.pg_get_userbyid(entry.proowner)<>'cipher_migrate' then
      raise exception 'cipher migration bootstrap required: %.%(%) owner must be cipher_migrate',schema_name,entry.proname,entry.args;
    end if;
    if entry.prosecdef then
      raise exception 'cipher rights: SECURITY DEFINER routine %.%(%) is not allowlisted',schema_name,entry.proname,entry.args;
    end if;
  end loop;
  for entry in select t.* from pg_catalog.pg_type t where t.typnamespace=schema_oid loop
    if not (exists(select from pg_catalog.pg_class c where c.oid=entry.typrelid and c.relnamespace=schema_oid
        and exists(select from pg_catalog.pg_depend d where d.classid='pg_catalog.pg_type'::regclass and d.objid=entry.oid
          and d.refclassid='pg_catalog.pg_class'::regclass and d.refobjid=c.oid and d.deptype='i'))
      or exists(select from pg_catalog.pg_type element where element.oid=entry.typelem and element.typarray=entry.oid and element.typnamespace=schema_oid
        and exists(select from pg_catalog.pg_depend d where d.classid='pg_catalog.pg_type'::regclass and d.objid=entry.oid
          and d.refclassid='pg_catalog.pg_type'::regclass and d.refobjid=element.oid and d.deptype in ('i','a')))
      or exists(select from jsonb_array_elements(policy->'objects') o where o->>'name'=entry.typname and o->>'kind'='type')) then
      raise exception 'cipher rights: unknown application type %.%',schema_name,entry.typname;
    end if;
    if pg_catalog.pg_get_userbyid(entry.typowner)<>'cipher_migrate' then
      raise exception 'cipher migration bootstrap required: %.% owner must be cipher_migrate',schema_name,entry.typname;
    end if;
  end loop;
  for entry in
    select 'pg_catalog.pg_operator'::regclass classid,oid from pg_catalog.pg_operator where oprnamespace=schema_oid
    union all select 'pg_catalog.pg_opclass'::regclass,oid from pg_catalog.pg_opclass where opcnamespace=schema_oid
    union all select 'pg_catalog.pg_opfamily'::regclass,oid from pg_catalog.pg_opfamily where opfnamespace=schema_oid
    union all select 'pg_catalog.pg_collation'::regclass,oid from pg_catalog.pg_collation where collnamespace=schema_oid
    union all select 'pg_catalog.pg_conversion'::regclass,oid from pg_catalog.pg_conversion where connamespace=schema_oid
    union all select 'pg_catalog.pg_ts_config'::regclass,oid from pg_catalog.pg_ts_config where cfgnamespace=schema_oid
    union all select 'pg_catalog.pg_ts_dict'::regclass,oid from pg_catalog.pg_ts_dict where dictnamespace=schema_oid
    union all select 'pg_catalog.pg_statistic_ext'::regclass,oid from pg_catalog.pg_statistic_ext where stxnamespace=schema_oid
    union select 'pg_catalog.pg_cast'::regclass,c.oid from pg_catalog.pg_cast c
      join pg_catalog.pg_depend d on d.classid='pg_catalog.pg_cast'::regclass and d.objid=c.oid
      where (d.refclassid='pg_catalog.pg_type'::regclass and exists(select from pg_catalog.pg_type t where t.oid=d.refobjid and t.typnamespace=schema_oid))
        or (d.refclassid='pg_catalog.pg_proc'::regclass and exists(select from pg_catalog.pg_proc p where p.oid=d.refobjid and p.pronamespace=schema_oid))
  loop
    raise exception 'cipher rights: unknown application object %',pg_catalog.pg_describe_object(entry.classid,entry.oid,0);
  end loop;
  for object in select value from jsonb_array_elements(policy->'objects') loop
    qualified := format('%I.%I',schema_name,object->>'name');
    found_oid := null;
    if object->>'kind' in ('function','procedure','aggregate') then
      qualified := qualified || '(' || (object->>'arguments') || ')';
      select p.oid into found_oid from pg_catalog.pg_proc p where p.pronamespace=schema_oid and p.proname=object->>'name'
        and pg_catalog.oidvectortypes(p.proargtypes)=object->>'arguments';
    elsif object->>'kind'='type' then
      select t.oid into found_oid from pg_catalog.pg_type t where t.typnamespace=schema_oid and t.typname=object->>'name';
    else
      select c.oid into found_oid from pg_catalog.pg_class c where c.relnamespace=schema_oid and c.relname=object->>'name';
    end if;
    if found_oid is null then raise exception 'cipher rights: missing application object %',qualified; end if;
  end loop;
  -- Global defaults matter: an IN SCHEMA revoke alone cannot undo PUBLIC's
  -- built-in global function EXECUTE or type USAGE default.
  for entry in select d.defaclnamespace,d.defaclobjtype,a.grantee
    from pg_catalog.pg_default_acl d cross join lateral pg_catalog.aclexplode(d.defaclacl) a
    where d.defaclrole=(select oid from pg_catalog.pg_roles where rolname='cipher_migrate')
      and d.defaclnamespace in (0,schema_oid) and a.grantee not in (0,d.defaclrole)
  loop
    default_kind := case entry.defaclobjtype when 'r' then 'tables' when 'S' then 'sequences' when 'f' then 'functions' when 'T' then 'types' when 'n' then 'schemas' end;
    if default_kind is null then raise exception 'cipher rights: unknown default ACL kind %',entry.defaclobjtype; end if;
    default_scope := case when entry.defaclnamespace=0 then '' else format(' in schema %I',schema_name) end;
    execute format('alter default privileges for role cipher_migrate%s revoke all on %s from %I',default_scope,default_kind,pg_catalog.pg_get_userbyid(entry.grantee));
  end loop;
  for entry in select value from jsonb_array_elements(policy->'defaults') loop
    default_kind := case entry.value->>'kind' when 'function' then 'functions' when 'sequence' then 'sequences' when 'type' then 'types' else 'tables' end;
    default_scope := case when entry.value->>'scope'='global' then '' else format(' in schema %I',schema_name) end;
    execute format('alter default privileges for role cipher_migrate%s revoke all on %s from public, cipher_serving',default_scope,default_kind);
  end loop;
  for object in select value from jsonb_array_elements(policy->'objects') loop
    qualified := format('%I.%I',schema_name,object->>'name');
    sql_kind := case object->>'kind' when 'sequence' then 'sequence' when 'function' then 'function' when 'procedure' then 'procedure' when 'aggregate' then 'function' when 'type' then 'type' else 'table' end;
    if sql_kind in ('function','procedure') then qualified := qualified || '(' || (object->>'arguments') || ')'; end if;
    for acl_entry in
      select distinct a.grantee from (
        select p.proacl acl from pg_catalog.pg_proc p where p.oid=case when sql_kind in ('function','procedure') then qualified::regprocedure end
        union all
        select c.relacl from pg_catalog.pg_class c where c.oid=case when sql_kind in ('table','sequence') then to_regclass(qualified) end
        union all
        select t.typacl from pg_catalog.pg_type t where t.oid=case when sql_kind='type' then to_regtype(qualified) end
      ) acl cross join lateral pg_catalog.aclexplode(acl.acl) a
      where a.grantee not in (0,(select oid from pg_catalog.pg_roles where rolname='cipher_migrate'))
    loop
      execute format('revoke all on %s %s from %I cascade',sql_kind,qualified,pg_catalog.pg_get_userbyid(acl_entry.grantee));
    end loop;
    if sql_kind='table' then
      for acl_entry in select a.attname,acl.grantee from pg_catalog.pg_attribute a cross join lateral pg_catalog.aclexplode(a.attacl) acl
        where a.attrelid=to_regclass(qualified) and acl.grantee<>(select oid from pg_catalog.pg_roles where rolname='cipher_migrate')
      loop
        execute format('revoke all (%I) on table %s from %s cascade',acl_entry.attname,qualified,
          case when acl_entry.grantee=0 then 'public' else quote_ident(pg_catalog.pg_get_userbyid(acl_entry.grantee)) end);
      end loop;
    end if;
    execute format('revoke all on %s %s from public, cipher_serving',sql_kind,qualified);
    select string_agg(value, ', ' order by ordinality) into grants from jsonb_array_elements_text(object->'serving') with ordinality;
    if grants is not null then execute format('grant %s on %s %s to cipher_serving',grants,sql_kind,qualified); end if;
  end loop;
  -- Dependent row types have ACLs too, despite having no independent serving
  -- operation. Their arrays follow PostgreSQL's element-type privilege checks.
  for entry in select t.* from pg_catalog.pg_type t where t.typnamespace=schema_oid and t.typelem=0 loop
    for acl_entry in select distinct a.grantee from pg_catalog.aclexplode(entry.typacl) a
      where a.grantee not in (0,(select oid from pg_catalog.pg_roles where rolname='cipher_migrate'))
    loop
      execute format('revoke all on type %I.%I from %I cascade',schema_name,entry.typname,pg_catalog.pg_get_userbyid(acl_entry.grantee));
    end loop;
    execute format('revoke all on type %I.%I from public, cipher_serving',schema_name,entry.typname);
  end loop;
end
$cipher_rights$;
