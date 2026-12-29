-- 20261223064545_ci_check_maps.up.sql
--
-- The CI checks map of each repository: the versions of its .dispatch/ci-checks.yaml, which names
-- the repository's CI GitHub App (app_id), the App of each check-run name another App makes
-- (apps), and the creator whose commit statuses Dispatch trusts as CI's (status_creator), in two
-- tables.
--
--   ci_check_maps
--                          one row for each distinct text of a repository's file:
--     id                   the row's identity, which ci_check_map_heads.map_id names.
--     repo                 the repository's owner/name, lower-cased.
--     commit_sha           the first commit at which the import read this version.
--     blob_sha             the file's git blob id, or '' where the commit holds no file.
--     app_id               the numeric id of the repository's CI App, or null where the file names
--                          none (GitHub Actions, 15368, then applies).
--     apps                 a JSON object of check-run name to numeric App id ({} where none).
--     status_creator_login the login of the trusted status creator, or null where the file names none.
--     status_creator_id    that creator's numeric account id, set exactly where the login is
--                          (ci_check_maps_status_creator_together).
--     imported_at          when the row was written.
--                          The architecture importer inserts a row where a read finds a text the
--                          table does not hold for the repository (on conflict (repo, blob_sha) do
--                          nothing), so a commit whose file holds a text stored already adds none,
--                          and a commit with no file takes the one row whose blob_sha is ''. Nothing
--                          updates or deletes a row.
--
--   ci_check_map_heads
--                          one row for each repository, naming the version of its file that the
--                          newest read of the branch found, or retired and naming none:
--     repo                 the primary key, in the form of ci_check_maps.repo.
--     map_id               the ci_check_maps row of that version; null where the row is retired.
--     commit_sha           the commit the newest read that wrote the row read, which holds that
--                          version; null exactly where map_id is (ci_check_map_heads_retired_together).
--     read_seq             that read's place in the order of the importer's reads: each sync takes
--                          nextval of ci_check_map_read_seq before it asks GitHub for its branch's
--                          head, so one sequence orders the reads of every process, and no
--                          process's clock comes into it.
--     updated_at           when the row last named another version.
--                          The architecture importer upserts a repository's row in the transaction
--                          of the write that ends each sync of a source on the repository's default
--                          branch, as GitHub's repository object names it: to the version its commit
--                          holds, or, where the row names that version already, with commit_sha and
--                          read_seq alone; a read of the commit the row names, which its source
--                          imported before, writes read_seq alone, and asks GitHub nothing more. A
--                          read whose read_seq is below the row's writes nothing, and a source of
--                          another branch, or of a repository whose default branch GitHub did not
--                          name, writes no version. Sources of one repository in two projects share
--                          the row and no source row's lock, so a slow sync of one never puts back a
--                          version another's newer read replaced, and a branch that moves back to a
--                          commit imported before names that commit's version again
--                          (cichecks.ReadHeads reads the row). A sync of a source on another branch,
--                          where no enabled source of the repository imports its default branch,
--                          retires the row, so no version the importer can no longer refresh keeps
--                          proving checks: it writes the row naming no version with its read_seq,
--                          whether the row named a version, named none already, or was absent, so
--                          no read older than that one writes a version after it. A sync of a source
--                          on the default branch names a version again. Nothing deletes a row.
--
-- A row of ci_check_map_heads inserted naming a version, or updated to name another version or
-- none, marks the check states owed of the issues that hold each open pull request of its
-- repository, attributed or linked (ci_check_map_heads_owe, through check_states_owe_pull_request
-- of 20261206090012_check_states), in the importer's transaction: the settler reads the map of a
-- head's repository at each such head, so the App and the status creator a state was computed
-- under no longer stand once the head names another version or none. A row inserted naming no
-- version, and an update that names the same version or none again, mark nothing.
--
-- The migration only adds tables, a sequence, a function and the triggers on the new table: nothing
-- existing is read, locked or rewritten, and the release before this one neither reads nor writes
-- them, so it serves beside this one while the release rolls (cmd/dispatch/README.md, "Database
-- migrations"); its settler reads the marks the trigger writes, as every mark. Rolling back past it
-- is an image rollback alone: the tables stay, and the release before does not read them.
create table ci_check_maps (
    id bigint generated always as identity primary key,
    repo text not null,
    commit_sha text not null,
    blob_sha text not null,
    app_id bigint,
    apps jsonb not null,
    status_creator_login text,
    status_creator_id bigint,
    imported_at timestamptz not null default now(),
    -- The lookup of a version by its blob id, and the key that keeps one row for each text.
    unique (repo, blob_sha),
    constraint ci_check_maps_status_creator_together check ((status_creator_login is null) = (status_creator_id is null))
);

create sequence ci_check_map_read_seq;

create table ci_check_map_heads (
    repo text primary key,
    map_id bigint references ci_check_maps (id),
    commit_sha text,
    read_seq bigint not null,
    updated_at timestamptz not null default now(),
    constraint ci_check_map_heads_retired_together check ((map_id is null) = (commit_sha is null))
);

create function ci_check_map_heads_owe() returns trigger language plpgsql as $$
begin
  perform check_states_owe_pull_request(pr.repo, pr.number)
  from (select distinct lower(h.repo) as repo, h.number from pull_request_heads h
        where lower(h.repo) = new.repo and h.state = 'open') pr;
  return null;
end $$;

create trigger ci_check_map_heads_owe_insert after insert on ci_check_map_heads
  for each row when (new.map_id is not null) execute function ci_check_map_heads_owe();
create trigger ci_check_map_heads_owe_update after update on ci_check_map_heads
  for each row when (old.map_id is distinct from new.map_id)
  execute function ci_check_map_heads_owe();
