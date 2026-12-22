-- 20261222134103_released_for_declared_wait.up.sql — the release of an issue's slot for a wait
-- says whether it was for its workers' declared waits alone.
--
-- issues.released_for_declared_wait is true where the admission pass took the issue's row away
-- because its workers declared waits and it waited on no issue (admit's releaseSlotsForWaits), and
-- false for a release for a blocked_by link or an open child, and with no mark. Only a release it
-- marks returns above the cap (record.LineFacts.DeclaredWaitReturns): a release for an issue wait
-- waits for a free row when that wait ends, whether a declaration stood beside it or ended after
-- it. ReleaseSlotForWait writes it in the statement that writes released_for_wait_at, and each
-- write that clears that mark clears it (ClearReleasedForWait, ReleaseTreeSlots). A mark that
-- stands when this file runs was written by a release that said no reason, and keeps the return
-- above the cap it had: it is marked true.
--
-- Way back, with every daemon sharing this database stopped: the release before names no such
-- column and returns an issue released for any wait above the cap once a declaration of its runs
-- ended after the release. The way back drops the column and deletes this migration's row; each
-- statement runs again with no error where the column or the table is gone.
--
-- begin;
-- alter table if exists issues drop column if exists released_for_declared_wait;
-- delete from schema_version where version = 20261222134103;
-- commit;
alter table issues add column released_for_declared_wait boolean not null default false;

update issues set released_for_declared_wait = true where released_for_wait_at is not null;
