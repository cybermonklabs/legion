-- Whether a key's kept answer was made before its route's read check passed (api's
-- requireCallerReads): true for a refusal on a rule that reads no row, made before the check, and
-- for the check's own refusal, the answer of an id that no row has; false for an answer made after
-- the check passed and for a key that holds none. A repeat under a key whose kept answer was made
-- before the check passed replays the answer as it is, since it tells nothing of the row; a repeat
-- under a key whose kept answer was made after it asks the check first (api's answerHeldKey).
-- Rollout: one constant-default column, so no row is rewritten and nothing is locked past the
-- catalog change. A row the release before this one keeps holds the default, false, and is checked
-- before it is answered from. That release names its columns in every insert and update of the
-- table and reads none by position, so it rolls beside this one (internal/dispatch/store/README.md,
-- "Rolling releases").
alter table request_keys add column answered_before_read_check boolean not null default false;
-- dispatch_reader may read the column: it says how an answer was made, and holds no credential.
-- A server that has not run 20261224052013, which makes the role, may have no such role.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (answered_before_read_check) on public.request_keys to dispatch_reader;
  end if;
end
$$;
