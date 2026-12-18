-- The decided history the broker's read-plan tests hold their block bounds on, in plain SQL:
-- storetest.SeedBulkHistory runs this file through pgx on a test store, and
-- packages/envoy/scripts/pending-cap-check.sh runs it with psql on a real-process stack's broker
-- database, so the plan tests and the stack measure one corpus.
--
-- The caller first writes the table hot_history_template, one row: approver, the login whose
-- reads are measured, and enrollment_id, an enrollment the store already holds. 9,999 new session
-- enrollments copy that enrollment's operator and launcher credential, so the history has 10,000
-- enrollments with it, and 1,000,000 historical secret requests are spread over them in turn,
-- each granted, with its one request secret and its grant. One historical record in ten names the
-- template's approver, so that approver has 100,000 decided records behind whatever it waits on;
-- the others name history@example.com. Every historical record was made two days ago and passed
-- its deadline a day ago; a quarter of the requests carry a 12-hour lifetime and were made an hour
-- before migration 13 applied, the rest a 15-minute one, made a day ago; every grant expired an
-- hour ago, and every second one was revoked by the broker. The scratch tables
-- hot_history_template, hot_enrollments and hot_history stay in the database.
--
-- It writes some five million rows and runs for minutes, in one transaction: pgx sends a statement
-- list it is given no arguments for as one simple query, and pending-cap-check.sh runs psql with
-- --single-transaction.
create table hot_enrollments as select 1 as i,enrollment_id as id from hot_history_template
 union all select i,gen_random_uuid() as id from generate_series(2,10000) i;
insert into enrollments (id,kind,runtime_id,operator,thumbprint,launcher_credential_id,lease_expires_at)
 with template_enrollment as (select operator,launcher_credential_id from enrollments
  where id=(select t.enrollment_id from hot_history_template t))
 select h.id,'session','hot-history-'||h.i,e.operator,h.id::text,e.launcher_credential_id,now()+interval '1 day'
 from hot_enrollments h cross join template_enrollment e
 where h.i>1;
create table hot_history as select g.i,h.id as enrollment_id,gen_random_uuid() as request_id,gen_random_uuid() as grant_id
 from generate_series(1,1000000) g(i) join hot_enrollments h on h.i=1+((g.i-1)%10000);
insert into credential_requests (id,body,kind,approver,enrollment_id,expires_at,created_at)
 select replace(request_id::text,'-','')||replace(grant_id::text,'-',''),'historical','agent_secret',
 case when i%10=0 then (select t.approver from hot_history_template t) else 'history@example.com' end,
 enrollment_id,now()-interval '1 day',now()-interval '2 days' from hot_history;
insert into requests (id,enrollment_id,record_id,reason,state,rules_version,lifetime_seconds,created_at)
 select request_id,enrollment_id,replace(request_id::text,'-','')||replace(grant_id::text,'-',''),'hot-history','granted','v1',case when i%4=0 then 43200 else 900 end,
 case when i%4=0 then (select m.applied_at from broker_schema_migrations m where m.version=13)-interval '1 hour' else now()-interval '1 day' end from hot_history;
insert into request_secrets (request_id,name,decision,source) select request_id,'HISTORY_KEY','automatic','memory' from hot_history;
insert into grants (id,request_id,enrollment_id,created_at,expires_at,revoked_at,revoked_by)
 select grant_id,request_id,enrollment_id,now()-i*interval '1 millisecond',now()-interval '1 hour',
 case when i%2=0 then now() end,case when i%2=0 then 'broker' end from hot_history;
