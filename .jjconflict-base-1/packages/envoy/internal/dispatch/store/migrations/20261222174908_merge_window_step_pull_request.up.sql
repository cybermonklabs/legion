-- A step that first names a pull request can change which acceptance and design gate the bot
-- reads without moving the head. Later writes of that step do not change the classification.
create or replace function merge_window_workflow_rows() returns trigger language plpgsql as $$
begin
    if new.kind = 'plan' or new.kind = 'step' and (
        new.attributes ->> 'role' = 'acceptance' or
        old.attributes ->> 'pull_request' is null and new.attributes ->> 'pull_request' is not null
    ) then
        perform merge_window_dispatch_rows(array[new.attributes ->> 'issue'], 'result', new.id, clock_timestamp());
    end if;
    return null;
end $$;
