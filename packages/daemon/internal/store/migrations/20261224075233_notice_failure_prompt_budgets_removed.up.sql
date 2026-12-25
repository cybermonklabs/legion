-- 20261224075233_notice_failure_prompt_budgets_removed.up.sql — the `promptFailures` and
-- `promptRetires` budgets of a notice's failure record go. The daemon no longer charges a worker
-- for a task it left untaken, nor retires and relaunches a worker for such tasks, so a held or
-- worker-died notice names its launch failures and deaths alone. The payload decodes strictly
-- (record.DecodeOutboxPayload) and record.NoticeFailure no longer has the two fields, so a notice
-- the previous release queued with them would fail to decode on every attempt. This strips both
-- keys from every notice and controller notice row that carries them, which leaves each row the
-- notice it already was; a row written without them is untouched.
--
-- The way back only forgets this version: the release before reads a failure record without the
-- two budgets as counts and limits of zero. Stop the daemons first.
--
-- begin;
-- delete from schema_version where version = 20261224075233;
-- commit;
update outbox set payload = payload #- '{failure,promptFailures}' #- '{failure,promptRetires}'
  where kind in ('notice', 'controller_notice') and payload->'failure' ?| array['promptFailures', 'promptRetires'];
