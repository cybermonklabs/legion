package store

import (
	"fmt"
	"testing"
)

type rightsOperation struct {
	Privilege string
	Setup     string
	SQL       string
}

// These are operation witnesses, not a second grant registry: the policy decides
// which rows run, and an absent or surplus witness fails the coverage assertion.
// Inserts use the production column sets and valid fixture values. Updates keep
// recorded-account/scope fields unchanged. Every statement really executes in
// PostgreSQL, including row-lock-only UPDATE requirements and serial defaults.
func servingGrantOperations(t *testing.T, object DatabaseObjectRights) []rightsOperation {
	t.Helper()
	if len(object.Serving) == 0 {
		return nil
	}
	if object.Kind == "function" {
		args := "clock_timestamp()"
		if object.Name == "enrollment_lease_live" {
			args = "clock_timestamp()+interval '1 hour'"
		} else if object.Arguments == "" {
			args = ""
		} else if object.Name == "audit_projection_spans_v1" {
			args = "'1'::xid8,'grant.used',null::uuid,null::uuid,null::uuid,'session:roles-test','{}'::jsonb,'{}'::jsonb"
		}
		return []rightsOperation{{Privilege: "EXECUTE", SQL: "select public." + object.Name + "(" + args + ")"}}
	}
	if object.Kind == "sequence" {
		if object.Name == "audit_id_seq" {
			return []rightsOperation{{Privilege: "USAGE", SQL: `insert into public.audit(kind,actor,detail) values ('grant.used','session:roles-test','{}')`}}
		}
		if object.Name == "credential_request_events_id_seq" {
			return []rightsOperation{{Privilege: "USAGE", Setup: rightsWitnessBase + rightsCredentialRequest, SQL: `insert into public.credential_request_events(record_id,event,actor) values ('roles-record','expired','broker')`}}
		}
		t.Fatalf("no production default witness for %s", object.Identity)
	}
	if object.Name == "broker_schema_migrations" {
		return []rightsOperation{{Privilege: "SELECT", SQL: `select applied_at from public.broker_schema_migrations where version=13`}}
	}
	if object.Name == "audit_generations" {
		return []rightsOperation{{Privilege: "SELECT", SQL: `select state from public.audit_generations limit 1`}}
	}
	if object.Name == "audit_export_cursor" {
		return []rightsOperation{
			{Privilege: "SELECT", SQL: `select phase,last_id from public.audit_export_cursor limit 1`},
			{Privilege: "UPDATE", SQL: `update public.audit_export_cursor set confirmed_object='audit/roles-test',confirmed_object_generation=1 where phase='legacy' and xact_id is null and last_id=0`},
		}
	}
	if object.Name == "audit_facts_backfill" {
		return []rightsOperation{{Privilege: "SELECT", Setup: `insert into public.audit_facts_backfill(source_generation,audit_id,at,facts,frozen_at) select active,9223372036854775807,clock_timestamp(),'{}',clock_timestamp() from public.audit_generation_registry;`, SQL: `select facts from public.audit_facts_backfill where audit_id=9223372036854775807`}}
	}
	if object.Name == "policy_head" {
		return []rightsOperation{
			{Privilege: "SELECT", SQL: `select revision,validated_revision,validated_at from public.policy_head where singleton`},
			{Privilege: "UPDATE", SQL: `update public.policy_head set revision=revision where singleton`},
		}
	}
	witnesses := map[string]struct{ insert, update, delete string }{
		"airlock_placeholders":           {`insert into public.airlock_placeholders(placeholder_sha256,placeholder,grant_id,name,slot) values ('roles-hash','roles-placeholder','00000000-0000-0000-0000-000000000004','ROLES_SECRET','') on conflict(grant_id,name,slot) do nothing`, "", `delete from public.airlock_placeholders where grant_id='00000000-0000-0000-0000-000000000004'`},
		"approve_grants":                 {`insert into public.approve_grants(id,placeholder_sha256,credential_id,subject,session,principal,scopes,extra,entry_digest,expires_at) values ('00000000-0000-0000-0000-000000000011','roles-hash','00000000-0000-0000-0000-000000000001','roles-subject','roles-session','roles-principal','{}','{}',repeat('a',64),now()-interval '1 day')`, "", `delete from public.approve_grants where expires_at<=now()`},
		"audit":                          {`insert into public.audit(kind,actor,detail) values ('grant.used','session:roles-test','{}')`, "", ""},
		"broker_serving":                 {`insert into public.broker_serving(process,last_serving_at,not_serving_after) values ('roles-process',clock_timestamp(),interval '1 minute')`, `update public.broker_serving set last_serving_at=clock_timestamp() where process='roles-process'`, `delete from public.broker_serving where process in(select process from public.broker_serving for update skip locked)`},
		"browser_sessions":               {`insert into public.browser_sessions(secret_hash,login,expires_at) values (decode(repeat('ab',32),'hex'),'roles@example.com',now()+interval '1 day')`, "", `delete from public.browser_sessions where login='roles@example.com'`},
		"credential_request_dismissals":  {`insert into public.credential_request_dismissals(record_id,dismissed_by) values ('roles-record','roles@example.com') on conflict(record_id) do nothing returning dismissed_by,dismissed_at`, "", ""},
		"credential_request_events":      {`insert into public.credential_request_events(record_id,event,actor) values ('roles-record','expired','broker')`, "", ""},
		"credential_requests":            {rightsCredentialRequest, `select id from public.credential_requests where id='roles-record' for no key update`, ""},
		"enrollments":                    {`insert into public.enrollments(id,kind,runtime_id,operator,thumbprint,launcher_credential_id,lease_expires_at) values ('00000000-0000-0000-0000-000000000011','session','roles-other-runtime','roles@example.com','roles-thumb','00000000-0000-0000-0000-000000000001',now()+interval '1 hour')`, `update public.enrollments set lease_expires_at=now()+interval '2 hours' where id='00000000-0000-0000-0000-000000000011'`, ""},
		"grants":                         {`insert into public.grants(id,request_id,enrollment_id,expires_at) values ('00000000-0000-0000-0000-000000000011','00000000-0000-0000-0000-000000000003','00000000-0000-0000-0000-000000000002',now()+interval '1 hour')`, `update public.grants set revoked_at=now(),revoked_by='broker' where id='00000000-0000-0000-0000-000000000011'`, ""},
		"launcher_credentials":           {`insert into public.launcher_credentials(id,operator,host,key_thumbprint,public_jwk,expires_at) values ('00000000-0000-0000-0000-000000000011','roles@example.com','roles-host','roles-other-key','{}',now()+interval '1 day')`, `lock table public.launcher_credentials in row exclusive mode; update public.launcher_credentials set revoked_at=now() where id='00000000-0000-0000-0000-000000000011'`, ""},
		"nats_cutover":                   {`insert into public.nats_cutover(family,state,hold_id,hold_gen,written_at,written_by,sig) values ('session','done','roles-hold',1,now(),'roles-operator','roles-sig')`, `update public.nats_cutover set state='rolled_back' where family='session'`, ""},
		"nats_hold":                      {`insert into public.nats_hold(id,gen,phase,hold_id,reason,updated_at,updated_by,signed_at,sig) values (1,1,'released','roles-hold','roles test',now(),'roles-operator',now(),'roles-sig')`, `update public.nats_hold set gen=gen+1,phase='prepare' where id=1`, ""},
		"nats_hold_log":                  {`insert into public.nats_hold_log(gen,phase,hold_id,reason,written_at,written_by,signed_at,sig) values (1,'released','roles-hold','roles test',now(),'roles-operator',now(),'roles-sig')`, "", ""},
		"nats_hold_record_deletes":       {`insert into public.nats_hold_record_deletes(hold_id,kind,key,gen,deleted_at,sig) values ('roles-hold','cohort','roles-key',1,now(),'roles-sig')`, `insert into public.nats_hold_record_deletes(hold_id,kind,key,gen,deleted_at,sig) values ('roles-hold','cohort','roles-key',2,now(),'roles-next-sig') on conflict(hold_id,kind,key) do update set gen=excluded.gen,deleted_at=excluded.deleted_at,sig=excluded.sig`, ""},
		"nats_hold_records":              {`insert into public.nats_hold_records(hold_id,kind,key,value,gen,written_at,sig) values ('roles-hold','cohort','roles-key','{}',1,now(),'roles-sig')`, `update public.nats_hold_records set value='{"changed":true}',gen=gen+1,written_at=now() where hold_id='roles-hold' and kind='cohort' and key='roles-key'`, `delete from public.nats_hold_records where hold_id='roles-hold' and kind='cohort'`},
		"oauth_access_tokens":            {`insert into public.oauth_access_tokens(signature,request_id,request,expires_at) values ('roles-token','roles-request','{}',now()-interval '1 day')`, `update public.oauth_access_tokens set active=false where request_id='roles-request' and active`, `delete from public.oauth_access_tokens where expires_at<=now()`},
		"oauth_device_codes":             {`insert into public.oauth_device_codes(signature,user_code_signature,request,status,expires_at) values ('roles-code','roles-user-code','{}',0,now()-interval '1 day')`, `update public.oauth_device_codes set status=1 where signature='roles-code'`, `delete from public.oauth_device_codes where expires_at<now()-interval '1 hour'`},
		"oauth_dpop_nonces":              {`insert into public.oauth_dpop_nonces(nonce,expires_at) values ('roles-nonce',now()-interval '1 day')`, `insert into public.oauth_dpop_nonces(nonce,expires_at) values ('roles-nonce',now()+interval '1 day') on conflict(nonce) do update set expires_at=excluded.expires_at`, `delete from public.oauth_dpop_nonces where expires_at<=now()`},
		"oauth_dpop_proofs":              {`insert into public.oauth_dpop_proofs(jti,htu,expires_at) values ('roles-jti','https://roles.example',now()-interval '1 day')`, `insert into public.oauth_dpop_proofs(jti,htu,expires_at) values ('roles-jti','https://roles.example',now()+interval '1 day') on conflict(jti,htu) do update set expires_at=excluded.expires_at where oauth_dpop_proofs.expires_at<=now() returning true`, `delete from public.oauth_dpop_proofs where expires_at<=now()`},
		"oauth_exchange_jtis":            {`insert into public.oauth_exchange_jtis(jti,expires_at) values ('roles-jti',now()-interval '1 day')`, `insert into public.oauth_exchange_jtis(jti,expires_at) values ('roles-jti',now()+interval '1 day') on conflict(jti) do update set expires_at=excluded.expires_at where oauth_exchange_jtis.expires_at<=now() returning true`, `delete from public.oauth_exchange_jtis where expires_at<=now()`},
		"oauth_narrowed_access_tokens":   {`insert into public.oauth_narrowed_access_tokens(signature,request_id,request,expires_at,jwk_thumbprint) values ('roles-token','roles-request','{}',now()-interval '1 day','roles-key')`, `update public.oauth_narrowed_access_tokens set active=false where request_id='roles-request' and active`, `delete from public.oauth_narrowed_access_tokens where expires_at<=now()`},
		"oauth_pod_sessions":             {`insert into public.oauth_pod_sessions(pod_uid,session,expires_at) values ('roles-pod','roles-session',now()-interval '1 day')`, `update public.oauth_pod_sessions set released_at=now() where pod_uid='roles-pod' and session='roles-session'`, `delete from public.oauth_pod_sessions where expires_at<=now()`},
		"oauth_provider_secret":          {`insert into public.oauth_provider_secret(secret) values (decode(repeat('ab',32),'hex')) on conflict do nothing`, "", ""},
		"oauth_refresh_tokens":           {`insert into public.oauth_refresh_tokens(signature,request_id,request,expires_at) values ('roles-refresh','roles-request','{}',now()-interval '1 day')`, `update public.oauth_refresh_tokens set active=false where request_id='roles-request'`, `delete from public.oauth_refresh_tokens where signature='roles-refresh'`},
		"oauth_session_bindings":         {`insert into public.oauth_session_bindings(session,principal,expires_at) values ('roles-session','roles-principal',now()-interval '1 day')`, `update public.oauth_session_bindings set expires_at=now()+interval '1 day' where session='roles-session'`, `delete from public.oauth_session_bindings where expires_at<=now()`},
		"onepassword_requests":           {`insert into public.onepassword_requests(hour,requests,describe_requests) values (date_trunc('hour',now()),1,0)`, `insert into public.onepassword_requests(hour,requests,describe_requests) values (date_trunc('hour',now()),1,0) on conflict(hour) do update set requests=onepassword_requests.requests+excluded.requests,describe_requests=onepassword_requests.describe_requests+excluded.describe_requests`, `delete from public.onepassword_requests where hour<now()+interval '1 hour'`},
		"person_member_kind":             {`insert into public.person_member_kind(person,member_kind,as_of) values ('roles@example.com','member',now())`, `update public.person_member_kind set member_kind='guest',as_of=clock_timestamp() where person='roles@example.com'`, ""},
		"person_replacement_generations": {`insert into public.person_replacement_generations(person,session_generation) values ('roles@example.com',1)`, `insert into public.person_replacement_generations(person,session_generation) values ('roles@example.com',2) on conflict(person) do update set session_generation=excluded.session_generation where excluded.session_generation>person_replacement_generations.session_generation`, ""},
		"person_signin_approve_requests": {`insert into public.person_signin_approve_requests(id,person,thumbprint,code,expires_at) values (repeat('a',64),'roles@example.com',repeat('A',43),'ABCD-EFGH',now()+interval '1 hour')`, `select person,thumbprint,code,state from public.person_signin_approve_requests where id=repeat('a',64) for update`, ""},
		"person_signins":                 {`insert into public.person_signins(person,thumbprint,machine_account) values ('roles@example.com',repeat('A',43),'roles-machine@example.com')`, `insert into public.person_signins(person,thumbprint,machine_account) values ('roles@example.com',repeat('A',43),'roles-machine@example.com') on conflict(person,thumbprint) do update set last_used_at=now() where person_signins.revoked_at is null`, `delete from public.person_signins where person='roles@example.com' and thumbprint=repeat('A',43) and revoked_at is null and subject is null and machine_account='roles-machine@example.com'`},
		"person_standing":                {`insert into public.person_standing(person,held,answered_at) values ('roles@example.com',true,now())`, `update public.person_standing set held=false,answered_at=clock_timestamp() where person='roles@example.com'`, ""},
		"pod_session_registrars":         {`insert into public.pod_session_registrars(session_name,registrar) values ('roles-session','roles-registrar') on conflict(session_name) do nothing`, `update public.pod_session_registrars set verified_account='roles@example.com',verified_issuer='https://issuer.example' where session_name='roles-session' and registrar='roles-registrar'`, ""},
		"policy_revisions":               {`insert into public.policy_revisions(snapshot_digest,profile_generation,profile_file_digest,configuration_digest,descriptor_version,snapshot) values ('roles-digest',0,'roles-file','roles-configuration',1,'{}') returning revision`, "", ""},
		"project_standing":               {`insert into public.project_standing(person,project,visibility,visible,asked_at) values ('roles@example.com','EXAMPLE','public',true,now()-interval '1 day')`, `update public.project_standing set visible=false,asked_at=clock_timestamp() where person='roles@example.com' and project='EXAMPLE'`, `delete from public.project_standing where project='EXAMPLE' and person<>'' and asked_at<now()`},
		"proof_jtis":                     {`insert into public.proof_jtis(jti,expires_at) values ('roles-proof',now()-interval '1 day') on conflict(jti) do nothing`, "", `delete from public.proof_jtis where expires_at<now()`},
		"replaced_person_subjects":       {`insert into public.replaced_person_subjects(person,issuer,subject,session_generation) values ('roles@example.com','https://issuer.example','roles-subject',1)`, `insert into public.replaced_person_subjects(person,issuer,subject,session_generation) values ('roles@example.com','https://issuer.example','roles-subject',2) on conflict(person,issuer,subject) do update set session_generation=greatest(replaced_person_subjects.session_generation,excluded.session_generation)`, `select set_config('broker.replaced_subject_delete',jsonb_build_array(pg_current_xact_id()::text,'roles@example.com','https://issuer.example','roles-subject')::text,true); delete from public.replaced_person_subjects where person='roles@example.com' and issuer='https://issuer.example' and subject='roles-subject'`},
		"request_secrets":                {`insert into public.request_secrets(request_id,name,decision,source) values ('00000000-0000-0000-0000-000000000003','ROLES_SECRET','automatic','roles-source')`, `update public.request_secrets set airlock_digest='roles-approved-digest' where request_id='00000000-0000-0000-0000-000000000003' and name='ROLES_SECRET'`, ""},
		"requests":                       {`insert into public.requests(id,enrollment_id,reason,state,rules_version,lifetime_seconds) values ('00000000-0000-0000-0000-000000000011','00000000-0000-0000-0000-000000000002','roles test','pending','roles-v1',3600)`, `update public.requests set state='expired',decided_at=now(),decided_by='broker' where id='00000000-0000-0000-0000-000000000011'`, ""},
		"result_grants":                  {`insert into public.result_grants(id,placeholder_sha256,subject,session,principal,scopes,extra,entry_digest,expires_at) values ('00000000-0000-0000-0000-000000000011','roles-hash','roles-subject','roles-session','roles-principal','{}','{}',repeat('a',64),now()-interval '1 day')`, "", `delete from public.result_grants where expires_at<=now()`},
		"signin_status":                  {`insert into public.signin_status(only_row,last_sign_in_at) values (true,now())`, `insert into public.signin_status(only_row,last_sign_in_at) values (true,clock_timestamp()) on conflict(only_row) do update set last_sign_in_at=excluded.last_sign_in_at`, ""},
		"withheld_secrets":               {`insert into public.withheld_secrets(enrollment_id,name) values ('00000000-0000-0000-0000-000000000002','ROLES_SECRET') on conflict do nothing`, "", `delete from public.withheld_secrets where enrollment_id='00000000-0000-0000-0000-000000000002' returning name,created_at`},
	}
	witness, ok := witnesses[object.Name]
	if !ok {
		t.Fatalf("no production operation witness for %s", object.Identity)
	}
	base := rightsWitnessBase
	if object.Name == "credential_request_events" || object.Name == "credential_request_dismissals" {
		base += rightsCredentialRequest
	}
	if object.Name == "person_signin_approve_requests" {
		base += rightsPersonSignIn
	}
	var operations []rightsOperation
	privileges := []string{"SELECT", "INSERT"}
	if witness.update != "" {
		privileges = append(privileges, "UPDATE")
	}
	if witness.delete != "" {
		privileges = append(privileges, "DELETE")
	}
	for _, privilege := range privileges {
		operation := rightsOperation{Privilege: privilege, Setup: base}
		switch privilege {
		case "SELECT":
			operation.Setup += witness.insert + ";"
			operation.SQL = fmt.Sprintf("select to_jsonb(witness_row) from public.%s witness_row limit 1", object.Name)
		case "INSERT":
			operation.SQL = witness.insert
		case "UPDATE":
			operation.Setup += witness.insert + ";"
			operation.SQL = witness.update
		case "DELETE":
			operation.Setup += witness.insert + ";"
			operation.SQL = witness.delete
		}
		if operation.SQL == "" {
			t.Fatalf("missing %s operation for %s", privilege, object.Identity)
		}
		operations = append(operations, operation)
	}
	return operations
}

const rightsCredentialRequest = `insert into public.credential_requests(id,body,kind,approver,expires_at) values ('roles-record','roles-body','agent_secret','roles@example.com',now()+interval '1 hour');`
const rightsPersonSignIn = `insert into public.person_signins(person,thumbprint,machine_account) values ('roles@example.com',repeat('A',43),'roles-machine@example.com');`
const rightsWitnessBase = `
insert into public.launcher_credentials(id,operator,host,key_thumbprint,public_jwk,expires_at) values ('00000000-0000-0000-0000-000000000001','roles@example.com','roles-host','roles-key','{}',now()+interval '1 day');
insert into public.enrollments(id,kind,runtime_id,operator,thumbprint,launcher_credential_id,lease_expires_at) values ('00000000-0000-0000-0000-000000000002','session','roles-runtime','roles@example.com','roles-thumb','00000000-0000-0000-0000-000000000001',now()+interval '1 hour');
insert into public.requests(id,enrollment_id,reason,state,rules_version,lifetime_seconds) values ('00000000-0000-0000-0000-000000000003','00000000-0000-0000-0000-000000000002','roles test','granted','roles-v1',3600);
insert into public.grants(id,request_id,enrollment_id,expires_at) values ('00000000-0000-0000-0000-000000000004','00000000-0000-0000-0000-000000000003','00000000-0000-0000-0000-000000000002',now()+interval '1 hour');
`
