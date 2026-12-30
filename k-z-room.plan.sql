/*
beside any commit: this only reads how much room the added comments have
*/
\pset pager off
\timing on
select min(created_at) as first, max(created_at) as newest from public.events \gset
\set t0 '(select ''2026-11-09T10:09:20.827277Z''::timestamptz as earliest, ''':first'''::timestamptz as first, ''':newest'''::timestamptz as newest) t0'
\echo first event, earliest past time inside the history, newest event
select first, earliest, earliest - first as room, newest from :t0;
\echo what stands and was replaced before the earliest past time, by kind
select v.kind, count(*) as versions, count(*) filter (where exists (select from public.search_text_versions n where n.kind = v.kind and n.id = v.id and n.event_seq > v.event_seq and n.started_at <= earliest)) as replaced, count(distinct v.id) as ids, min(v.started_at) as first, max(v.started_at) as last from public.search_text_versions v, :t0 where v.started_at <= earliest group by 1 order by 1;
\echo events and issues before the earliest past time
select (select count(*) from public.events where created_at <= earliest) as events, (select count(*) from public.issues where created_at <= earliest) as issues, (select count(*) from public.comments where created_at <= earliest) as comments, (select max(id) from public.events where created_at <= earliest) as last_event_id, (select max(event_seq) from public.search_text_versions where started_at <= earliest) as last_event_seq from :t0;
\echo comments of an issue: the largest ten, now and at the earliest past time
with n as (select c.issue_key, count(*) as now_n, count(*) filter (where c.created_at <= earliest) as then_n from public.comments c, :t0 where c.issue_key is not null group by 1) select row_number() over (order by now_n desc), md5(issue_key) as issue, now_n, then_n from n order by now_n desc limit 10;
\echo room below the largest issue, over the issues made before the earliest past time
with n as (select i.key, (select count(*) from public.comments c where c.issue_key = i.key) as now from public.issues i, :t0 where i.created_at <= earliest), m as (select max(now) as largest from n) select count(*) as issues, largest, percentile_disc(array[0.5, 0.9, 0.99]) within group (order by now) as spread, sum(largest - now) as room, count(*) filter (where now <= 60) as issues_up_to_60 from n, m group by largest;
\echo projects of the comments now
select project_key, count(*) from public.search_text_versions where kind = 'comment' group by 1 order by 2 desc limit 8;
