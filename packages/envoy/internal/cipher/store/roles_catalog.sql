select jsonb_build_object('kind',o.kind,'name',o.name,'arguments',o.arguments,
 'schema',identified.schema,'identity',identified.identity,
 'owner',pg_catalog.pg_get_userbyid(o.owner),'parent',o.parent,'security_definer',o.security_definer,
 'extension',coalesce(e.extname,''),
 'extension_safe',coalesce(e.extname='btree_gist' and e.extnamespace=(select oid from pg_catalog.pg_namespace where nspname=$1)
   and exists(select from pg_catalog.pg_available_extension_versions v where v.name=e.extname and v.version=e.extversion and v.trusted)
   and (o.owner=(select oid from pg_catalog.pg_roles where rolname='cipher_migrate')
     or exists(select from pg_catalog.pg_roles r where r.oid=o.owner and r.rolsuper))
   and e.extowner<>(select oid from pg_catalog.pg_roles where rolname='cipher_serving'),false),
 'routine',case when p.oid is null then null else jsonb_build_object(
   'returns',pg_catalog.pg_get_function_result(p.oid),'set_returning',p.proretset,
   'language',(select lanname from pg_catalog.pg_language where oid=p.prolang),
   'volatility',p.provolatile::text,'security_definer',p.prosecdef,'strict',p.proisstrict,
   'leakproof',p.proleakproof,'parallel',p.proparallel::text,
   'settings',coalesce(to_jsonb(p.proconfig),'[]'::jsonb),
   'body_sha256',pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(p.prosrc,'UTF8')),'hex')) end,
 'acl',coalesce((select jsonb_agg(jsonb_build_object('role',case when a.grantee=0 then 'PUBLIC' else pg_catalog.pg_get_userbyid(a.grantee) end,
   'privilege',a.privilege_type,'grant_option',a.is_grantable) order by a.grantee,a.privilege_type)
   from pg_catalog.aclexplode(o.acl) a),'[]'::jsonb),
 'raw_acl',coalesce((select jsonb_agg(jsonb_build_object('role',case when a.grantee=0 then 'PUBLIC' else pg_catalog.pg_get_userbyid(a.grantee) end,
   'privilege',a.privilege_type,'grant_option',a.is_grantable) order by a.grantee,a.privilege_type)
   from pg_catalog.aclexplode(o.raw_acl) a),'[]'::jsonb))
from objects o cross join lateral pg_catalog.pg_identify_object(o.classid,o.oid,0) identified
left join pg_catalog.pg_proc p on o.classid='pg_catalog.pg_proc'::regclass and p.oid=o.oid
left join pg_catalog.pg_depend extension_dependency on extension_dependency.classid=o.classid and extension_dependency.objid=o.oid
 and extension_dependency.refclassid='pg_catalog.pg_extension'::regclass and extension_dependency.deptype='e'
left join pg_catalog.pg_extension e on e.oid=extension_dependency.refobjid
order by o.kind,o.name,o.arguments
