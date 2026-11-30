-- 20261130095357_verdict_step.up.sql — the review step each verdict of a Legion issue is of. The
-- agent of each review step of a Legion issue's task sends its verdict on a head (spec R5), and the
-- writer of the required check legion-verdict reads the newest verdict of each review step at the
-- head it decides (store.StepVerdictTx). The two columns name that step: task, the id of the task
-- the step is of, and step, its place in the task from 1, as workflow's StepID keys a step's own
-- record. A verdict on a head no Legion issue owns, the side reviewer's, names neither and holds
-- null in both, and so does every row written before this migration. The index serves the read of
-- a step's newest verdict at a head.
--
-- This migration only adds nullable columns and an index that is not unique, and it adds no outbox
-- kind (spec R15), so a release before this one runs on the schema it leaves: that release names
-- neither column in any statement, its insert leaves both null, and its read of verdicts reads the
-- columns it names. At the roll forward Migrate finds this version recorded and runs nothing again,
-- and a row the earlier release wrote reads as a verdict of no step, which no step's read finds.
--
-- There is no down file: migrations here are forward-only, and nothing of this one need come off
-- to roll the daemon back.
alter table verdicts add column task text, add column step integer;
create index verdicts_step on verdicts (lower(repository), number, head, task, step, id);
