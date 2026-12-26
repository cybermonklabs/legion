-- Earlier builds still settle ungated children on their live documents.
-- They cannot clear this release's repair when they consume ordinary marks.
alter table check_state_serials add column parent_verification_owed xid8;
-- The ALTER already locks this table. The index is empty until the update.
-- squawk-ignore require-concurrent-index-creation
create index check_state_serials_parent_verification_owed
  on check_state_serials (issue_key) where parent_verification_owed is not null;

-- Before the parent review kind exists, only person reviews can stand.
-- Mark previously published issues for which the new selector can use an approval.
update check_state_serials s
set parent_verification_owed = pg_current_xact_id()
from issues i join projects p on p.key = i.project_key
where s.issue_key = i.key
  and split_part(i.parent_key, '-', 1) = i.project_key
  and cardinality(array_remove(p.gated_steps, 'decisions')) = 0
  and exists (
    select 1
    from artifacts a
    where a.issue_key = i.key
      and (a.role = 'verification' or (
        a.role is null and a.slug = 'verification-md'
        and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)))
      and exists (
        select 1 from check_state_sets sets
        where sets.issue_key = i.key and sets.event_seq > 0
      )
      and exists (
        select 1
        from (
          select distinct on (version) state
          from artifact_reviews
          where artifact_id = a.id and kind = 'person'
          order by version, event_seq desc nulls last, created_at desc, id desc
        ) reviews
        where state = 'approved'
      )
  );

-- A parent change can invalidate an approval without a new review. An older
-- settler may drain the ordinary issue-tree mark without repairing that basis.
create function check_states_owe_reparented_approval() returns trigger language plpgsql as $$
begin
  insert into check_state_serials (issue_key, serial, parent_verification_owed)
    values (new.key, 0, pg_current_xact_id())
    on conflict (issue_key) do update set parent_verification_owed = excluded.parent_verification_owed;
  perform pg_notify('dispatch_check_states_owed', '');
  return null;
end $$;

create trigger check_states_owe_reparented_approval
  after update of parent_key on issues for each row
  when (old.parent_key is distinct from new.parent_key)
  execute function check_states_owe_reparented_approval();
