\set ON_ERROR_STOP on
begin;
update issues set created_at = now() - (number * interval '7 minutes') - interval '10 days' where project_key in ('CORE','LEAN','ROCQ');
update issues set closed_at = now() - ((number * 7919) % 129600) * interval '1 minute' where status = 'done';
update issues set rank = (select min(rank) from issues where project_key = 'CORE' and status = 'backlog')
 where key in (select key from issues where project_key = 'CORE' and status = 'backlog' order by number desc limit 20);
commit;
select project_key, status, count(*) from issues group by 1, 2 order by 1, 2;
