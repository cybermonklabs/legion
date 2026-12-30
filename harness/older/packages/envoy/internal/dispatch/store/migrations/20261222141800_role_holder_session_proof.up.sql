-- The by-session role-holder row records whether its publisher proved the daemon's session.
-- A project's proven-sessions setting makes authority checks ignore rows without that proof.
-- Existing rows and inserts from earlier servers take the default, false: the legacy fold does
-- not establish proof for the complete set. A proved publication can establish it without
-- changing the set of holders.
--
-- Adding a column with a constant default changes the catalog without rewriting any rows.
-- The runner bounds the ACCESS EXCLUSIVE lock on issue_role_session_holders. The mirror
-- keeps serving earlier writers, but a mirrored insert or update cannot give or carry proof.
-- An image rollback needs no schema rollback: earlier servers do not use the column.

alter table issue_role_session_holders add column daemon_proven boolean not null default false;

create or replace function role_holders_mirror() returns trigger language plpgsql as $$
begin
  if current_setting('legion.role_holders_by_session', true) is distinct from 'on' then
    if tg_op = 'DELETE' then
      delete from issue_role_session_holders
        where issue_key = old.issue_key and session = old.session;
      return old;
    end if;
    insert into issue_role_session_holders (issue_key, role, session, recorded_at)
      values (new.issue_key, new.role, new.session, new.recorded_at)
      on conflict (issue_key, session) do update
        set role = excluded.role, recorded_at = excluded.recorded_at,
            claim = '', works_step = false, daemon_proven = false;
  end if;
  if tg_op = 'DELETE' then
    return old;
  end if;
  return new;
end $$;
