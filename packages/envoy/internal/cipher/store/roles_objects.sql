with ns as (select oid from pg_catalog.pg_namespace where nspname=$1), roots as (
 select c.oid,c.reltoastrelid from pg_catalog.pg_class c join ns on ns.oid=c.relnamespace
), relations as (
 select oid from roots union select reltoastrelid from roots where reltoastrelid<>0
 union select i.indexrelid from pg_catalog.pg_index i join roots r on r.reltoastrelid=i.indrelid
)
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
         where d.classid='pg_catalog.pg_class'::regclass and d.objid=c.oid and d.refclassid='pg_catalog.pg_class'::regclass and d.refobjid=parent.oid and d.deptype='i')),
     (select parent.relname from pg_catalog.pg_inherits i join pg_catalog.pg_class parent on parent.oid=i.inhparent
       where c.relispartition and i.inhrelid=c.oid and not i.inhdetachpending
         and parent.relnamespace=c.relnamespace and parent.relkind='p'), '') parent,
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
 select 'pg_catalog.pg_operator'::regclass,o.oid,o.oprname,'operator',
   pg_catalog.format_type(o.oprleft,null)||', '||pg_catalog.format_type(o.oprright,null),o.oprowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_operator o join ns on ns.oid=o.oprnamespace
 union all
 select 'pg_catalog.pg_opclass'::regclass,o.oid,o.opcname,'operator_class',a.amname,o.opcowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_opclass o join ns on ns.oid=o.opcnamespace join pg_catalog.pg_am a on a.oid=o.opcmethod
 union all
 select 'pg_catalog.pg_opfamily'::regclass,o.oid,o.opfname,'operator_family',a.amname,o.opfowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_opfamily o join ns on ns.oid=o.opfnamespace join pg_catalog.pg_am a on a.oid=o.opfmethod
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
