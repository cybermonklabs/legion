-- Run with psql -X -v ON_ERROR_STOP=1 -At -v identities=role1,role2 -f capture.sql.
-- Connection settings stay in the environment. No OID, PID, password,
-- application data, token, private key or timestamp is emitted. ACLs are expanded by PostgreSQL.
BEGIN READ ONLY ISOLATION LEVEL REPEATABLE READ;
SELECT set_config('cipher_role_proof.identities', :'identities', true)
-- The first SELECT is sent to /dev/null by psql, not mixed with the JSON result.
\g /dev/null
WITH RECURSIVE
ns AS (SELECT oid,nspname,nspowner,nspacl FROM pg_catalog.pg_namespace WHERE nspname IN ('public','database_switch')),
identities AS (SELECT r.* FROM pg_catalog.pg_roles r WHERE r.rolname=ANY(string_to_array(current_setting('cipher_role_proof.identities'),','))),
e(seed,identity) AS (
 SELECT oid,oid FROM identities
 UNION
 SELECT e.seed,r.oid FROM e CROSS JOIN pg_catalog.pg_roles r
 WHERE pg_catalog.pg_has_role(e.identity,r.oid,'SET') OR EXISTS (
  SELECT FROM pg_catalog.pg_auth_members m WHERE m.roleid=r.oid AND m.admin_option
   AND pg_catalog.pg_has_role(e.identity,m.member,'USAGE'))
),
p(seed,identity) AS (SELECT DISTINCT e.seed,r.oid FROM e CROSS JOIN pg_catalog.pg_roles r WHERE pg_catalog.pg_has_role(e.identity,r.oid,'USAGE')),
roots AS (SELECT c.* FROM pg_catalog.pg_class c JOIN ns ON ns.oid=c.relnamespace),
relations AS (
 SELECT c.oid,c.relkind,c.relowner,c.relacl,c.reloptions,c.relpersistence,c.relrowsecurity,c.relforcerowsecurity,
  format('%I.%I',n.nspname,c.relname) identity,c.relname name,
  coalesce((SELECT format('%I.%I',pn.nspname,parent.relname) FROM pg_catalog.pg_index i JOIN pg_catalog.pg_class parent ON parent.oid=i.indrelid JOIN pg_catalog.pg_namespace pn ON pn.oid=parent.relnamespace WHERE i.indexrelid=c.oid),
   (SELECT format('%I.%I',pn.nspname,parent.relname) FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_class parent ON parent.oid=i.inhparent JOIN pg_catalog.pg_namespace pn ON pn.oid=parent.relnamespace WHERE c.relispartition AND i.inhrelid=c.oid AND NOT i.inhdetachpending AND parent.relnamespace=c.relnamespace AND parent.relkind='p'),'') parent
 FROM roots c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 UNION ALL
 SELECT t.oid,t.relkind,t.relowner,t.relacl,t.reloptions,t.relpersistence,t.relrowsecurity,t.relforcerowsecurity,
  'toast('||format('%I.%I',ns.nspname,c.relname)||')','toast('||c.relname||')',format('%I.%I',ns.nspname,c.relname)
 FROM roots c JOIN ns ON ns.oid=c.relnamespace JOIN pg_catalog.pg_class t ON t.oid=c.reltoastrelid
 UNION ALL
 SELECT t.oid,t.relkind,t.relowner,t.relacl,t.reloptions,t.relpersistence,t.relrowsecurity,t.relforcerowsecurity,
  'toast-index('||format('%I.%I',ns.nspname,c.relname)||')','toast-index('||c.relname||')','toast('||format('%I.%I',ns.nspname,c.relname)||')'
 FROM roots c JOIN ns ON ns.oid=c.relnamespace JOIN pg_catalog.pg_index i ON i.indrelid=c.reltoastrelid JOIN pg_catalog.pg_class t ON t.oid=i.indexrelid
),
objects AS (
 SELECT 'pg_catalog.pg_class'::regclass classid,r.oid,r.identity,r.name,
  CASE r.relkind WHEN 'r' THEN 'table' WHEN 'p' THEN 'partitioned_table' WHEN 'S' THEN 'sequence' WHEN 'v' THEN 'view' WHEN 'm' THEN 'materialized_view' WHEN 'i' THEN 'index' WHEN 'I' THEN 'index' WHEN 't' THEN 'toast' WHEN 'f' THEN 'foreign_table' ELSE 'relation:'||r.relkind::text END kind,
  ''::text arguments,r.relowner owner,r.parent,false security_definer,
  coalesce(r.relacl,pg_catalog.acldefault(CASE WHEN r.relkind='S' THEN 's'::"char" ELSE 'r'::"char" END,r.relowner)) acl,r.relacl raw_acl
 FROM relations r
 UNION ALL
 SELECT 'pg_catalog.pg_proc'::regclass,f.oid,format('%I.%I(%s)',ns.nspname,f.proname,pg_catalog.oidvectortypes(f.proargtypes)),f.proname,
  CASE f.prokind WHEN 'p' THEN 'procedure' WHEN 'a' THEN 'aggregate' ELSE 'function' END,pg_catalog.oidvectortypes(f.proargtypes),f.proowner,'',f.prosecdef,coalesce(f.proacl,pg_catalog.acldefault('f',f.proowner)),f.proacl
 FROM pg_catalog.pg_proc f JOIN ns ON ns.oid=f.pronamespace
 UNION ALL
 SELECT 'pg_catalog.pg_type'::regclass,t.oid,CASE WHEN c.oid IS NOT NULL OR element.oid IS NOT NULL THEN 'type ' ELSE '' END||format('%I.%I',ns.nspname,t.typname),t.typname,
  CASE WHEN c.oid IS NOT NULL THEN 'row_type' WHEN element.oid IS NOT NULL THEN 'array_type' ELSE 'type' END,'',t.typowner,
  CASE WHEN c.oid IS NOT NULL THEN format('%I.%I',cn.nspname,c.relname) WHEN element.oid IS NOT NULL THEN CASE WHEN element.typrelid<>0 THEN 'type ' ELSE '' END||format('%I.%I',ns.nspname,element.typname) ELSE '' END,false,
  CASE WHEN element.oid IS NOT NULL THEN coalesce(element.typacl,pg_catalog.acldefault('T',element.typowner)) ELSE coalesce(t.typacl,pg_catalog.acldefault('T',t.typowner)) END,t.typacl
 FROM pg_catalog.pg_type t JOIN ns ON ns.oid=t.typnamespace
 LEFT JOIN pg_catalog.pg_class c ON c.oid=t.typrelid
 LEFT JOIN pg_catalog.pg_namespace cn ON cn.oid=c.relnamespace
 LEFT JOIN pg_catalog.pg_type element ON element.oid=t.typelem AND element.typarray=t.oid
),
extra AS (
 SELECT 'pg_catalog.pg_operator'::regclass classid,o.oid,o.oprowner owner FROM pg_catalog.pg_operator o JOIN ns ON ns.oid=o.oprnamespace
 UNION ALL SELECT 'pg_catalog.pg_opclass'::regclass,o.oid,o.opcowner FROM pg_catalog.pg_opclass o JOIN ns ON ns.oid=o.opcnamespace
 UNION ALL SELECT 'pg_catalog.pg_opfamily'::regclass,o.oid,o.opfowner FROM pg_catalog.pg_opfamily o JOIN ns ON ns.oid=o.opfnamespace
 UNION ALL SELECT 'pg_catalog.pg_collation'::regclass,o.oid,o.collowner FROM pg_catalog.pg_collation o JOIN ns ON ns.oid=o.collnamespace
 UNION ALL SELECT 'pg_catalog.pg_conversion'::regclass,o.oid,o.conowner FROM pg_catalog.pg_conversion o JOIN ns ON ns.oid=o.connamespace
 UNION ALL SELECT 'pg_catalog.pg_ts_config'::regclass,o.oid,o.cfgowner FROM pg_catalog.pg_ts_config o JOIN ns ON ns.oid=o.cfgnamespace
 UNION ALL SELECT 'pg_catalog.pg_ts_dict'::regclass,o.oid,o.dictowner FROM pg_catalog.pg_ts_dict o JOIN ns ON ns.oid=o.dictnamespace
 UNION ALL SELECT 'pg_catalog.pg_statistic_ext'::regclass,o.oid,o.stxowner FROM pg_catalog.pg_statistic_ext o JOIN ns ON ns.oid=o.stxnamespace
 UNION SELECT 'pg_catalog.pg_cast'::regclass,c.oid,0::oid FROM pg_catalog.pg_cast c JOIN pg_catalog.pg_depend d ON d.classid='pg_catalog.pg_cast'::regclass AND d.objid=c.oid
 WHERE (d.refclassid='pg_catalog.pg_type'::regclass AND d.refobjid IN(SELECT oid FROM pg_catalog.pg_type WHERE typnamespace IN(SELECT oid FROM ns)))
 OR (d.refclassid='pg_catalog.pg_proc'::regclass AND d.refobjid IN(SELECT oid FROM pg_catalog.pg_proc WHERE pronamespace IN(SELECT oid FROM ns)))
),
all_acl AS (
 SELECT 'object' scope,o.identity,a.* FROM objects o CROSS JOIN LATERAL pg_catalog.aclexplode(o.acl) a
 UNION ALL SELECT 'raw_object',o.identity,a.* FROM objects o CROSS JOIN LATERAL pg_catalog.aclexplode(o.raw_acl) a
 UNION ALL SELECT 'database',d.datname,a.* FROM pg_catalog.pg_database d CROSS JOIN LATERAL pg_catalog.aclexplode(coalesce(d.datacl,pg_catalog.acldefault('d',d.datdba))) a WHERE d.datname=current_database()
 UNION ALL SELECT 'schema',n.nspname,a.* FROM ns n CROSS JOIN LATERAL pg_catalog.aclexplode(coalesce(n.nspacl,pg_catalog.acldefault('n',n.nspowner))) a
 UNION ALL SELECT 'default',pg_catalog.pg_get_userbyid(d.defaclrole)||':'||coalesce(n.nspname,'global')||':'||d.defaclobjtype::text,a.* FROM pg_catalog.pg_default_acl d LEFT JOIN pg_catalog.pg_namespace n ON n.oid=d.defaclnamespace CROSS JOIN LATERAL pg_catalog.aclexplode(d.defaclacl) a
 UNION ALL SELECT 'parameter',p.parname,a.* FROM pg_catalog.pg_parameter_acl p CROSS JOIN LATERAL pg_catalog.aclexplode(p.paracl) a
 UNION ALL SELECT 'column',format('%I.%I.%I',ns.nspname,c.relname,att.attname),a.* FROM pg_catalog.pg_attribute att JOIN roots c ON c.oid=att.attrelid JOIN ns ON ns.oid=c.relnamespace CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) a
),
acl AS (SELECT scope,identity,jsonb_agg(jsonb_build_object('role',CASE WHEN grantee=0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(grantee) END,'grantor',pg_catalog.pg_get_userbyid(grantor),'privilege',privilege_type,'grant_option',is_grantable) ORDER BY CASE WHEN grantee=0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(grantee) END,privilege_type,pg_catalog.pg_get_userbyid(grantor)) entries FROM all_acl GROUP BY scope,identity),
object_json AS (
 SELECT o.identity,jsonb_build_object('identity',o.identity,'catalog_identity',CASE WHEN o.kind='toast' OR starts_with(o.identity,'toast-index(') THEN o.identity ELSE (pg_catalog.pg_identify_object(o.classid,o.oid,0)).identity END,'name',o.name,'kind',o.kind,'arguments',o.arguments,'owner',pg_catalog.pg_get_userbyid(o.owner),'parent',o.parent,'security_definer',o.security_definer,
 'relation',(SELECT jsonb_build_object('is_partition',c.relispartition,
   'parents',coalesce((SELECT jsonb_agg(format('%I.%I',n.nspname,p.relname) ORDER BY i.inhseqno) FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_class p ON p.oid=i.inhparent JOIN pg_catalog.pg_namespace n ON n.oid=p.relnamespace WHERE i.inhrelid=c.oid),'[]'::jsonb),
   'detaching',EXISTS(SELECT FROM pg_catalog.pg_inherits i WHERE i.inhrelid=c.oid AND i.inhdetachpending),
   'partition_key',CASE WHEN c.relkind='p' THEN pg_catalog.pg_get_partkeydef(c.oid) ELSE '' END,
   'bound',coalesce(pg_catalog.pg_get_expr(c.relpartbound,c.oid),''),
   'partition_count',(SELECT count(*) FROM pg_catalog.pg_inherits i WHERE i.inhparent=c.oid),
   'column_acl',EXISTS(SELECT FROM pg_catalog.pg_attribute a CROSS JOIN LATERAL pg_catalog.aclexplode(a.attacl) acl WHERE a.attrelid=c.oid AND acl.grantee<>c.relowner),
   'triggers',coalesce((SELECT jsonb_agg(jsonb_build_object('name',t.tgname,'function',format('%I.%I(%s)',n.nspname,f.proname,pg_catalog.oidvectortypes(f.proargtypes)),
     'type',t.tgtype,'enabled',t.tgenabled::text,'constraint',t.tgconstraint<>0,'deferrable',t.tgdeferrable,'initially_deferred',t.tginitdeferred,
     'arguments',encode(t.tgargs,'hex'),'columns',t.tgattr::text,'when',t.tgqual IS NOT NULL) ORDER BY t.tgname)
     FROM pg_catalog.pg_trigger t JOIN pg_catalog.pg_proc f ON f.oid=t.tgfoid JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace
     WHERE t.tgrelid=c.oid AND NOT t.tgisinternal),'[]'::jsonb)) FROM pg_catalog.pg_class c WHERE o.classid='pg_catalog.pg_class'::regclass AND c.oid=o.oid),
 'extension',coalesce((SELECT ext.extname FROM pg_catalog.pg_depend d JOIN pg_catalog.pg_extension ext ON ext.oid=d.refobjid WHERE d.classid=o.classid AND d.objid=o.oid AND d.refclassid='pg_catalog.pg_extension'::regclass AND d.deptype='e'),''),
 'raw_typacl',(SELECT t.typacl::text FROM pg_catalog.pg_type t WHERE o.classid='pg_catalog.pg_type'::regclass AND t.oid=o.oid),
 'extension_safe',coalesce((SELECT ext.extname='btree_gist' AND ext.extnamespace=(SELECT oid FROM ns WHERE nspname='public') AND ext.extowner<>(SELECT oid FROM pg_catalog.pg_roles WHERE rolname='cipher_serving') AND EXISTS(SELECT FROM pg_catalog.pg_available_extension_versions v WHERE v.name=ext.extname AND v.version=ext.extversion AND v.trusted) AND (pg_catalog.pg_get_userbyid(o.owner)='cipher_migrate' OR EXISTS(SELECT FROM pg_catalog.pg_roles r WHERE r.oid=o.owner AND r.rolsuper)) FROM pg_catalog.pg_depend d JOIN pg_catalog.pg_extension ext ON ext.oid=d.refobjid WHERE d.classid=o.classid AND d.objid=o.oid AND d.refclassid='pg_catalog.pg_extension'::regclass AND d.deptype='e'),false),
 'routine',(SELECT jsonb_build_object('returns',pg_catalog.pg_get_function_result(f.oid),'set_returning',f.proretset,'language',l.lanname,'volatility',f.provolatile::text,'security_definer',f.prosecdef,'strict',f.proisstrict,'leakproof',f.proleakproof,'parallel',f.proparallel::text,'settings',coalesce(to_jsonb(f.proconfig),'[]'::jsonb),'body_sha256',encode(sha256(convert_to(f.prosrc,'UTF8')),'hex')) FROM pg_catalog.pg_proc f JOIN pg_catalog.pg_language l ON l.oid=f.prolang WHERE o.classid='pg_catalog.pg_proc'::regclass AND o.oid=f.oid),
 'view_definition',(SELECT pg_catalog.pg_get_viewdef(c.oid) FROM pg_catalog.pg_class c WHERE o.classid='pg_catalog.pg_class'::regclass AND c.oid=o.oid AND c.relkind IN ('v','m')),
 'relation_facts',(SELECT jsonb_build_object('persistence',r.relpersistence,'options',r.reloptions,'row_security',r.relrowsecurity,'force_row_security',r.relforcerowsecurity) FROM relations r WHERE o.classid='pg_catalog.pg_class'::regclass AND r.oid=o.oid),
 'acl',coalesce((SELECT entries FROM acl WHERE scope='object' AND identity=o.identity),'[]'::jsonb),
 'raw_acl',coalesce((SELECT entries FROM acl WHERE scope='raw_object' AND identity=o.identity),'[]'::jsonb)) value FROM objects o
),
effective AS (
 SELECT r.rolname identity,o.identity object,o.kind,privilege,
 CASE WHEN o.classid='pg_catalog.pg_class'::regclass AND o.kind='sequence' THEN pg_catalog.has_sequence_privilege(r.oid,o.oid,privilege)
 WHEN o.classid='pg_catalog.pg_class'::regclass THEN pg_catalog.has_table_privilege(r.oid,o.oid,privilege)
 WHEN o.classid='pg_catalog.pg_proc'::regclass THEN pg_catalog.has_function_privilege(r.oid,o.oid,privilege)
 ELSE pg_catalog.has_type_privilege(r.oid,o.oid,privilege) END allowed
 FROM pg_catalog.pg_roles r CROSS JOIN objects o CROSS JOIN LATERAL unnest(CASE WHEN o.kind='sequence' THEN ARRAY['USAGE','SELECT','UPDATE']
 WHEN o.classid='pg_catalog.pg_class'::regclass THEN ARRAY['SELECT','INSERT','UPDATE','DELETE','TRUNCATE','REFERENCES','TRIGGER','MAINTAIN']
 WHEN o.classid='pg_catalog.pg_proc'::regclass THEN ARRAY['EXECUTE'] ELSE ARRAY['USAGE'] END) rights(privilege)
 WHERE o.kind NOT IN('index','toast') AND r.oid IN(SELECT identity FROM e UNION SELECT identity FROM p)
)
SELECT jsonb_build_object(
 'format','cipher-role-catalog/1',
 'server_version_num',current_setting('server_version_num')::integer,
 'observer',jsonb_build_object('session_user',session_user,'current_user',current_user),
 'database',(SELECT jsonb_build_object('name',datname,'owner',pg_catalog.pg_get_userbyid(datdba),'acl',(SELECT entries FROM acl WHERE scope='database' AND identity=datname)) FROM pg_catalog.pg_database WHERE datname=current_database()),
 'schema',(SELECT jsonb_build_object('name',nspname,'owner',pg_catalog.pg_get_userbyid(nspowner),'acl',(SELECT entries FROM acl WHERE scope='schema' AND identity=nspname)) FROM ns WHERE nspname='public'),
 'schemas',(SELECT jsonb_agg(jsonb_build_object('name',nspname,'owner',pg_catalog.pg_get_userbyid(nspowner),'acl',coalesce((SELECT entries FROM acl WHERE scope='schema' AND identity=nspname),'[]'::jsonb)) ORDER BY nspname) FROM ns),
 'objects',coalesce((SELECT jsonb_agg(value ORDER BY identity) FROM object_json),'[]'::jsonb),
 'extra_objects',coalesce((SELECT jsonb_agg(jsonb_build_object('identity',i.identity,'kind',i.type,'owner',pg_catalog.pg_get_userbyid(o.owner),'extension',coalesce(x.extname,''),'extension_safe',coalesce(x.extname='btree_gist' AND x.extnamespace=(SELECT oid FROM ns WHERE nspname='public') AND x.extowner<>(SELECT oid FROM pg_catalog.pg_roles WHERE rolname='cipher_serving') AND (pg_catalog.pg_get_userbyid(o.owner)='cipher_migrate' OR EXISTS(SELECT FROM pg_catalog.pg_roles r WHERE r.oid=o.owner AND r.rolsuper)) AND EXISTS(SELECT FROM pg_catalog.pg_available_extension_versions v WHERE v.name=x.extname AND v.version=x.extversion AND v.trusted),false)) ORDER BY i.identity,i.type) FROM extra o CROSS JOIN LATERAL pg_catalog.pg_identify_object(o.classid,o.oid,0) i LEFT JOIN pg_catalog.pg_depend d ON d.classid=o.classid AND d.objid=o.oid AND d.refclassid='pg_catalog.pg_extension'::regclass AND d.deptype='e' LEFT JOIN pg_catalog.pg_extension x ON x.oid=d.refobjid),'[]'::jsonb),
 'roles',(SELECT jsonb_agg(jsonb_build_object('name',rolname,'login',rolcanlogin,'superuser',rolsuper,'createdb',rolcreatedb,'createrole',rolcreaterole,'inherit',rolinherit,'replication',rolreplication,'bypassrls',rolbypassrls,'connection_limit',rolconnlimit) ORDER BY rolname) FROM pg_catalog.pg_roles),
 'memberships',coalesce((SELECT jsonb_agg(jsonb_build_object('role',pg_catalog.pg_get_userbyid(roleid),'member',pg_catalog.pg_get_userbyid(member),'grantor',pg_catalog.pg_get_userbyid(grantor),'admin',admin_option,'inherit',inherit_option,'set',set_option) ORDER BY pg_catalog.pg_get_userbyid(roleid),pg_catalog.pg_get_userbyid(member),pg_catalog.pg_get_userbyid(grantor)) FROM pg_catalog.pg_auth_members),'[]'::jsonb),
 'reachable',coalesce((SELECT jsonb_agg(jsonb_build_object('seed',r.rolname,'E',(SELECT jsonb_agg(pg_catalog.pg_get_userbyid(identity) ORDER BY pg_catalog.pg_get_userbyid(identity)) FROM e WHERE seed=r.oid),'P',(SELECT jsonb_agg(pg_catalog.pg_get_userbyid(identity) ORDER BY pg_catalog.pg_get_userbyid(identity)) FROM p WHERE seed=r.oid)) ORDER BY r.rolname) FROM identities r),'[]'::jsonb),
 'effective',coalesce((SELECT jsonb_agg(to_jsonb(effective) ORDER BY identity,object,privilege) FROM effective),'[]'::jsonb),
 'identity_rights',coalesce((SELECT jsonb_agg(jsonb_build_object('identity',r.rolname,'schema_usage',pg_catalog.has_schema_privilege(r.oid,ns.oid,'USAGE'),'schema_create',pg_catalog.has_schema_privilege(r.oid,ns.oid,'CREATE'),'schema_create_grant',pg_catalog.has_schema_privilege(r.oid,ns.oid,'CREATE WITH GRANT OPTION'),'database_connect',pg_catalog.has_database_privilege(r.oid,current_database(),'CONNECT'),'database_create',pg_catalog.has_database_privilege(r.oid,current_database(),'CREATE'),'database_temporary',pg_catalog.has_database_privilege(r.oid,current_database(),'TEMPORARY'),'parameter_set',pg_catalog.has_parameter_privilege(r.oid,'session_replication_role','SET'),'parameter_alter_system',pg_catalog.has_parameter_privilege(r.oid,'session_replication_role','ALTER SYSTEM')) ORDER BY r.rolname) FROM pg_catalog.pg_roles r CROSS JOIN ns WHERE ns.nspname='public' AND r.oid IN(SELECT identity FROM e)),'[]'::jsonb),
 'defaults',coalesce((SELECT jsonb_agg(jsonb_build_object('owner',pg_catalog.pg_get_userbyid(d.defaclrole),'schema',coalesce(n.nspname,'global'),'kind',d.defaclobjtype,'entries',(SELECT entries FROM acl WHERE scope='default' AND identity=pg_catalog.pg_get_userbyid(d.defaclrole)||':'||coalesce(n.nspname,'global')||':'||d.defaclobjtype::text)) ORDER BY pg_catalog.pg_get_userbyid(d.defaclrole),coalesce(n.nspname,'global'),d.defaclobjtype) FROM pg_catalog.pg_default_acl d LEFT JOIN pg_catalog.pg_namespace n ON n.oid=d.defaclnamespace),'[]'::jsonb),
 'parameters',coalesce((SELECT jsonb_agg(jsonb_build_object('name',identity,'entries',entries) ORDER BY identity) FROM acl WHERE scope='parameter'),'[]'::jsonb),
 'column_acls',coalesce((SELECT jsonb_agg(jsonb_build_object('identity',identity,'entries',entries) ORDER BY identity) FROM acl WHERE scope='column'),'[]'::jsonb),
 'settings',coalesce((SELECT jsonb_agg(jsonb_build_object('role',CASE WHEN s.setrole=0 THEN 'all' ELSE pg_catalog.pg_get_userbyid(s.setrole) END,'database',coalesce(d.datname,'all'),'settings',(SELECT jsonb_agg(CASE WHEN split_part(setting,'=',1) IN('role','search_path','session_replication_role','row_security','default_transaction_read_only') THEN setting ELSE split_part(setting,'=',1)||'=[redacted]' END ORDER BY setting) FROM unnest(s.setconfig) setting)) ORDER BY s.setrole,s.setdatabase) FROM pg_catalog.pg_db_role_setting s LEFT JOIN pg_catalog.pg_database d ON d.oid=s.setdatabase),'[]'::jsonb),
 'columns',coalesce((SELECT jsonb_agg(jsonb_build_object('relation',r.identity,'name',a.attname,'number',a.attnum,'type',pg_catalog.format_type(a.atttypid,a.atttypmod),'not_null',a.attnotnull,'dropped',a.attisdropped,'generated',a.attgenerated,'identity',a.attidentity,'default',pg_catalog.pg_get_expr(d.adbin,d.adrelid)) ORDER BY r.identity,a.attnum) FROM relations r JOIN pg_catalog.pg_attribute a ON a.attrelid=r.oid LEFT JOIN pg_catalog.pg_attrdef d ON d.adrelid=a.attrelid AND d.adnum=a.attnum WHERE a.attnum>0),'[]'::jsonb),
 'constraints',coalesce((SELECT jsonb_agg(jsonb_build_object('relation',r.identity,'name',c.conname,'type',c.contype,'validated',c.convalidated,'definition',pg_catalog.pg_get_constraintdef(c.oid)) ORDER BY r.identity,c.conname) FROM relations r JOIN pg_catalog.pg_constraint c ON c.conrelid=r.oid),'[]'::jsonb),
 'triggers',coalesce((SELECT jsonb_agg(jsonb_build_object('relation',r.identity,'name',CASE WHEN t.tgisinternal THEN regexp_replace(t.tgname,'^(RI_ConstraintTrigger_[ac])_[0-9]+$','\1') ELSE t.tgname END,'enabled',t.tgenabled,'internal',t.tgisinternal,'function',format('%I.%I(%s)',n.nspname,f.proname,pg_catalog.oidvectortypes(f.proargtypes)),'definition',CASE WHEN t.tgisinternal THEN regexp_replace(pg_catalog.pg_get_triggerdef(t.oid),'"(RI_ConstraintTrigger_[ac])_[0-9]+"','"\1"','g') ELSE pg_catalog.pg_get_triggerdef(t.oid) END) ORDER BY r.identity,CASE WHEN t.tgisinternal THEN regexp_replace(t.tgname,'^(RI_ConstraintTrigger_[ac])_[0-9]+$','\1') ELSE t.tgname END,CASE WHEN t.tgisinternal THEN regexp_replace(pg_catalog.pg_get_triggerdef(t.oid),'"(RI_ConstraintTrigger_[ac])_[0-9]+"','"\1"','g') ELSE pg_catalog.pg_get_triggerdef(t.oid) END) FROM relations r JOIN pg_catalog.pg_trigger t ON t.tgrelid=r.oid JOIN pg_catalog.pg_proc f ON f.oid=t.tgfoid JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace),'[]'::jsonb),
 'indexes',coalesce((SELECT jsonb_agg(jsonb_build_object('identity',r.identity,'parent',r.parent,'valid',i.indisvalid,'ready',i.indisready,'live',i.indislive,'definition',CASE WHEN starts_with(r.identity,'toast-index(') THEN 'internal toast index' ELSE pg_catalog.pg_get_indexdef(i.indexrelid) END) ORDER BY r.identity) FROM relations r JOIN pg_catalog.pg_index i ON i.indexrelid=r.oid),'[]'::jsonb),
 'functions',coalesce((SELECT jsonb_agg(jsonb_build_object('identity',o.identity,'definition',CASE WHEN f.prokind='a' THEN f.prosrc ELSE pg_catalog.pg_get_functiondef(f.oid) END,'config',f.proconfig,'language',l.lanname) ORDER BY o.identity) FROM objects o JOIN pg_catalog.pg_proc f ON o.classid='pg_catalog.pg_proc'::regclass AND o.oid=f.oid JOIN pg_catalog.pg_language l ON l.oid=f.prolang),'[]'::jsonb),
 'dependencies',coalesce((SELECT jsonb_agg(jsonb_build_object('object',o.identity,'column',d.objsubid,'referenced',coalesce(referenced.identity,identified.identity),'referenced_column',d.refobjsubid,'kind',d.deptype) ORDER BY o.identity,d.objsubid,coalesce(referenced.identity,identified.identity),d.refobjsubid,d.deptype) FROM objects o JOIN pg_catalog.pg_depend d ON d.classid=o.classid AND d.objid=o.oid LEFT JOIN objects referenced ON referenced.classid=d.refclassid AND referenced.oid=d.refobjid CROSS JOIN LATERAL pg_catalog.pg_identify_object(d.refclassid,d.refobjid,d.refobjsubid) identified),'[]'::jsonb),
 'extensions',(SELECT jsonb_agg(jsonb_build_object('name',x.extname,'version',x.extversion,'owner',pg_catalog.pg_get_userbyid(x.extowner),'schema',n.nspname,'members',(SELECT jsonb_agg(to_jsonb(i) ORDER BY i.identity) FROM pg_catalog.pg_depend d CROSS JOIN LATERAL pg_catalog.pg_identify_object(d.classid,d.objid,d.objsubid) i WHERE d.refclassid='pg_catalog.pg_extension'::regclass AND d.refobjid=x.oid AND d.deptype='e')) ORDER BY x.extname) FROM pg_catalog.pg_extension x JOIN pg_catalog.pg_namespace n ON n.oid=x.extnamespace)
)::text;
SELECT pg_catalog.to_regclass('public.broker_schema_migrations') IS NOT NULL AS has_versions \gset
\if :has_versions
SELECT coalesce(jsonb_agg(to_jsonb(v)-'applied_at' ORDER BY v.version),'[]'::jsonb)::text FROM public.broker_schema_migrations v;
\else
SELECT '[]';
\endif
COMMIT;
