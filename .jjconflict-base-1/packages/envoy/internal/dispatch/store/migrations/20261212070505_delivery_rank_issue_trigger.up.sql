set local lock_timeout = '500ms';

create function delivery_rank_issue_revision() returns trigger language plpgsql as $$
begin
  perform delivery_rank_advance_issue(new.key);
  return null;
end $$;

-- The load reads of a status only whether it is done (deliveryrank's closure, prerequisites and
-- lenders), so a status change advances the revision only into or out of done. The column list
-- only spares the trigger an update that names none of them; the when clause decides.
create trigger delivery_rank_issue_revision after update of rank, priority, status, parent_key on issues
  for each row
  when (old.rank is distinct from new.rank or old.priority is distinct from new.priority
    or (old.status = 'done') is distinct from (new.status = 'done') or old.parent_key is distinct from new.parent_key)
  execute function delivery_rank_issue_revision();
