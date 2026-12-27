-- 20261227211801_outbox_send_fault.up.sql — the fault of the daemon's setup that a queued role message waits for.
--
-- The role service can refuse a send for a fault of the setup and not of the message. The message
-- then waits, and the outbox keeps the fault here with the role and the time of the first refusal
-- for it (record.Store.NoteOutboxRefusal), so that one alert for each fault can say how many roles
-- wait and since when, also after a restart. It is null on every row that waits for no such fault.
--
-- It carries no way back: a release before this one names each column of outbox that it reads and
-- writes, so it leaves the column as it finds it, and a row that it inserts takes null.
alter table outbox add column send_fault jsonb;
create index outbox_send_fault on outbox (project) where send_fault is not null;
