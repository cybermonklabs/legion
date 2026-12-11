-- 20261211082536_plan_task_grammar.up.sql — the effective grammar of a task's rendered text,
-- bound to the text and plan version that were read together (record's plan.go).
--
-- block_math is NULL where no writer recorded the grammar. The reader accepts a non-NULL value
-- only when block_math_text equals block_text and block_math_version equals plan_version. An
-- older daemon's insert names none of these columns and leaves the grammar unknown. Its update
-- can leave the columns standing, but a change of text or version invalidates their association.
-- A newer daemon reconstructs an unknown reading from the document before comparing it, rather
-- than assigning arbitrary stored dollar text the base grammar. Both CarryPlan branches copy
-- all three columns with the text and version. New writes replace them together.
--
-- There is no back-fill: an old row records no rendering grammar, even when its bytes happen to
-- match a math rendering. The text binding is stored verbatim so the read checks the exact text,
-- not a hash or a renderer number. PutPlan reuses the block_text argument for the binding.
--
-- A rollback leaves the additive columns standing. The earlier daemon names each column it
-- reads or writes and knows none of these; the binding detects its later changes on roll forward.
-- The way back of 20261117034837_issue_plans drops plan_tasks and deletes this migration's version
-- row, so the ordinary roll forward creates the table and adds these columns again.
--
-- It carries no way back of its own: the provenance check makes the earlier writer safe with the
-- columns standing, and the way back that drops plan_tasks deletes this migration's version row.
alter table plan_tasks
  add column block_math boolean,
  add column block_math_text text,
  add column block_math_version integer;
