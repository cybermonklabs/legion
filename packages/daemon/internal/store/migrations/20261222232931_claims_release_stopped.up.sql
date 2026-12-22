-- 20261222232931_claims_release_stopped.up.sql — a claim a project release stopped is marked so.
--
-- A project release (20261221094715_project_release) stops every role process of a project and
-- deletes the project's Sandboxes, and the daemon's next boot starts each claim it stopped again,
-- over the session the claim kept, whatever role it is. No claim is suspended any more
-- (20261222232925_claim_suspension_removed): the release's stop leaves its claim queued, as any
-- end of a session does, so the store marks the claims it stopped with claims.release_stopped, which
-- the boot reads (supervise.Claim.ProjectReleaseStopped). The claim's next launch or end clears it.
-- Each claim 20261222232925 found suspended by `project_release` is named in
-- claims_release_stopped_from_suspension; it is marked here, and the table, which nothing else
-- reads, is dropped. A database Migrate brings here has run 20261222232925, which made the table;
-- the backfill reads it only where it stands, so the column, which no other claim column depends
-- on, can be applied on its own. The column is added with its default, so no claim row is
-- rewritten.
--
-- The way back, run with every daemon stopped, puts the token of each marked claim back into
-- claims_release_stopped_from_suspension, which the way back of 20261222232925 reads to suspend
-- those claims by `project_release` again, drops the column and deletes this migration's version
-- row, so a roll forward runs this file again. Each statement runs again with no error.
--
-- begin;
-- create table if not exists claims_release_stopped_from_suspension (token text primary key);
-- do $$ begin
--   if exists (select 1 from pg_attribute where attrelid = 'claims'::regclass and attname = 'release_stopped' and not attisdropped) then
--     insert into claims_release_stopped_from_suspension (token) select token from claims where release_stopped on conflict do nothing;
--   end if;
-- end $$;
-- alter table claims drop column if exists release_stopped;
-- delete from schema_version where version = 20261222232931;
-- commit;
alter table claims add column release_stopped boolean not null default false;
do $$ begin
  if to_regclass('claims_release_stopped_from_suspension') is not null then
    update claims set release_stopped = true where token in (select token from claims_release_stopped_from_suspension);
    drop table claims_release_stopped_from_suspension;
  end if;
end $$;
