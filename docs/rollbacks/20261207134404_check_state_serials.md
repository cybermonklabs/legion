20261207134404_check_state_serials adds `check_state_serials`, the serials of the `check.state_changed` events the daemon applied, sets `issues.check_states_seq` back to 0 on every issue, and touches none of the six columns the phase entry's block drops, so that block holds over it; [Rolling back the release whose testing move follows Dispatch's check states](#rolling-back-the-release-whose-testing-move-follows-dispatchs-check-states) drops the table and deletes its version row for the roll-forward.

## Rolling back the release whose testing move follows Dispatch's check states

This release moves an issue out of `testing` by the states Dispatch publishes for the issue's `before_merge` checks as `check.state_changed` events.
While the issue stands in `testing`, the tester's completion must name the tested head (`TESTED_HEAD_REQUIRED`).
The route refuses a verdict on a phase completion of Legion's own roles (`VERDICT_NOT_TAKEN`), except that it accepts and ignores a tester's verdict from a plugin below contract entry `20261208004537`.
A role of the deployment still completes its step with pass or fail (`STEP_VERDICT_REQUIRED`), which the workflow records and moves on.
The daemon keeps the `check_states_serial` of the `test` record the tester's completion names, and the move waits until it holds the issue's state events through that serial.
A test record written while its issue had no state event carries serial 0, which passes that wait at once.
A tester's completion whose `test` record carries no serial, such as one written before Dispatch stored it, is refused (`CHECK_STATES_SERIAL_REQUIRED`) and records nothing: the tester writes the test handoff again, Dispatch stores the serial on it, and the completion that follows moves the issue.
At the tested head a check with no state holds the move, whatever the other checks read.
With `TestingLeavesCI` off, as this daemon wires it, a CI check whose job is not known to have ended waits while it has no result at the current head.
At a former head that check does not pass, since Dispatch reconciles CI only at the current head; the task names the check and both heads.
When every check passes, the task moves to its next step, `reviewing` in the default steps.
When the checks no longer hold the move and any check does not pass, the task goes back and names each such check.

**Deploy a Dispatch that publishes check states first, then the daemon.**
If no `check.state_changed` event reaches the daemon, each tester's completion waits in `testing` and tells the architect once that it waits for Dispatch's states at the tested head, regardless of `TestingLeavesCI`.
The migration sets every issue's catch-up cursor back to 0 so the first boot reads the event log from the start for each issue that is not done and does not linger.
A test record whose states all came before the upgrade can then pass the serial wait without a new event.
A Dispatch that adds a CI case may deploy first: the daemon keeps the case, reads `yes` or fail as usual, and treats a job whose end it does not know as not ended.
If the daemon can read an event's issue and serial but cannot read the rest, it counts the serial without changing the held checks or states.
If the rest reads but its state word is unknown, the daemon neither applies the event nor holds its serial, so a testing move whose fence includes it waits.
Catch-up retries the event at each boot, so deploy a daemon that reads a new state word before the Dispatch that publishes it.

**Stop this release's daemon and run the three transactions below, newest first, before pinning the earlier image.**
The way back of `20261207134406_phase_return_to` drops the tester's stored return step and deletes the migration's row so the roll-forward can apply it again.
After the roll-forward a completed tester that lost its named return step goes back on failure to the first implementation step before it.

```sh
psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1 <<'SQL'
begin;
alter table phases drop column if exists return_to;
delete from schema_version where version = 20261207134406;
commit;
SQL
```

Next run the way back of `20261207134405_phase_verdict_gone`.
The migration keeps `phases.verdict`, gives it the default `''`, moves the `verdict` of each queued phase-finished notice of a deployment step to `step_verdict`, and removes the old `verdict` key from every other queued notice.
The way back empties old tester verdicts and reopens completed tester rows whose issue still stands in `testing`, because the earlier daemon moves testing only at completion and would not prompt a tester whose completion stood.
It drops `phases.states_serial` and deletes the migration's version row so the roll-forward adds the serial again at 0.
It removes `head`, `waits_for`, `waiting` and `failing` from queued notices, since the earlier daemon decodes strictly and cannot read those keys; the notices keep their reasons, which name the same head and checks.
It translates a deployment step's `step_verdict` to the earlier release's `verdict` key, so that release can decode the notice without losing the result.
It drops the default `''` of `phases.verdict`, since the earlier release's schema has `verdict text not null` with no default, so the way back returns the column to that form.

```sh
psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1 <<'SQL'
begin;
update phases set verdict = '' where role = 'tester' and verdict <> '';
update phases set handoff_commit = '', handoff_record = '', handoff_version = 0, summary = '', decision = null,
  completed_at = '0001-01-01 00:00:00+00'
  where role = 'tester' and (handoff_commit <> '' or handoff_record <> '')
  and issue in (select key from issues where phase = 'testing');
alter table phases drop column if exists states_serial;
update outbox set payload = payload - 'head' - 'waits_for' - 'waiting' - 'failing' where kind = 'notice';
update outbox set payload = (payload - 'step_verdict') || jsonb_build_object('verdict', payload->'step_verdict')
  where kind = 'notice' and payload ? 'step_verdict';
alter table phases alter column verdict drop default;
delete from schema_version where version = 20261207134405;
commit;
SQL
```

Run the way back of `20261207134404_check_state_serials` last.
It drops the table and deletes the migration's row; the roll-forward creates it empty and resets the catch-up cursor again.
A rollback that also drops the check states and their cursor runs the ways back of `20261207134403_check_states_seq` and `20261207134402_check_states` after these three, newest first.
This release, which holds `20261207134404_check_state_serials`, `20261207134405_phase_verdict_gone` and `20261207134406_phase_return_to`, reaches main after the release of those two and after that of `20261208143936_step_commits`, despite its lower stamps, so a rollback that also runs the ways back of either release runs these three before them, as this order already puts them before those two; they drop `check_state_serials`, `phases.return_to`, `phases.states_serial` and the default of `phases.verdict`, rewrite only the `verdict` and handoff columns of tester rows of `phases` and the keys `head`, `waits_for`, `waiting`, `failing`, `step_verdict` and `verdict` of queued `notice` rows of `outbox`, and delete their own version rows, and touch no column, table or outbox key of the step-commits release.

```sh
psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1 <<'SQL'
begin;
drop table if exists check_state_serials;
delete from schema_version where version = 20261207134404;
commit;
SQL
```
