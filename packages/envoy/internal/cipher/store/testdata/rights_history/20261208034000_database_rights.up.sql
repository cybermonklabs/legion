-- Generated from roles_policy.json by roles_generate.py; do not edit the generated migration.
-- The migration-set digest is deliberately absent: a migration cannot hash itself.
do $cipher_rights$
declare
  policy constant jsonb := $cipher_policy${"additional_application_objects":[],"catalog_classes":["pg_namespace","pg_class","pg_index","pg_constraint","pg_proc","pg_type","pg_operator","pg_opclass","pg_opfamily","pg_collation","pg_conversion","pg_ts_config","pg_ts_dict","pg_statistic_ext","pg_cast via pg_depend","pg_depend","pg_default_acl","pg_parameter_acl"],"compatibility_status":"unresolved: released no-boot-DDL deployed and rollback image digests and source commits have not been observed; current-source rights only, not release compatibility proof","compatible_image_record_fields":["purpose","image_digest","source_commit"],"compatible_images":[],"database":{"compatibility":["CONNECT"],"identity":"current_database()","migration":["CONNECT"],"owner":"administrator","public":[],"serving":["CONNECT"]},"defaults":[{"compatibility":[],"kind":"function","owner":"cipher_migrate","public":[],"scope":"global","serving":[]},{"compatibility":[],"kind":"table","owner":"cipher_migrate","public":[],"scope":"global","serving":[]},{"compatibility":[],"kind":"sequence","owner":"cipher_migrate","public":[],"scope":"global","serving":[]},{"compatibility":[],"kind":"type","owner":"cipher_migrate","public":[],"scope":"global","serving":[]},{"compatibility":[],"kind":"function","owner":"cipher_migrate","public":[],"scope":"public","serving":[]},{"compatibility":[],"kind":"table","owner":"cipher_migrate","public":[],"scope":"public","serving":[]},{"compatibility":[],"kind":"sequence","owner":"cipher_migrate","public":[],"scope":"public","serving":[]},{"compatibility":[],"kind":"type","owner":"cipher_migrate","public":[],"scope":"public","serving":[]}],"dependent_objects":[{"catalog":"pg_index","dependency":"pg_depend directly or through pg_constraint.conindid/conrelid","kind":"index","owner":"cipher_migrate","parent":"indrelid","serving":[]},{"catalog":"pg_type","dependency":"pg_depend","kind":"row_type","owner":"cipher_migrate","parent":"typrelid","serving":[]},{"catalog":"pg_type","dependency":"pg_depend; effective USAGE follows element type, array ACL cannot be granted independently","kind":"array_type","owner":"cipher_migrate","parent":"typelem/typarray","serving":[]},{"catalog":"pg_class","dependency":"pg_depend internal dependency on application relation","kind":"toast","owner":"cipher_migrate","parent":"reltoastrelid","serving":[]}],"format":"cipher-database-rights/1","migration_role":"cipher_migrate","named_exclusions":[],"objects":[{"kind":"table","name":"airlock_placeholders","serving":["SELECT","INSERT","DELETE"],"source":"requests/airlock.go: placeholdersOf SELECT, mintPlaceholders INSERT ON CONFLICT DO NOTHING, deleteSpentPlaceholders DELETE"},{"kind":"table","name":"approve_grants","serving":["SELECT","INSERT","DELETE"],"source":"oauthstore/approve_grants.go: CreateApproveGrant and ApproveGrants.live; oauthstore/store.go: sweepStatements"},{"kind":"table","name":"audit","serving":["SELECT","INSERT"],"source":"requests/machine_state.go: audit; enroll/enroll.go: auditAdoption; store/grantlog.go: ReadGrantLog (work pool)"},{"kind":"sequence","name":"audit_id_seq","serving":["USAGE"],"source":"audit.id bigserial default, requests/machine_state.go: audit"},{"arguments":"timestamp with time zone","kind":"function","name":"broker_outage_since","serving":["EXECUTE"],"source":"enroll/serving.go: serving beat; migrations/0024_broker_outage_rule.up.sql: enrollment_lease_live"},{"kind":"table","name":"broker_schema_migrations","serving":["SELECT"],"source":"store/store.go: CheckVersions; requests/machine_read.go: writtenBeforeMigration13 SELECT applied_at WHERE version=13"},{"kind":"table","name":"broker_serving","serving":["SELECT","INSERT","UPDATE","DELETE"],"source":"enroll/serving.go: serving beat UPSERT and delete with FOR UPDATE SKIP LOCKED; outage functions"},{"kind":"table","name":"browser_sessions","serving":["SELECT","INSERT","DELETE"],"source":"store/browser_sessions.go: CreateBrowserSession, BrowserSession, DeleteBrowserSession, DeleteBrowserSessionsForLogin"},{"kind":"table","name":"credential_request_dismissals","serving":["SELECT","INSERT"],"source":"requests/machine_state.go: Dismiss, INSERT ON CONFLICT DO NOTHING RETURNING and read"},{"kind":"table","name":"credential_request_events","serving":["SELECT","INSERT"],"source":"store/chainverifier.go: ChainVerifier FetchDecisions; machine/machine.go: ApplyDecision and ExpirePending; requests/machine_state.go: decision event INSERT"},{"kind":"sequence","name":"credential_request_events_id_seq","serving":["USAGE"],"source":"credential_request_events.id bigserial default, machine/machine.go: ApplyDecision INSERT omits id"},{"kind":"table","name":"credential_requests","serving":["SELECT","INSERT","UPDATE"],"source":"machine/machine.go and requests/machine_state.go: append and SELECT FOR UPDATE; UPDATE is needed for row locks, not row mutation"},{"arguments":"","kind":"function","name":"credential_requests_refuse_update","serving":[],"source":"migration 0005 trigger only; PostgreSQL invokes trigger without caller EXECUTE"},{"arguments":"timestamp with time zone","kind":"function","name":"enrollment_lease_live","serving":["EXECUTE"],"source":"enroll/enroll.go, requests/machine_read.go: live enrollment predicates"},{"kind":"table","name":"enrollments","serving":["SELECT","INSERT","UPDATE"],"source":"enroll/enroll.go: enrollment creation, renewal, adoption and revocation; store/grantlog.go: work-pool join"},{"kind":"table","name":"grants","serving":["SELECT","INSERT","UPDATE"],"source":"requests/machine_read.go: insertGrant; machine_state.go and revoke_approver.go: release/revoke; enroll/enroll.go: moveGrants"},{"arguments":"","kind":"function","name":"guard_person_replacement_generations","serving":[],"source":"migration 0047 trigger only"},{"arguments":"","kind":"function","name":"guard_person_signin_approve","serving":[],"source":"migration 0055 trigger only"},{"arguments":"","kind":"function","name":"guard_person_signin_approve_request","serving":[],"source":"migration 0055 trigger only"},{"arguments":"","kind":"function","name":"guard_replaced_person_subjects","serving":[],"source":"migration 0047 trigger only"},{"kind":"table","name":"launcher_credentials","serving":["SELECT","INSERT","UPDATE"],"source":"enroll/enroll.go: IssueTokenLoginTx UPSERT and LOCK TABLE ROW EXCLUSIVE, endLiveCredential; oauthstore/store.go: LockCredential FOR NO KEY UPDATE"},{"kind":"table","name":"nats_cutover","serving":["SELECT","INSERT","UPDATE"],"source":"natshold/store.go: Cutovers SELECT and PutCutover UPSERT"},{"kind":"table","name":"nats_hold","serving":["SELECT","INSERT","UPDATE"],"source":"natshold/store.go: Row, Move and Restore, row locks and compare-and-swap"},{"kind":"table","name":"nats_hold_log","serving":["SELECT","INSERT"],"source":"natshold/store.go: logIn and Move/Restore append"},{"kind":"table","name":"nats_hold_record_deletes","serving":["SELECT","INSERT","UPDATE"],"source":"natshold/store.go: DeleteCohort tombstone UPSERT and Records SELECT"},{"kind":"table","name":"nats_hold_records","serving":["SELECT","INSERT","UPDATE","DELETE"],"source":"natshold/store.go: PutRecord INSERT/UPDATE, DeleteCohort DELETE and Records SELECT"},{"kind":"table","name":"oauth_access_tokens","serving":["SELECT","INSERT","UPDATE","DELETE"],"source":"oauthstore/store.go: CreateAccessTokenSession, GetAccessTokenSession, RevokeAccessToken, DeleteAccessTokenSession and sweeper"},{"kind":"table","name":"oauth_device_codes","serving":["SELECT","INSERT","UPDATE","DELETE"],"source":"oauthstore/store.go: CreateDeviceCodeSession, getDevice, UpdateDeviceCodeSession and sweeper"},{"kind":"table","name":"oauth_dpop_nonces","serving":["SELECT","INSERT","UPDATE","DELETE"],"source":"oauthstore/store.go: CreateDPoPNonce UPSERT, IsDPoPNonceValid and sweepStatements DELETE"},{"kind":"table","name":"oauth_dpop_proofs","serving":["SELECT","INSERT","UPDATE","DELETE"],"source":"oauthstore/store.go: CheckAndSetDPoPProofUsed UPSERT with expiry predicate RETURNING, sweepStatements DELETE"},{"kind":"table","name":"oauth_exchange_jtis","serving":["SELECT","INSERT","UPDATE","DELETE"],"source":"oauthstore/exchange.go: SetTokenExchangeCustomJWT UPSERT with expiry predicate RETURNING; oauthstore/store.go: sweepStatements DELETE"},{"kind":"table","name":"oauth_narrowed_access_tokens","serving":["SELECT","INSERT","UPDATE","DELETE"],"source":"oauthstore/store.go: insertNarrowedToken, GetAccessTokenSession, RevokeAccessToken, DeleteAccessTokenSession and sweeper"},{"kind":"table","name":"oauth_pod_sessions","serving":["SELECT","INSERT","UPDATE","DELETE"],"source":"oauthstore/exchange.go: RegisterPodSession, lockPodSession and release; oauthstore/store.go: sweeper"},{"kind":"table","name":"oauth_provider_secret","serving":["SELECT","INSERT"],"source":"oauthstore/store.go: Secret INSERT ON CONFLICT DO NOTHING followed by SELECT"},{"kind":"table","name":"oauth_refresh_tokens","serving":["SELECT","INSERT","UPDATE","DELETE"],"source":"oauthstore/store.go: CreateRefreshTokenSession, RotateRefreshToken FOR UPDATE, RevokeRefreshToken, DeleteRefreshTokenSession and sweep"},{"kind":"table","name":"oauth_session_bindings","serving":["SELECT","INSERT","UPDATE","DELETE"],"source":"oauthstore/exchange.go: BindSession SELECT FOR UPDATE/INSERT/UPDATE and ReserveSessions UPSERT; oauthstore/store.go: sweepStatements DELETE"},{"kind":"table","name":"person_member_kind","serving":["SELECT","INSERT","UPDATE"],"source":"store/person_standing.go: keepMemberKindSQL UPSERT and KeptMemberKind SELECT"},{"kind":"table","name":"person_replacement_generations","serving":["SELECT","INSERT","UPDATE"],"source":"store/person_subject.go: RecordReplacedSubjectTx monotonic UPSERT and generation SELECT"},{"kind":"table","name":"person_signin_approve_requests","serving":["SELECT","INSERT","UPDATE"],"source":"store/person_signin_approve.go: openSignInApprove INSERT, LookupSignInApprove SELECT, DecideSignInApproveTx FOR UPDATE and decision UPDATE"},{"kind":"table","name":"person_signins","serving":["SELECT","INSERT","UPDATE","DELETE"],"source":"store/person_signin.go: PersonSignIns SELECT, RecordPersonSignIn UPSERT and EndUnrecorded DELETE, RevokePersonSignInTx FOR NO KEY UPDATE"},{"kind":"table","name":"person_standing","serving":["SELECT","INSERT","UPDATE"],"source":"store/person_standing.go: keepPersonStandingSQL UPSERT and PersonStanding"},{"kind":"table","name":"pod_session_registrars","serving":["SELECT","INSERT"],"source":"oauthstore/exchange.go: bindPodSessionName INSERT ON CONFLICT DO NOTHING and holder SELECT"},{"kind":"table","name":"project_standing","serving":["SELECT","INSERT","UPDATE","DELETE"],"source":"store/project_standing.go: keepProjectStandingSQL UPSERT, ProjectStanding and bounded prune"},{"kind":"table","name":"proof_jtis","serving":["SELECT","INSERT","DELETE"],"source":"enroll/enroll.go: Replay INSERT ON CONFLICT DO NOTHING and cleanup DELETE WHERE expires_at reads expiry"},{"arguments":"","kind":"function","name":"refuse_audit_change","serving":[],"source":"migration 0054 trigger only"},{"arguments":"","kind":"function","name":"refuse_dispatch_scopes_change","serving":[],"source":"migration 0053 trigger only"},{"arguments":"","kind":"function","name":"refuse_recorded_account_change","serving":[],"source":"migration 0048 trigger only"},{"kind":"table","name":"replaced_person_subjects","serving":["SELECT","INSERT","UPDATE","DELETE"],"source":"store/person_subject.go: LockPersonAs SELECT and RecordReplacedSubjectTx UPSERT/marked DELETE; guard_replaced_person_subjects reads rows as invoker"},{"kind":"table","name":"request_secrets","serving":["SELECT","INSERT","UPDATE"],"source":"requests/machine_state.go: insertRequest and decidedUnder approved digest/kind UPDATE; requests/airlock.go: proxy-delivery UPDATE; store/grantlog.go: work-pool joins"},{"kind":"table","name":"requests","serving":["SELECT","INSERT","UPDATE"],"source":"requests/machine_state.go: create/decide; store/pending_requests.go: end; enroll/enroll.go: adoption UPDATE"},{"kind":"table","name":"result_grants","serving":["SELECT","INSERT","DELETE"],"source":"oauthstore/result_grants.go: CreateResultGrant and ResultGrants.live; oauthstore/store.go: sweepStatements DELETE"},{"kind":"table","name":"signin_status","serving":["SELECT","INSERT","UPDATE"],"source":"store/signin_status.go: SignInStatus and status UPSERTs"},{"kind":"table","name":"withheld_secrets","serving":["SELECT","INSERT","DELETE"],"source":"requests/revoke_approver.go: withholdWriteQuery; enroll/enroll.go: adoption DELETE RETURNING / INSERT; requests/withheld.go: release"}],"parameter_acl_rules":{"explicit_application_grants":[],"public_delegated_setting_grants":[]},"roles":[{"bypassrls":false,"createdb":false,"createrole":false,"login":false,"memberships":[],"name":"cipher_migrate","replication":false,"superuser":false},{"bypassrls":false,"createdb":false,"createrole":false,"login":false,"memberships":[],"name":"cipher_serving","replication":false,"superuser":false}],"schema":{"compatibility":["USAGE"],"identity":"public","migration":["USAGE","CREATE"],"owner":"administrator","public":[],"serving":["USAGE"]},"schema_binding":{"allowed_fixture_targets":["broker_test"],"from":"public","other_substitutions":false},"security_definer_allowlist":[],"serving_role":"cipher_serving","session_operations":["LISTEN/NOTIFY use database CONNECT and no additional object grant","request, work and listener pools use the same serving role"],"source_schema":"public"}$cipher_policy$::jsonb;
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
