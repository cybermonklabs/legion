-- It carries no way back: an older daemon can read the Take basis with this column in place,
-- and dropping it would lose grouped Return evidence for requests still awaiting an answer.
alter table task_take_requests add column return_basis jsonb;

update task_take_requests
set return_basis = take_basis,
    take_basis = case when coalesce(nullif(take_basis->>'team_issue', ''), issue) = issue
        then take_basis->'dependency_inputs'
        else take_basis - 'retry'
    end
where take_basis ? 'retry';
