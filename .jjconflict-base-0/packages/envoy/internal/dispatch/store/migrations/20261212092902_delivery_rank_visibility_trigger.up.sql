set local lock_timeout = '500ms';

-- A project's visibility decides whether a delivery-rank decision sees its issues, so a change of
-- it advances the project's rank revision as a change of its rank order does.
create function delivery_rank_visibility_revision() returns trigger language plpgsql as $$
begin
  perform delivery_rank_advance_project(new.key);
  return null;
end $$;

create trigger delivery_rank_visibility_revision after update of visibility on projects
  for each row when (old.visibility is distinct from new.visibility)
  execute function delivery_rank_visibility_revision();
