\set ON_ERROR_STOP on
\timing on
set synchronous_commit = off;
begin;
with want(status, total) as (values ('triage',250),('icebox',350),('backlog',700),('todo',450),('in_progress',300),('testing',100),('needs_review',100),('retro',50),('done',600)),
have as (select status, count(*)::int as held from issues where project_key = 'CORE' group by 1),
fresh as (
  select w.status, n, row_number() over (order by md5(w.status || n)) + (select max(number) from issues where project_key = 'CORE') as number
  from want w left join have h using (status) cross join lateral generate_series(1, greatest(0, w.total - coalesce(h.held, 0))) n
), old as (select key, row_number() over (order by number) - 1 as place from issues where project_key = 'CORE' and status <> 'done' and parent_key is null and number <= 200)
insert into issues (key, project_key, number, title, status, closed_at, created_by, rank, priority, labels, parent_key)
select 'CORE-' || number, 'CORE', number,
  (array['parser','lexer','cache','deploy','ledger','audit','roster','index','pager','lemma'])[1 + number % 10] || ' work ' || status || ' filled ' || number,
  status, case when status = 'done' then now() end, '{"kind":"user","id":"ada@example.com"}',
  'm' || lpad(((number * 7919) % 100000)::text, 5, '0') || '5',
  case when number % 3 = 0 then number % 4 end,
  case when status = 'todo' and n % 3 = 0 then array['legion'] when number % 11 = 0 then array['docs'] else '{}'::text[] end,
  case when number % 7 = 0 then (select key from old where place = fresh.number % (select count(*) from old)) end
from fresh;
insert into issues (key, project_key, number, title, status, closed_at, created_by, rank, priority)
select p || '-' || number, p, number, 'proof ' || n, status, case when status = 'done' then now() end,
  '{"kind":"user","id":"ada@example.com"}', 'm' || lpad(((n * 7919) % 100000)::text, 5, '0') || '5', case when n % 4 = 0 then n % 3 end
from (
  select n, p, status, row_number() over (partition by p order by n) as number from (
    select n, case when n % 5 < 3 then 'LEAN' else 'ROCQ' end as p,
      case when n % 7 in (0) or (n % 35 in (1, 2)) then (array['backlog','todo','in_progress','testing','needs_review','icebox','triage'])[1 + (n / 7) % 7] else 'done' end as status
    from generate_series(0, 4999) n) s) f;
update projects p set next_number = greatest(p.next_number, (select max(number) + 1 from issues i where i.project_key = p.key)) where key in ('CORE','LEAN','ROCQ');
commit;
begin;
insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select 'issue', key, 'advances', 'priority', 'verify', now(), '{"kind":"user","id":"ada@example.com"}',
  coalesce((select max(source_event) from priority_tuples), 0), true
from issues where project_key in ('LEAN', 'ROCQ');
commit;
select project_key, status = 'done' as done, count(*) from issues group by 1, 2 order by 1, 2;
select count(*) as members, count(*) filter (where status = 'done') as done from priority_members where priority_id = 'verify';
analyze;
