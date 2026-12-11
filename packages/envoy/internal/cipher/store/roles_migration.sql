-- Generated from roles_policy.json by roles_generate.py. Do not edit this snapshot.
-- Only these roots and their catalog-verified dependents receive ACL writes.
-- The locked current-policy guard, not this historical snapshot, owns completeness.
do $cipher_rights$
declare
  policy constant jsonb := $cipher_policy$__CIPHER_RIGHTS_POLICY__$cipher_policy$::jsonb;
  schema_name text := current_schema();
  object jsonb;
  catalog_snapshot jsonb;
  actual jsonb;
  found_root boolean;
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
    if not exists(select from pg_catalog.pg_roles where rolname=entry.value->>'name'
      and not rolcanlogin and not rolsuper and not rolcreatedb and not rolcreaterole and not rolreplication and not rolbypassrls)
      or exists(select from pg_catalog.pg_auth_members m join pg_catalog.pg_roles r on r.oid=m.member where r.rolname=entry.value->>'name') then
      raise exception 'cipher migration bootstrap required: fixed NOLOGIN role % has missing or unsafe attributes/memberships',entry.value->>'name';
    end if;
  end loop;
  -- Validate all scoped identities and dependents before the first ACL write.
  select coalesce(jsonb_agg(catalog_object),'[]'::jsonb) into catalog_snapshot
    from (__CIPHER_RIGHTS_CATALOG__) catalog(catalog_object);
  for object in select value from jsonb_array_elements(policy->'objects') loop
    found_root := false;
    for actual in
      select catalog_object from jsonb_array_elements(catalog_snapshot) catalog(catalog_object)
      where (catalog_object->>'parent'='' and catalog_object->>'name'=object->>'name'
        and catalog_object->>'arguments'=coalesce(object->>'arguments',''))
        or catalog_object->>'parent'=object->>'name'
        or catalog_object->>'parent' in (
          select child->>'name' from jsonb_array_elements(catalog_snapshot) dependents(child)
          where child->>'parent'=object->>'name')
    loop
      if actual->>'parent'='' then
        if actual->>'kind'<>object->>'kind' then
          raise exception 'cipher rights: wrong kind for %',actual->>'identity';
        end if;
        found_root := true;
      elsif actual->>'kind' not in ('index','toast','row_type','array_type') then
        raise exception 'cipher rights: unsafe dependent %',actual->>'identity';
      end if;
      if actual->>'owner'<>policy->>'migration_role' or actual->>'extension'<>'' then
        raise exception 'cipher migration bootstrap required: % owner must be cipher_migrate and not an extension member',actual->>'identity';
      end if;
      if actual->>'parent'='' and object ? 'routine' then
        if actual->'routine' is distinct from replace((object->'routine')::text,'__SCHEMA__',schema_name)::jsonb then
          raise exception 'cipher rights: unsafe helper definition %',actual->>'identity';
        end if;
      elsif (actual->>'security_definer')::boolean then
        raise exception 'cipher rights: SECURITY DEFINER % is not allowlisted',actual->>'identity';
      end if;
    end loop;
    if not found_root then
      raise exception 'cipher rights: missing application object %.%(%)',schema_name,object->>'name',coalesce(object->>'arguments','');
    end if;
  end loop;
  -- An IN SCHEMA revoke cannot remove the built-in global PUBLIC defaults.
  for entry in select d.defaclnamespace,d.defaclobjtype,a.grantee
    from pg_catalog.pg_default_acl d cross join lateral pg_catalog.aclexplode(d.defaclacl) a
    where d.defaclrole=(select oid from pg_catalog.pg_roles where rolname=policy->>'migration_role')
      and d.defaclnamespace in (0,(select oid from pg_catalog.pg_namespace where nspname=schema_name))
      and a.grantee not in (0,d.defaclrole)
  loop
    default_kind := case entry.defaclobjtype when 'r' then 'tables' when 'S' then 'sequences' when 'f' then 'functions' when 'T' then 'types' when 'n' then 'schemas' end;
    if default_kind is null then raise exception 'cipher rights: unknown default ACL kind %',entry.defaclobjtype; end if;
    default_scope := case when entry.defaclnamespace=0 then '' else format(' in schema %I',schema_name) end;
    execute format('alter default privileges for role %I%s revoke all on %s from %I',policy->>'migration_role',default_scope,default_kind,pg_catalog.pg_get_userbyid(entry.grantee));
  end loop;
  for entry in select value from jsonb_array_elements(policy->'defaults') loop
    default_kind := case entry.value->>'kind' when 'function' then 'functions' when 'sequence' then 'sequences' when 'type' then 'types' else 'tables' end;
    default_scope := case when entry.value->>'scope'='global' then '' else format(' in schema %I',schema_name) end;
    execute format('alter default privileges for role %I%s revoke all on %s from public, %I',policy->>'migration_role',default_scope,default_kind,policy->>'serving_role');
  end loop;
  for object in select value from jsonb_array_elements(policy->'objects') loop
    qualified := format('%I.%I',schema_name,object->>'name');
    sql_kind := case object->>'kind' when 'sequence' then 'sequence' when 'function' then 'function' when 'procedure' then 'procedure' when 'aggregate' then 'function' when 'type' then 'type' else 'table' end;
    if sql_kind in ('function','procedure') then qualified := qualified || '(' || coalesce(object->>'arguments','') || ')'; end if;
    for acl_entry in
      select distinct a.grantee from (
        select p.proacl acl from pg_catalog.pg_proc p where p.oid=case when sql_kind in ('function','procedure') then qualified::regprocedure end
        union all
        select c.relacl from pg_catalog.pg_class c where c.oid=case when sql_kind in ('table','sequence') then to_regclass(qualified) end
        union all
        select t.typacl from pg_catalog.pg_type t where t.oid=case when sql_kind='type' then to_regtype(qualified) end
      ) acl cross join lateral pg_catalog.aclexplode(acl.acl) a
      where a.grantee not in (0,(select oid from pg_catalog.pg_roles where rolname=policy->>'migration_role'))
    loop
      execute format('revoke all on %s %s from %I cascade',sql_kind,qualified,pg_catalog.pg_get_userbyid(acl_entry.grantee));
    end loop;
    if sql_kind='table' then
      for acl_entry in select a.attname,acl.grantee from pg_catalog.pg_attribute a cross join lateral pg_catalog.aclexplode(a.attacl) acl
        where a.attrelid=to_regclass(qualified) and acl.grantee<>(select oid from pg_catalog.pg_roles where rolname=policy->>'migration_role')
      loop
        execute format('revoke all (%I) on table %s from %s cascade',acl_entry.attname,qualified,
          case when acl_entry.grantee=0 then 'public' else quote_ident(pg_catalog.pg_get_userbyid(acl_entry.grantee)) end);
      end loop;
      -- Only the declared relation's dependent row type is writable here.
      for entry in select t.oid,t.typname,t.typacl from pg_catalog.pg_type t
        join pg_catalog.pg_depend d on d.classid='pg_catalog.pg_type'::regclass and d.objid=t.oid
          and d.refclassid='pg_catalog.pg_class'::regclass and d.refobjid=to_regclass(qualified) and d.deptype='i'
        where t.typrelid=to_regclass(qualified)
      loop
        for acl_entry in select distinct a.grantee from pg_catalog.aclexplode(entry.typacl) a
          where a.grantee not in (0,(select oid from pg_catalog.pg_roles where rolname=policy->>'migration_role'))
        loop
          execute format('revoke all on type %I.%I from %I cascade',schema_name,entry.typname,pg_catalog.pg_get_userbyid(acl_entry.grantee));
        end loop;
        execute format('revoke all on type %I.%I from public, %I',schema_name,entry.typname,policy->>'serving_role');
      end loop;
    end if;
    execute format('revoke all on %s %s from public, %I',sql_kind,qualified,policy->>'serving_role');
    select string_agg(value, ', ' order by ordinality) into grants from jsonb_array_elements_text(object->'serving') with ordinality;
    if grants is not null then execute format('grant %s on %s %s to %I',grants,sql_kind,qualified,policy->>'serving_role'); end if;
  end loop;
end
$cipher_rights$;
