-- 20261214120600_stopped_task_holds_nothing.up.sql — a stopped task holds no issue.
--
-- A release before this one held the issue of a stopped task, `hold_reason` task-stopped: from the
-- phase the issue stood at (held_from), or with no phase where the record does not know the hold's
-- origin. This release holds nothing for a stop (record.TaskStanding): the task stays stopped on its
-- plan row, and the issue stands where its tasks put it, so no answer serves the reason
-- (api's stoppedTaskHoldsNothingContract). Each issue held task-stopped loses that hold here: its
-- copy goes back to the phase the stop held it from, which the issue's next write derives again
-- from its tasks (workflow's putStanding), and the hold's time goes from issue_holds. A hold whose
-- origin the record does not know stays held and loses only its reason, since no column names the
-- phase it left. It runs at a paused project, whose cutover starts each issue again from the work
-- its record holds, so no step of such an issue runs between the two writes.
--
-- This migration carries no way back. The release before reads the stopped plan row as a hold of
-- the issue and writes that hold, task-stopped, again on its next write of the issue (its
-- record.TaskStanding), and it reads a hold whose time issue_holds does not keep as a hold that
-- began before the release that keeps the time, with no time.
delete from issue_holds h using issues i where h.issue = i.key and i.phase = 'held' and i.hold_reason = 'task-stopped';
update issues set phase = held_from, held_from = null
  where phase = 'held' and hold_reason = 'task-stopped' and held_from is not null;
update issues set hold_reason = null where phase = 'held' and hold_reason = 'task-stopped';
