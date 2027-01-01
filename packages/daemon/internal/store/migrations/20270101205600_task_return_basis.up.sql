-- It carries no way back: an older daemon can read the Take basis with this column in place,
-- and dropping it would lose grouped Return evidence for requests still awaiting an answer.
alter table task_take_requests add column return_basis jsonb;
