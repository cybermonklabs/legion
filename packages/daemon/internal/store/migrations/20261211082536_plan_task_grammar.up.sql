-- 20261211082536_plan_task_grammar.up.sql — the effective grammar of a task's rendered text,
-- bound to the text and plan version that were read together (record's plan.go).
--
-- block_math is NULL where no writer recorded the grammar. block_math_text and block_math_version
-- bind a non-NULL grammar to its exact block_text and plan_version; a change to either leaves a
-- stale binding. The columns have no defaults, so old rows and inserts that omit them keep the
-- grammar unknown rather than declaring a base-grammar reading of the stored text.
--
-- There is no back-fill: an old row records no rendering grammar, even when its bytes happen to
-- match a math rendering. The text binding is stored verbatim so the read checks the exact text,
-- not a hash or a renderer number.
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
