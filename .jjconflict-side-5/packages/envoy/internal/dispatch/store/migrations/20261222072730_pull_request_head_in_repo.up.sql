-- Use one head-repository rule for check applicability in the merge gate, the
-- results route and check settlement. A claim's read takes precedence over the
-- window's read. Resolve the repository spelling in the window's repository
-- table, then read the facts by their key. Without that repository row its old
-- window facts do not count. Where neither source knows, use the stored branch.
-- An image rollback does not need the down migration: the previous release
-- still calls merge_bot_claimed_heads unchanged. Run the down only after no
-- process of this release is running; its heads statement calls the helper.
create function pull_request_head_in_repo(p_repo text, p_number integer)
returns boolean language sql stable as $$
    select coalesce(
        (select c.head_in_repo from merge_bot_pull_request_claims c
         where c.repo = p_repo and c.number = p_number),
        (select not f.cross_repository
         from merge_window_repositories w
         join pull_request_window_facts f on f.repo = w.repo and f.number = p_number
         where lower(w.repo) = lower(p_repo) and f.cross_repository is not null
         order by (w.repo = p_repo) desc, w.repo collate "C" limit 1),
        true)
$$;

create or replace function merge_bot_claimed_heads(p_repo text, p_issue text, p_broad integer[], p_requested integer)
returns table (repo text, number integer, head_sha text, head_ref text, checked_at timestamptz,
    event_at timestamptz, in_repo boolean, issue_key text, unread boolean)
language sql stable as $$
    with candidates as materialized (
        select c.number from merge_bot_claim_candidates(p_issue) c where c.repo = lower(p_repo)
        union
        select unnest(p_broad)
    ), claims as materialized (
        select h.repo, h.number, h.head_sha, h.head_ref, h.checked_at, h.event_at, h.url,
            pull_request_head_in_repo(h.repo, h.number) as in_repo,
            merge_bot_claimed_issue(h) as issue_key,
            h.checked_at is null or exists (
                select from pull_request_link_reads l where l.repo = lower(h.repo) and l.number = h.number
            ) as unread
        from candidates n join pull_request_heads h on h.number = n.number and lower(h.repo) = lower(p_repo)
        where h.state = 'open'
    )
    select k.repo, k.number, k.head_sha, case when k.in_repo then k.head_ref else '' end, k.checked_at, k.event_at,
        k.in_repo, k.issue_key, k.unread
    from claims k
    where (k.issue_key = p_issue or k.unread or k.issue_key is null)
        and (k.in_repo or k.number = p_requested or merge_bot_linked_issue(k.url) is not null)
$$;
