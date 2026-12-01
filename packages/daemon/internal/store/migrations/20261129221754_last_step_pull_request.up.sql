-- 20261129221754_last_step_pull_request.up.sql — whether an issue had a pull request record when
-- its task's last step passed, and the run of that step the value was written at (record's
-- last_step.go).
--
-- issues.last_step_pull_request is whether the issue had a pull request record, in any state, when
-- the last step of its task passed, null where no value is stored. issues.last_step_task,
-- last_step_kind and last_step_place are that step's whole key in step_starts (record.StepPlace),
-- and issues.last_step_starts its count of starts there when the value was written. The pass of the
-- last step writes all five, in its own transaction, whether it moves the issue into the retro or
-- into the hold before it (record.Postgres.MarkLastStepPassed, workflow's transition). No other move
-- into the retro writes them: a merger's move back from merging and the start of a held retro read
-- the value the pass wrote. The move out of the retro reads the value only while the issue's
-- current task has the task id it names and that task's last step has the same kind, place and
-- count of starts (workflow's retroDecision): no pull request then, the task is done with no merge
-- and no production check; a pull request then, the issue moves to merging. Where the run differs,
-- or no value is stored, the move decides by the pull request record at that moment. The release
-- before moves every retro's end to merging.
--
-- This migration fills the value for each issue whose task's last step has passed: standing in
-- retro, held with held_from retro (a parent held before its retro for its children), standing in
-- merging, or held from merging. The value is whether the issue has a pull request record now, and
-- the run is the current run of the last step of its current task: the one task of its plan rows at
-- its generation, the task default with the five default steps where it has none, kind step, the last
-- step's place, and its count of starts in step_starts, 0 where that place has no row, which names
-- the run while no start of it is counted. An issue whose plan rows at its generation hold more than
-- one task gets no value. Every other issue, its last step still open among them, gets its value at
-- its own pass of the last step.
--
-- The release before names no such column: its writes of an issue leave them as they stand, and
-- its reads skip them. A value whose run the release before started again, or whose task it
-- replaced, names a run that is no longer the current one, and is not read. A daemon left on the
-- release before passes last steps without writing the value, so every daemon of one database
-- moves to this release, and back, in one change (docs/kubernetes.md).
--
-- There is no down file. This directory keeps none, so the way back is the one transaction that
-- closes this header, its last paragraph (migrations.WayBack), and it changes nothing: a rollback
-- leaves the five columns, which the release before never names, and this migration's version
-- row, so the roll forward, which runs no migration twice, does not run this file again and finds
-- the value written before the rollback.
--
-- begin;
-- -- Nothing to undo: the five columns and this migration's version row stay for the roll forward.
-- commit;
alter table issues add column last_step_pull_request boolean,
	add column last_step_task text,
	add column last_step_kind text,
	add column last_step_place integer,
	add column last_step_starts bigint;

with passed as (
	select i.key, i.generation,
		(select count(*) from plan_tasks t where t.issue = i.key and t.generation = i.generation) as tasks
	from issues i
	where i.phase in ('retro', 'merging') or (i.phase = 'held' and i.held_from in ('retro', 'merging'))
), runs as (
	select p.key, 'default' as task, 5 as place
	from passed p where p.tasks = 0
	union all
	select p.key, t.task, coalesce((select max(s.position) from plan_steps s
		where s.issue = t.issue and s.generation = t.generation and s.task = t.task), 0)
	from passed p join plan_tasks t on t.issue = p.key and t.generation = p.generation
	where p.tasks = 1
)
update issues i set last_step_pull_request = exists (select 1 from pull_requests pr where pr.issue = i.key),
	last_step_task = r.task, last_step_kind = 'step', last_step_place = r.place,
	last_step_starts = coalesce((select ss.starts from step_starts ss
		where ss.issue = i.key and ss.task = r.task and ss.kind = 'step' and ss.place = r.place), 0)
from runs r
where r.key = i.key and r.place > 0;
