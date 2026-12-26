-- Store the GitHub base repository identifier from the observation that recorded
-- a pull request or merge. NULL means no trusted identifier was recorded. Do not
-- infer the identifier for old rows from their current repository name.
-- The issues and pull_requests tree fences already cover updates to these columns.
-- A writer that replaces merge evidence must also name its observation with a
-- fresh write token. An older daemon does not set the token. Clear its row's
-- stale identity even when it happens to write the same merge coordinates.
-- Renaming a repository changes no merge fields and keeps the identity.
-- Reopening a pull request that ended while its issue was elsewhere clears both
-- merge observations. Its next merge needs a newly observed repository ID.
-- The later observation at a reused name has its own merge fields. It does not
-- replace the fields that existing workflow readers use.
--
-- Stop every daemon sharing this database before running the way back. It drops
-- the observed identifiers, not the pull requests or merges. It also removes
-- repositoryId from saved merge-read answers so the older decoder can resume them.
--
-- begin;
-- update outbox set payload = jsonb_set(payload, '{progress,candidates}', (
--     select jsonb_agg(candidate #- '{answer,repositoryId}' order by position)
--     from jsonb_array_elements(payload #> '{progress,candidates}') with ordinality as entries(candidate, position)
-- ), false)
-- where kind = 'merge_read'
--   and jsonb_typeof(payload #> '{progress,candidates}') = 'array'
--   and jsonb_path_exists(payload, '$.progress.candidates[*].answer.repositoryId');
-- drop trigger pull_requests_repository_identity_write on pull_requests;
-- drop trigger issues_merge_repository_identity_write on issues;
-- drop function clear_pull_request_repository_identity();
-- drop function clear_merge_repository_identity();
-- alter table pull_requests drop column repository_id, drop column repository_identity_write, drop column reobserved_merge;
-- alter table issues drop column merge_repository_id, drop column merge_repository_identity_write;
-- delete from schema_version where version = 20261226210004;
-- commit;

alter table issues
    add column merge_repository_id bigint check (merge_repository_id > 0),
    add column merge_repository_identity_write uuid;
alter table pull_requests
    add column repository_id bigint check (repository_id > 0),
    add column repository_identity_write uuid,
    add column reobserved_merge jsonb;

create function clear_merge_repository_identity() returns trigger language plpgsql as $$
begin
    new.merge_repository_id := null;
    new.merge_repository_identity_write := null;
    return new;
end;
$$;

create trigger issues_merge_repository_identity_write
    before update of merge_number, merge_head, merge_sha, merge_base, merged_at on issues
    for each row when (new.merge_repository_id is not null
        and new.merge_repository_identity_write is not distinct from old.merge_repository_identity_write)
    execute function clear_merge_repository_identity();

create function clear_pull_request_repository_identity() returns trigger language plpgsql as $$
begin
    new.repository_id := null;
    new.reobserved_merge := null;
    new.repository_identity_write := null;
    return new;
end;
$$;

create trigger pull_requests_repository_identity_write
    before update of number, branch, base, head_sha, state, merge_sha, merged_at on pull_requests
    for each row when ((new.repository_id is not null or new.reobserved_merge is not null)
        and new.repository_identity_write is not distinct from old.repository_identity_write)
    execute function clear_pull_request_repository_identity();
