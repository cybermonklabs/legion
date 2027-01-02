-- An outstanding write is one invocation. Clearing the reservation also
-- clears its notice. A rollback must not reopen an already notified fault.
-- This migration carries no way back.
ALTER TABLE answer_runner_writes ADD COLUMN notice_question text;
