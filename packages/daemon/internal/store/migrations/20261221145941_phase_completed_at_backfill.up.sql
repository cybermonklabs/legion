-- 20261221145941_phase_completed_at_backfill.up.sql — every kept phases row that holds a completion,
-- a handoff commit or a handoff record, has a completion time above the zero time.
--
-- The workflow core reads a row's completed_at as the row's Completed (corerun/workflowcore's
-- loader), and a row that holds a completion at Completed 0 reads as a step whose work does not
-- stand: the settle never moves its task on. 0026_phase_completed_at gave every row it found the
-- zero time, and a daemon older than 0026 wrote completions without it, so such rows can still be
-- kept. The core's own writers keep the shape: its report writes the commit, the record and the
-- time together, and every clear empties the commit and the record.
--
-- This sets completed_at on exactly the rows that hold a commit or a record at the zero time. Any
-- time at or after 1970-01-01 00:00:00.001, a Completed of 1 or more in the loader (TimeOf,
-- corerun/workflowcore/load.go:778-783), meets the loader's contract. The time this writes keeps
-- what every reader of a row's completion time decided on the zero time, but for the completion now
-- counting, by two rules.
--
-- An implementer's row at a step place (step_place 1 or more) gets its entry_raised_at, when its
-- latest entry was raised, else its issue's moved_at, when the issue last moved, rounded up to the
-- whole millisecond, but at most one millisecond before the earliest real completion of its own
-- task (the issue's rows of the same step_task). The read of an implementer's handoff with no pull
-- request (handedOffSQL, record/store.go:430-441) joins these rows alone and takes a completion at
-- or after its run's start, which the boot set to the role's raise, to the microsecond, for a run
-- already working (20261117004117_step_starts; upgradedStart, workflow/steps.go:535-546): the zero
-- time read as unknown there, and the raise rounded up keeps the row read. The bound keeps the order
-- of the report a move carries, the completed row of the task whose completion is the latest
-- (workflowcore's lastReport, carry.go:1051-1058, which reads the task's rows alone): the row sorts
-- before every real completion of its task, as the zero time did. The other reader that orders rows
-- by completed_at, the row a carried report is read from (workflowcore's handoffOf, carry.go:469-478),
-- needs no bound: it chooses only among rows that hold the very report carried, and no two rows hold
-- one handoff, since a role's row of no step moves to its step (MovePhaseToStep,
-- workflow/effects_handoffs.go:363-367) and a step's first row holds none (:368-372).
--
-- The bound falls below the run's start only where a real completion of the task is at or before
-- that start, which the record does not hold. A row this sets holds its completion at the zero
-- time, and every completion this release takes is stamped with its report's time
-- (core/workflow/step.go:185, written by corerun/workflowcore/save.go:146), as was every one the
-- release that added the column took (0026's commit 05a3f120 stamps the workflow's e.now()). No
-- Legion release lacks 0026: the first, legion-v9.0.0, holds it, and a rollback runs back only to a
-- release, running the way back of each migration that release does not hold
-- (docs/kubernetes/the-ways-back-a-rollback-runs.md:24-25), so no release that writes no time ever
-- runs on a database 0026 ran on. So the row's completion was on the row when 0026 ran, before every
-- real completion. Every start of a step clears its role's row first
-- (workflow/engine_phase_start.go:134, tasks.go:194, plan_stop.go:547, join.go:456,
-- awaiting_children.go:954), so the task has stood at the row's step since that completion: no
-- other step of the task has run since, and the task holds no real completion. A generation's
-- clear takes each row off its task (record/store_generation.go:402).
--
-- Every other row gets 1970-01-01 00:00:00.001: each other role's row, the implementer's row at the
-- retro (step_place 0, which upgradedStart reads as the retro's completion; the retro's role is the
-- implementer, record.PlaceRole) and each row of no step. That time sorts before every real
-- completion, review and raise, and is past every deferred review's due time, so each reader of
-- these rows decides as on the zero time: lastReport and handoffOf; a reviewer's answer
-- (reviewersAnswer, workflow/review.go:1046); the merger's visit (upgradedStart,
-- workflow/steps.go:540); and a stuck review's wait (dueReviewRows, record/deferred_review.go:30).
--
-- The other readers of a completion time test only zero against nonzero, which is the contract
-- itself: the core's checks of Completed (core/workflow/attest.go:684 and :1034, review.go:745,
-- step.go:745), the turn a phase worker is owed (PhaseWorkerOwedTurn, workflow/effects.go:224) and
-- whether a row stands (carry.go:467 and :1054). Of the order, one thing changes, as the contract
-- asks: a task with no real completion, for which lastReport carried no report, now carries the
-- report of its backfilled row with the latest time. The time is a whole millisecond, which the
-- core's loader and save keep (TimeOf and clockOf, load.go:778-791; the core writes a row again with
-- clockOf(TimeOf) of the time it read, save.go:146), so the way back still matches a row the core
-- wrote again. A row whose time would be before 1970-01-01 00:00:00.001 is left as it is, and so is a
-- row that no longer holds a completion at the zero time when the update reaches it, so a row a
-- running daemon writes meanwhile keeps what it wrote. Each row it sets is written to
-- phase_completed_at_backfill with the time it was given, keyed as phases is, so its way back
-- restores exactly those rows. A second run finds no row at the zero time it can set and changes
-- nothing.
--
-- There is no down file. This directory keeps none, so the way back is the one transaction that
-- closes this header, its last paragraph (migrations.WayBack), run with every daemon of the
-- database stopped, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1.
-- It sets completed_at back to the zero time on each row this migration set and that still holds
-- the time it was given: a row the core wrote back unchanged holds it, since the time is a whole
-- millisecond; a later completion writes the time it is taken, after every time this migration
-- gave, so a row completed again since keeps its own; and a row this migration did not set is in no
-- row of the side table. It then drops the side table and deletes this migration's row.
--
-- begin;
-- update phases p set completed_at = '0001-01-01 00:00:00+00' from phase_completed_at_backfill b where p.issue = b.issue and p.role = b.role and p.step_task = b.step_task and p.step_place = b.step_place and p.completed_at = b.completed_at;
-- drop table phase_completed_at_backfill;
-- delete from schema_version where version = 20261221145941;
-- commit;
create table if not exists phase_completed_at_backfill (
	issue text not null,
	role text not null,
	step_task text not null,
	step_place integer not null,
	completed_at timestamptz not null,
	primary key (issue, role, step_task, step_place));

with candidates as (
	select p.issue, p.role, p.step_task, p.step_place,
		case when p.role = 'implementer' and p.step_place >= 1 then
			least(date_trunc('milliseconds', coalesce(p.entry_raised_at, i.moved_at) + interval '999 microseconds'),
				(select date_trunc('milliseconds', min(o.completed_at)) - interval '1 millisecond' from phases o
				where o.issue = p.issue and o.completed_at > '0001-01-01 00:00:00+00'
					and o.step_task = p.step_task))
		else timestamptz '1970-01-01 00:00:00.001+00' end as completed_at
	from phases p
	join issues i on i.key = p.issue
	where (p.handoff_commit <> '' or p.handoff_record <> '')
		and p.completed_at = '0001-01-01 00:00:00+00'),
filled as (
	update phases p
	set completed_at = c.completed_at
	from candidates c
	where p.issue = c.issue and p.role = c.role and p.step_task = c.step_task and p.step_place = c.step_place
		and p.completed_at = '0001-01-01 00:00:00+00' and (p.handoff_commit <> '' or p.handoff_record <> '')
		and c.completed_at >= '1970-01-01 00:00:00.001+00'
	returning p.issue, p.role, p.step_task, p.step_place, p.completed_at)
insert into phase_completed_at_backfill (issue, role, step_task, step_place, completed_at)
select issue, role, step_task, step_place, completed_at from filled;
