package store

// Every object in the application namespace is returned, including unsupported
// relation/routine/type kinds. Unrecognized kinds are errors, not filters. ACLs
// use aclexplode, never display-table or textual ACL-array parsing.
const databaseRightsObjects = `
with ns as (select oid from pg_catalog.pg_namespace where nspname=$1), roots as (
 select c.oid,c.reltoastrelid from pg_catalog.pg_class c join ns on ns.oid=c.relnamespace
), relations as (
 select oid from roots union select reltoastrelid from roots where reltoastrelid<>0
 union select i.indexrelid from pg_catalog.pg_index i join roots r on r.reltoastrelid=i.indrelid
), objects as (
 select 'pg_catalog.pg_class'::regclass classid,c.oid,c.relname name,
   case c.relkind when 'r' then 'table' when 'p' then 'partitioned_table' when 'v' then 'view'
     when 'm' then 'materialized_view' when 'S' then 'sequence' when 'i' then 'index' when 'I' then 'index'
     when 'f' then 'foreign_table' when 't' then 'toast' else 'relation:'||c.relkind::text end kind,
   ''::text arguments,c.relowner owner,false security_definer,
   coalesce((select parent.relname from pg_catalog.pg_index i join pg_catalog.pg_class parent on parent.oid=i.indrelid
     where i.indexrelid=c.oid and (parent.relnamespace=c.relnamespace or parent.oid in(select reltoastrelid from roots)) and (
       exists(select from pg_catalog.pg_depend d where d.classid='pg_catalog.pg_class'::regclass and d.objid=c.oid
         and d.refclassid='pg_catalog.pg_class'::regclass and d.refobjid=parent.oid)
       or exists(select from pg_catalog.pg_constraint con join pg_catalog.pg_depend d
         on d.refclassid='pg_catalog.pg_constraint'::regclass and d.refobjid=con.oid
         where con.conrelid=parent.oid and con.conindid=c.oid
           and d.classid='pg_catalog.pg_class'::regclass and d.objid=c.oid and d.deptype='i'))),
     (select parent.relname from pg_catalog.pg_class parent join roots r on r.oid=parent.oid
       where parent.reltoastrelid=c.oid and exists(select from pg_catalog.pg_depend d
         where d.classid='pg_catalog.pg_class'::regclass and d.objid=c.oid and d.refclassid='pg_catalog.pg_class'::regclass and d.refobjid=parent.oid and d.deptype='i')), '') parent,
   coalesce(c.relacl,pg_catalog.acldefault(case when c.relkind='S' then 's'::"char" else 'r'::"char" end,c.relowner)) acl,c.relacl raw_acl
 from pg_catalog.pg_class c join relations r on r.oid=c.oid
 union all
 select 'pg_catalog.pg_proc'::regclass,p.oid,p.proname,
   case p.prokind when 'p' then 'procedure' when 'a' then 'aggregate' when 'f' then 'function' else 'routine:'||p.prokind::text end,
   pg_catalog.oidvectortypes(p.proargtypes),p.proowner,p.prosecdef,'',coalesce(p.proacl,pg_catalog.acldefault('f',p.proowner)),p.proacl
 from pg_catalog.pg_proc p join ns on ns.oid=p.pronamespace
 union all
 select 'pg_catalog.pg_type'::regclass,t.oid,t.typname,
   case when c.oid is not null then 'row_type' when element.oid is not null then 'array_type' else 'type' end,
   '',t.typowner,false,coalesce(c.relname,element.typname,''),
   case when element.oid is not null then coalesce(element.typacl,pg_catalog.acldefault('T',element.typowner))
     else coalesce(t.typacl,pg_catalog.acldefault('T',t.typowner)) end,t.typacl
 from pg_catalog.pg_type t join ns on ns.oid=t.typnamespace
 left join pg_catalog.pg_class c on c.oid=t.typrelid and c.relnamespace=t.typnamespace and exists (
   select from pg_catalog.pg_depend d where d.classid='pg_catalog.pg_type'::regclass and d.objid=t.oid
     and d.refclassid='pg_catalog.pg_class'::regclass and d.refobjid=c.oid and d.deptype='i')
 left join pg_catalog.pg_type element on element.oid=t.typelem and element.typarray=t.oid and element.typnamespace=t.typnamespace and exists (
   select from pg_catalog.pg_depend d where d.classid='pg_catalog.pg_type'::regclass and d.objid=t.oid
     and d.refclassid='pg_catalog.pg_type'::regclass and d.refobjid=element.oid and d.deptype in ('i','a'))
 union all
 select 'pg_catalog.pg_operator'::regclass,o.oid,o.oprname,'operator','',o.oprowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_operator o join ns on ns.oid=o.oprnamespace
 union all
 select 'pg_catalog.pg_opclass'::regclass,o.oid,o.opcname,'operator_class','',o.opcowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_opclass o join ns on ns.oid=o.opcnamespace
 union all
 select 'pg_catalog.pg_opfamily'::regclass,o.oid,o.opfname,'operator_family','',o.opfowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_opfamily o join ns on ns.oid=o.opfnamespace
 union all
 select 'pg_catalog.pg_collation'::regclass,o.oid,o.collname,'collation','',o.collowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_collation o join ns on ns.oid=o.collnamespace
 union all
 select 'pg_catalog.pg_conversion'::regclass,o.oid,o.conname,'conversion','',o.conowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_conversion o join ns on ns.oid=o.connamespace
 union all
 select 'pg_catalog.pg_ts_config'::regclass,o.oid,o.cfgname,'text_search_configuration','',o.cfgowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_ts_config o join ns on ns.oid=o.cfgnamespace
 union all
 select 'pg_catalog.pg_ts_dict'::regclass,o.oid,o.dictname,'text_search_dictionary','',o.dictowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_ts_dict o join ns on ns.oid=o.dictnamespace
 union all
 select 'pg_catalog.pg_statistic_ext'::regclass,o.oid,o.stxname,'extended_statistics','',o.stxowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_statistic_ext o join ns on ns.oid=o.stxnamespace
 union all
 select distinct 'pg_catalog.pg_cast'::regclass,c.oid,c.oid::text,'cast','',0::oid,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_cast c join pg_catalog.pg_depend d on d.classid='pg_catalog.pg_cast'::regclass and d.objid=c.oid
 where (d.refclassid='pg_catalog.pg_type'::regclass and exists(select from pg_catalog.pg_type t join ns on ns.oid=t.typnamespace where t.oid=d.refobjid))
   or (d.refclassid='pg_catalog.pg_proc'::regclass and exists(select from pg_catalog.pg_proc p join ns on ns.oid=p.pronamespace where p.oid=d.refobjid))
)
`

const databaseRightsCatalog = databaseRightsObjects + `
select jsonb_build_object('kind',o.kind,'name',o.name,'arguments',o.arguments,
 'schema',identified.schema,'identity',identified.identity,
 'owner',pg_catalog.pg_get_userbyid(o.owner),'parent',o.parent,'security_definer',o.security_definer,
 'extension',coalesce((select e.extname from pg_catalog.pg_depend d join pg_catalog.pg_extension e on e.oid=d.refobjid
   where d.classid=o.classid and d.objid=o.oid and d.refclassid='pg_catalog.pg_extension'::regclass and d.deptype='e'),''),
 'acl',coalesce((select jsonb_agg(jsonb_build_object('role',case when a.grantee=0 then 'PUBLIC' else pg_catalog.pg_get_userbyid(a.grantee) end,
   'privilege',a.privilege_type,'grant_option',a.is_grantable) order by a.grantee,a.privilege_type)
   from pg_catalog.aclexplode(o.acl) a),'[]'::jsonb),
 'raw_acl',coalesce((select jsonb_agg(jsonb_build_object('role',case when a.grantee=0 then 'PUBLIC' else pg_catalog.pg_get_userbyid(a.grantee) end,
   'privilege',a.privilege_type,'grant_option',a.is_grantable) order by a.grantee,a.privilege_type)
   from pg_catalog.aclexplode(o.raw_acl) a),'[]'::jsonb))
from objects o cross join lateral pg_catalog.pg_identify_object(o.classid,o.oid,0) identified
order by o.kind,o.name,o.arguments`

// Schema and database ACLs are administrator bootstrap, never schema ownership
// smuggled into a SECURITY DEFINER serving operation. Defaults are checked both
// globally and per schema; an absent global function ACL means PUBLIC EXECUTE.
const databaseRightsBoundary = `
with ns as (select * from pg_catalog.pg_namespace where nspname=$1), roles as (
 select * from pg_catalog.pg_roles where rolname in ('cipher_migrate','cipher_serving')
), problems as (
 select 'both fixed NOLOGIN roles must exist with safe attributes and no memberships' problem
 where (select count(*) from roles)<>2 or exists(select from roles where rolcanlogin or rolsuper or rolcreatedb or rolcreaterole or rolreplication or rolbypassrls)
   or exists(select from pg_catalog.pg_auth_members m join roles r on r.oid=m.member)
 union all
 select 'schema '||$1||' must remain administrator-owned' from ns where nspowner in (select oid from roles)
 union all
 select 'schema '||$1||' has PUBLIC privileges' from ns n,lateral pg_catalog.aclexplode(coalesce(n.nspacl,pg_catalog.acldefault('n',n.nspowner))) a where a.grantee=0
 union all
 select 'schema '||$1||' has unsafe serving or missing migration rights' from ns
 where pg_catalog.has_schema_privilege('cipher_serving',oid,'CREATE') or not pg_catalog.has_schema_privilege('cipher_serving',oid,'USAGE')
   or not pg_catalog.has_schema_privilege('cipher_migrate',oid,'CREATE') or not pg_catalog.has_schema_privilege('cipher_migrate',oid,'USAGE')
 union all
 select 'schema '||$1||' has unexpected non-owner ACL' from ns n,lateral pg_catalog.aclexplode(coalesce(n.nspacl,pg_catalog.acldefault('n',n.nspowner))) a
 where a.grantee<>n.nspowner and (a.is_grantable or not ((a.grantee=(select oid from roles where rolname='cipher_migrate') and a.privilege_type in ('USAGE','CREATE'))
   or (a.grantee=(select oid from roles where rolname='cipher_serving') and a.privilege_type='USAGE')))
 union all
 select 'database PUBLIC privileges or application ownership' from pg_catalog.pg_database d
 where d.datname=current_database() and (d.datdba in (select oid from roles)
   or exists(select from pg_catalog.aclexplode(coalesce(d.datacl,pg_catalog.acldefault('d',d.datdba))) a where a.grantee=0))
 union all
 select 'database missing CONNECT or unexpected serving/migration CREATE or TEMPORARY' from roles r
 where not pg_catalog.has_database_privilege(r.oid,current_database(),'CONNECT') or pg_catalog.has_database_privilege(r.oid,current_database(),'CREATE,TEMPORARY')
 union all
 select 'unsafe default ACL for migration role' from pg_catalog.pg_default_acl d
 cross join lateral pg_catalog.aclexplode(d.defaclacl) a
 where d.defaclrole=(select oid from roles where rolname='cipher_migrate') and d.defaclnamespace in (0,(select oid from ns)) and a.grantee<>d.defaclrole
 union all
 select 'missing global PUBLIC '||case kind when 'f' then 'function EXECUTE' else 'type USAGE' end||' default revocation'
 from (values ('f'::"char"),('T'::"char")) k(kind) cross join roles r
 cross join lateral pg_catalog.aclexplode(coalesce((select defaclacl from pg_catalog.pg_default_acl where defaclrole=r.oid and defaclnamespace=0 and defaclobjtype=k.kind),pg_catalog.acldefault(k.kind,r.oid))) a
 where r.rolname='cipher_migrate' and a.grantee=0
 union all
 select 'application or PUBLIC delegated parameter privileges' from pg_catalog.pg_parameter_acl p
 cross join lateral pg_catalog.aclexplode(p.paracl) a
 where a.grantee=0 or a.grantee in(select oid from roles)
 union all
 select 'column ACL on '||$1||'.'||c.relname||'.'||a.attname from pg_catalog.pg_attribute a
 join pg_catalog.pg_class c on c.oid=a.attrelid join ns on ns.oid=c.relnamespace
 where a.attacl is not null and exists(select from pg_catalog.aclexplode(a.attacl) acl where acl.grantee<>c.relowner)
)
select coalesce(string_agg(distinct problem,'; ' order by problem),'') from problems`
