-- Keep the input comparison on the review run that read it.
--
-- This migration carries no way back: earlier releases omit the nullable column
-- from their reads and writes. The receipt stays with the run for roll forward.

alter table step_starts add column retained_input_review jsonb;
