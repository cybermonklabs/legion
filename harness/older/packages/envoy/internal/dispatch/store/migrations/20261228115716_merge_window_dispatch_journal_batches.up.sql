-- Drain the oldest pending Dispatch changes by primary key and resolve each issue once per batch.
-- Keep both function signatures so the previous release uses the same bounded journal during the roll.
-- A full batch wakes the evaluator even if none of its changes names an open pull request.
create or replace function merge_window_journal_claimed_dispatch_changes(p_claim_repos text[]) returns void language sql as $$
    with picked as materialized (
        select ctid from merge_window_dispatch_changes order by id limit 500 for update skip locked
    ), taken as (
        delete from merge_window_dispatch_changes
        where ctid = any(array(select ctid from picked))
        returning issue, repo, number, kind, source_id, changed_at
    ), issues as materialized (
        select distinct issue from taken where issue is not null
    ), config as (
        select array(select lower(unnest(p_claim_repos))) as repos
    ), issue_pulls as materialized (
        select i.issue, p.repo, p.number, p.head
        from issues i cross join config c cross join lateral merge_window_issue_pulls(i.issue, c.repos) p
    ), written as (
        insert into merge_window_events (repo, number, head, kind, source, source_id, event_at)
        select p.repo, p.number, p.head, t.kind, 'dispatch', t.source_id, t.changed_at
        from taken t join issue_pulls p on p.issue = t.issue
        union
        select w.repo, h.number, h.head_sha, t.kind, 'dispatch', t.source_id, t.changed_at
        from taken t
        join pull_request_heads h on lower(h.repo) = lower(t.repo) and h.number = t.number and h.state = 'open'
        join merge_window_repositories w on lower(w.repo) = lower(h.repo)
        where t.issue is null
        on conflict do nothing
    )
    select pg_notify('dispatch_merge_window', '') where (select count(*) from taken) = 500
$$;
