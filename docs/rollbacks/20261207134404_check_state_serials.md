20261207134404_check_state_serials adds `check_state_serials`, the serials of the `check.state_changed` events the daemon applied, and `check_state_cursors`, the catch-up cursor of each issue the workflow holds no row of, sets `issues.check_states_seq` back to 0 on every issue, and touches none of the six columns the phase entry's block drops, so that block holds over it; [Rolling back the release whose testing move follows Dispatch's check states](#rolling-back-the-release-whose-testing-move-follows-dispatchs-check-states) drops both tables, deletes the queued `testing_head_read` and `testing_fence_bound` rows and deletes its version row for the roll-forward.

## Rolling back the release whose testing move follows Dispatch's check states

This release moves an issue out of `testing` by the states Dispatch publishes for the issue's `before_merge` checks as `check.state_changed` events, where the tester's `test` record carries a check-states serial.
On such a record, while the issue stands in `testing`, the tester's completion must name the tested head (`TESTED_HEAD_REQUIRED`).
The route refuses a verdict on a phase completion of Legion's own roles (`VERDICT_NOT_TAKEN`), except a tester's on a `test` record with no serial, and except that it accepts and ignores a tester's verdict from a plugin below contract entry `20261208004537`.
A role of the deployment still completes its step with pass or fail (`STEP_VERDICT_REQUIRED`), which the workflow records and moves on.
The daemon keeps the `check_states_serial` of the `test` record the tester's completion names, and the move waits until it holds the issue's state events through that serial.
When those events have not come ten minutes after the completion, the daemon tells the architect once, keeps the step in `testing` and moves nothing.
A test record written while its issue had no state event carries serial 0, which passes that wait at once.
A tester's completion whose `test` record carries no serial, such as one a Dispatch that publishes no check states writes, is decided by the tester's verdict, as in the release before: a completion with neither a serial nor a verdict is refused (`TESTER_VERDICT_REQUIRED`) and records nothing.
At the tested head a check with no state holds the move, whatever the other checks read.
With `TestingLeavesCI` off, as this daemon wires it, a CI check whose job is not known to have ended waits while it has no result at the current head.
At a former head that check does not pass, since Dispatch reconciles CI only at the current head; the task names the check and both heads.
When every check passes, the task moves to its next step, `reviewing` in the default steps.
When the checks no longer hold the move and any check does not pass, the task goes back and names each such check.
A tester may name the implementation inputs that failed (`failed_tasks`), which the daemon keeps on the tester's row beside its return step.
When the check states or that verdict decide, the tester's attestation passes every input on a pass, and on a fail fails the named inputs, or every input where it named none.

**Every daemon of one database moves to this release, and back from it, together.**
Migration `20261207134405_phase_verdict_gone` rewrites every project's queued phase-finished step notices from `verdict` to `step_verdict`, a form the release before refuses (its outbox decoder sets DisallowUnknownFields and has no `step_verdict` field), and its ways back drop `phases.states_serial`, `phases.return_to` and `phases.failed_tasks`, which this release reads for every project.
So this is not a rolling upgrade: stop every daemon of the database before the migration, and start the earlier release only after the full set of ways back has run.

**Dispatch and the daemon deploy in either order.**
Against a Dispatch that publishes no check states, the `test` records carry no serial and each tester's verdict moves its issue.
The migration sets every issue's catch-up cursor back to 0 so the first boot reads the event log from the start: before the durable consumers start for each recorded issue that is not done and does not linger, and once they run for every other issue Dispatch's listing names.
A test record whose states all came before the upgrade can then pass the serial wait without a new event.
A Dispatch that adds a CI case may deploy first: the daemon keeps the case, reads `yes` or fail as usual, and treats a job whose end it does not know as not ended.
If the daemon can read an event's issue and serial but cannot read the rest, it counts the serial without changing the held checks or states.
If the rest reads but its state word is unknown, the daemon neither applies the event nor holds its serial, so a testing move whose fence includes it waits.
Catch-up retries the event at each boot, so deploy a daemon that reads a new state word before the Dispatch that publishes it.

**Stop every daemon of the database and run the three transactions below, newest first, before starting the earlier image.**
The way back of `20261207134406_phase_return_to` drops the tester's stored return step and failed inputs and deletes the migration's row so the roll-forward can apply it again.
After the roll-forward a completed tester that lost its named return step goes back on failure to the first implementation step before it, and its failure fails every input of its attestation.

```sh
psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1 <<'SQL'
begin;
alter table phases drop column if exists return_to;
alter table phases drop column if exists failed_tasks;
delete from schema_version where version = 20261207134406;
commit;
SQL
```

Next run the way back of `20261207134405_phase_verdict_gone`.
The migration keeps `phases.verdict` without a default, moves the `verdict` of each queued phase-finished notice of a deployment step to `step_verdict`, and removes the old `verdict` key from every other queued notice.
The way back empties old tester verdicts and reopens completed tester rows whose own planned task is running at that tester's step, matched by the issue's current generation, task and position.
For issues without plan rows, it reopens completed tester rows when the issue stands in `testing`.
The earlier daemon moves a tested step only at completion and would not prompt a tester whose completion stood.
It drops `phases.states_serial` and deletes the migration's version row so the roll-forward adds the serial again at 0.
It removes `head`, `waits_for`, `waiting` and `failing` from queued notices, since the earlier daemon decodes strictly and cannot read those keys; the notices keep their reasons, which name the same head and checks.
It translates a deployment step's `step_verdict` to the earlier release's `verdict` key, so that release can decode the notice without losing the result.

```sh
psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1 <<'SQL'
begin;
update phases set verdict = '' where role = 'tester' and verdict <> '';
update phases p set handoff_commit = '', handoff_record = '', handoff_version = 0, summary = '', decision = null,
  completed_at = '0001-01-01 00:00:00+00'
  where p.role = 'tester' and (p.handoff_commit <> '' or p.handoff_record <> '')
  and exists (select 1 from issues i where i.key = p.issue and (
    (p.step_task = '' and i.phase = 'testing' and not exists
      (select 1 from plan_tasks t where t.issue = i.key and t.generation = i.generation))
    or exists (select 1 from plan_tasks t
      join plan_steps s on s.issue = t.issue and s.generation = t.generation and s.task = t.task and s.position = t.position
      where t.issue = i.key and t.generation = i.generation and t.task = p.step_task
      and t.state = 'running' and t.running_kind = 'step' and t.position = p.step_place and s.role = 'tester')));
alter table phases drop column if exists states_serial;
update outbox set payload = payload - 'head' - 'waits_for' - 'waiting' - 'failing' where kind = 'notice';
update outbox set payload = (payload - 'step_verdict') || jsonb_build_object('verdict', payload->'step_verdict')
  where kind = 'notice' and payload ? 'step_verdict';
delete from schema_version where version = 20261207134405;
commit;
SQL
```

Run the way back of `20261207134404_check_state_serials` last.
It drops `check_state_serials` and `check_state_cursors`, deletes every queued `testing_head_read` and `testing_fence_bound` row of `outbox`, which the earlier daemon does not decode, and deletes the migration's row; the roll-forward creates both tables empty and resets the catch-up cursor again.
A rollback that also drops the check states and their cursor runs the ways back of `20261207134403_check_states_seq` and `20261207134402_check_states` after these three, newest first.
This release holds `20261207134404_check_state_serials`, `20261207134405_phase_verdict_gone` and `20261207134406_phase_return_to`.
It reaches main after every migration main held at its merge, up to `20261215102522_plan_run_generation_bounds`, despite its lower stamps, so a database applies these three after all of those.
So a rollback that also runs the ways back of an earlier release, such as that of `20261215102522_plan_run_generation_bounds`, `20261208143936_step_commits` or the two check-state migrations above, runs these three first.
They drop `check_state_serials`, `check_state_cursors`, `phases.return_to`, `phases.failed_tasks` and `phases.states_serial`.
They rewrite only the `verdict` and handoff columns of tester rows of `phases` and the keys `head`, `waits_for`, `waiting`, `failing`, `step_verdict` and `verdict` of queued `notice` rows of `outbox`.
They delete the queued `testing_head_read` and `testing_fence_bound` rows of `outbox` and their own version rows, and touch no column, table or outbox key of the step-commits release.

```sh
psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1 <<'SQL'
begin;
drop table if exists check_state_serials;
drop table if exists check_state_cursors;
delete from outbox where kind in ('testing_head_read', 'testing_fence_bound');
delete from schema_version where version = 20261207134404;
commit;
SQL
```
