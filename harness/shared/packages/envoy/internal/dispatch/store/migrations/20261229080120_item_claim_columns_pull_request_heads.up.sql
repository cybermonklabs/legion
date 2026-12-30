-- A row of pull_request_heads stores which items claim its pull request, and whether claims or words of it are still to be read.
set local lock_timeout = '3s';
alter table public.pull_request_heads
    add column item_claim_issue_keys text[],
    add column item_claims_unread boolean,
    add column item_own_claimed boolean,
    add column item_words_unread boolean;
do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (item_claim_issue_keys, item_claims_unread, item_own_claimed, item_words_unread) on public.pull_request_heads to dispatch_reader;
    end if;
end $$;
