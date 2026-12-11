20261211010000_claim_launched_definition adds `claims.launched_definition` and `claims.launched_generation`, the plan-role definition a claim's recorded process launched with and the claim's generation at that launch, and a rollback to a release before it runs [its way back](#rolling-back-the-release-that-records-the-plan-role-definition-a-claims-process-launched-with), the last paragraph of the migration's header, before every older release's way back.
It touches none of the six phase-entry columns, so their rollback block still holds.
The definition is a hash of the role's type, model and prompt, or the empty string for a role no plan defines.
The generation says whether the recorded definition still belongs to that process: a release that writes neither column can launch at a later generation and leave an earlier definition standing.
Existing claims take the empty string and 0, so no claim records a definition for a launch made before this release.
The daemon writes both with the process a claim records and clears both when the claim records no process.
This release records the definitions and nothing more: no start compares them yet, and it adds no suspension or relaunch hook.
The older ways back that run after this one include those of `20261205150818_merge_forward_own` and `20261205150814_plan_roles`.
Run each way back only where the store recorded its migration and the target release does not hold it.
The earlier release names neither column, so its reads skip them, its inserts take the defaults and its upserts leave them standing.
The way back drops both columns and deletes the migration's version row.
Roll-forward adds them again with the empty string and 0 on every claim, so a process launched in between has no recorded plan-role definition.

## Rolling back the release that records the plan-role definition a claim's process launched with

Run this way back first, before [merge-forward own](20261205150818_merge_forward_own.md), [plan roles](20261205150814_plan_roles.md) and the older releases' ways back, each where recorded and absent from the target release.
Stop every daemon using the database and run it with `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1` before the earlier image starts.
The migration's header carries the same transaction:

```sql
begin;
alter table claims drop column if exists launched_definition, drop column if exists launched_generation;
delete from schema_version where version = 20261211010000;
commit;
```
