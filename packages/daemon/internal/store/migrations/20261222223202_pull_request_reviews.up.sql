-- Keep each pull request's review submissions and dismissals apart from the decision the round
-- displays. A round records its start and, at a rejoin, the author and head of the held approval.
-- The record adopts the old decision and dismissal IDs before it first replaces the display.
--
-- For the project going back, copy dismissal IDs and the latest deciding review order into
-- the fields the older release reads. Drop its former direct-review replay: it is not maintained
-- while this release runs. Keep the displayed decisions and the schema. On roll forward the
-- record adopts again from the older release's writes.
--
-- with restored as (
--   select p.repo, p.number, seen.review_id, seen.submitted_at,
--     array(select id from unnest(p.dismissed_review_ids) as old(id)
--       union select f.review_id from pull_request_reviews f
--         where f.repo = p.repo and f.number = p.number and f.dismissed and f.review_id > 0
--       order by id) as dismissal_ids
--   from pull_requests p join issues i on i.key = p.issue
--   left join lateral (
--     select f.review_id, f.submitted_at from pull_request_reviews f
--     where f.repo = p.repo and f.number = p.number and f.review_id > 0
--       and (f.can_write or exists (select 1 from submitted_reviews s
--         where lower(s.repo) = lower(f.repo) and s.number = f.number and s.review_id = f.review_id))
--       and case when f.submitted_at is not null and p.review_seen_at <> '0001-01-01 00:00:00+00'
--         then (f.submitted_at, f.review_id) > (p.review_seen_at, p.review_seen)
--         else f.review_id > p.review_seen end
--     order by f.submitted_at desc nulls last, f.review_id desc limit 1) seen on true
--   where i.project = '<PROJECT>' and (p.direct_review is not null or p.review_facts_adopted or exists (
--     select 1 from pull_request_reviews f where f.repo = p.repo and f.number = p.number))
-- ), refreshed as (
--   update pull_requests p set dismissed_review_ids = r.dismissal_ids,
--     review_seen = coalesce(r.review_id, p.review_seen),
--     review_seen_at = case when r.review_id is null then p.review_seen_at
--       else coalesce(r.submitted_at, '0001-01-01 00:00:00+00') end,
--     direct_review = null, review_facts_adopted = false
--   from restored r where p.repo = r.repo and p.number = r.number
--   returning p.repo, p.number
-- ), forgotten as (
--   delete from pull_request_reviews f using refreshed p where f.repo = p.repo and f.number = p.number
-- )
-- update plan_tasks t set review_round_started_at = null, review_round_held = null
-- where (t.review_round_started_at is not null or t.review_round_held is not null)
--   and coalesce((select i.project from issues i where i.key = t.issue), split_part(t.issue, '-', 1)) = '<PROJECT>';
create table pull_request_reviews (
  repo text not null,
  number integer not null,
  review_id bigint not null check (review_id >= 0),
  author text not null,
  state text not null check (state in ('approved', 'changes_requested') or (state = '' and dismissed)),
  commit_id text not null,
  body text not null,
  submitted_at timestamptz,
  recorded_at timestamptz not null,
  can_write boolean not null,
  dismissed boolean not null,
  body_truncated boolean not null default false,
  legacy boolean not null default false,
  primary key (repo, number, review_id),
  foreign key (repo, number) references pull_requests (repo, number) on delete cascade on update cascade
);
create unique index pull_request_reviews_lower_repo_number_id on pull_request_reviews (lower(repo), number, review_id);
create trigger pull_request_reviews_tree_fence after insert or update or delete on pull_request_reviews
  for each row execute function legion_tree_fence('pull_request', 'repo', 'number');
create trigger pull_request_reviews_truncate_fence before truncate on pull_request_reviews
  for each statement execute function legion_tree_fence();

alter table pull_requests add column review_facts_adopted boolean not null default false;
alter table plan_tasks add column review_round_started_at timestamptz, add column review_round_held jsonb;
